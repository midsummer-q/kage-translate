package translate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tamnd/kage/diagnostics"
)

const (
	// DeepSeekEndpoint is the only production endpoint used by the CLI.
	DeepSeekEndpoint     = "https://api.deepseek.com/chat/completions"
	defaultDeepSeekModel = "deepseek-chat"
	maxDeepSeekResponse  = int64(8 << 20)
	maxDeepSeekAttempts  = 4
)

var segmentIDPattern = regexp.MustCompile(`^seg-[0-9]{6}$`)

const deepSeekSystemPrompt = `You are a precise website translator. Translate only the supplied text into the requested target language. Preserve every [[KAGE_...]] marker exactly and in the same order. Follow the glossary. Do not add explanations or HTML. Return JSON only in this shape: {"translations":[{"id":"seg-000001","text":"translated text"}]}.`

// DeepSeekOptions configures the fixed DeepSeek chat-completions provider.
type DeepSeekOptions struct {
	APIKey   string
	Model    string
	Endpoint string
	Client   *http.Client
	Sleep    func(context.Context, time.Duration) error
	Jitter   func(time.Duration) time.Duration
}

type deepSeekProvider struct {
	apiKey   string
	model    string
	endpoint string
	client   *http.Client
	sleep    func(context.Context, time.Duration) error
	jitter   func(time.Duration) time.Duration
}

type deepSeekMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type deepSeekRequest struct {
	Model          string            `json:"model"`
	Temperature    int               `json:"temperature"`
	ResponseFormat map[string]string `json:"response_format"`
	Messages       []deepSeekMessage `json:"messages"`
}

// NewDeepSeekProvider validates options without retaining secrets in errors.
func NewDeepSeekProvider(options DeepSeekOptions) (Provider, error) {
	if strings.TrimSpace(options.APIKey) == "" {
		return nil, fmt.Errorf("translation provider API key is required")
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = defaultDeepSeekModel
	}
	endpoint := strings.TrimSpace(options.Endpoint)
	if endpoint == "" {
		endpoint = DeepSeekEndpoint
	}
	parsed, err := url.ParseRequestURI(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fmt.Errorf("translation provider endpoint is invalid")
	}
	client := options.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	} else {
		copy := *client
		if copy.Timeout == 0 {
			copy.Timeout = 60 * time.Second
		}
		client = &copy
	}
	sleep := options.Sleep
	if sleep == nil {
		sleep = sleepWithContext
	}
	jitter := options.Jitter
	if jitter == nil {
		jitter = boundedJitter
	}
	return &deepSeekProvider{
		apiKey: options.APIKey, model: model, endpoint: endpoint,
		client: client, sleep: sleep, jitter: jitter,
	}, nil
}

func (provider *deepSeekProvider) Translate(ctx context.Context, segments []Segment, target string, glossary Glossary) (BatchResult, error) {
	result := BatchResult{Translations: make(map[string]string)}
	if err := validateProviderInput(segments, target); err != nil {
		return result, err
	}
	if len(segments) == 0 {
		return result, nil
	}
	body, err := provider.requestBody(segments, target, glossary)
	if err != nil {
		return result, &ProviderError{Kind: ProviderErrorRequestValidation}
	}

	var retryAttempts []diagnostics.Attempt
	for attempt := 1; attempt <= maxDeepSeekAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return result, wrapProviderFailure(newProviderFailure(ProviderErrorTransient, "provider_request_canceled", "翻译请求已取消", err.Error(), 0, false, retryAttempts, nil), err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.endpoint, bytes.NewReader(body))
		if err != nil {
			return result, &ProviderError{Kind: ProviderErrorRequestValidation}
		}
		request.Header.Set("Authorization", "Bearer "+provider.apiKey)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json")
		result.APIRequests++
		response, requestErr := provider.client.Do(request)
		if requestErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return result, wrapProviderFailure(newProviderFailure(ProviderErrorTransient, "provider_request_canceled", "翻译请求已取消", ctxErr.Error(), 0, false, retryAttempts, nil), ctxErr)
			}
			if isTimeout(requestErr) && attempt < maxDeepSeekAttempts {
				retryAttempts = append(retryAttempts, diagnostics.Attempt{Action: "retry_wait", Outcome: "transport_timeout", Count: attempt})
				if err := provider.waitBeforeRetry(ctx, attempt, ""); err != nil {
					return result, wrapProviderFailure(newProviderFailure(ProviderErrorTransient, "provider_request_canceled", "翻译请求已取消", err.Error(), 0, false, retryAttempts, nil), err)
				}
				continue
			}
			if isTimeout(requestErr) {
				return result, newProviderFailure(ProviderErrorTransient, "provider_transport_timeout", "翻译服务请求超时", requestErr.Error(), 0, true, retryAttempts, nil)
			}
			return result, newProviderFailure(ProviderErrorTransient, "provider_transport_error", "翻译服务连接失败", requestErr.Error(), 0, true, retryAttempts, nil)
		}

		raw, readErr := readDeepSeekBody(response.Body)
		_ = response.Body.Close()
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			if readErr != nil {
				return result, newResponseFailure(ResponseNotJSON, readErr.Error(), raw, "")
			}
			translations, parseErr := parseDeepSeekResponse(raw, segments)
			if parseErr != nil {
				return result, parseErr
			}
			result.Translations = translations
			return result, nil
		}

		retryAfter := response.Header.Get("Retry-After")
		if readErr != nil {
			return result, newProviderFailure(ProviderErrorTransient, "provider_response_read_failed", "翻译服务响应读取失败", readErr.Error(), response.StatusCode, true, retryAttempts, raw)
		}
		if response.StatusCode == http.StatusPaymentRequired || indicatesQuotaExhausted(raw) {
			return result, newProviderFailure(ProviderErrorRequestValidation, "provider_quota_exhausted", "翻译服务余额或配额已耗尽", "provider quota exhausted", response.StatusCode, false, retryAttempts, raw)
		}
		if isTransientStatus(response.StatusCode) {
			if attempt < maxDeepSeekAttempts {
				retryAttempts = append(retryAttempts, diagnostics.Attempt{Action: "retry_wait", Outcome: "http_status_retry", Count: attempt})
				if err := provider.waitBeforeRetry(ctx, attempt, retryAfter); err != nil {
					return result, wrapProviderFailure(newProviderFailure(ProviderErrorTransient, "provider_request_canceled", "翻译请求已取消", err.Error(), response.StatusCode, false, retryAttempts, raw), err)
				}
				continue
			}
			return result, newProviderFailure(ProviderErrorTransient, "provider_http_transient", "翻译服务暂时不可用", fmt.Sprintf("HTTP status %d", response.StatusCode), response.StatusCode, true, retryAttempts, raw)
		}
		if response.StatusCode == http.StatusUnauthorized {
			return result, newProviderFailure(ProviderErrorAuthentication, "provider_authentication_failed", "翻译服务认证失败", "HTTP status 401", response.StatusCode, false, retryAttempts, raw)
		}
		if response.StatusCode == http.StatusForbidden {
			return result, newProviderFailure(ProviderErrorAuthentication, "provider_access_denied", "翻译服务拒绝访问", "HTTP status 403", response.StatusCode, false, retryAttempts, raw)
		}
		return result, newProviderFailure(ProviderErrorRequestValidation, "provider_request_rejected", "翻译服务拒绝请求", fmt.Sprintf("HTTP status %d", response.StatusCode), response.StatusCode, false, retryAttempts, raw)
	}
	return result, newProviderFailure(ProviderErrorTransient, "provider_http_transient", "翻译服务暂时不可用", "retry attempts exhausted", 0, true, retryAttempts, nil)
}

func (provider *deepSeekProvider) requestBody(segments []Segment, target string, glossary Glossary) ([]byte, error) {
	terms := glossary.Terms
	if terms == nil {
		terms = map[string]string{}
	}
	userPayload := struct {
		TargetLanguage string            `json:"target_language"`
		Glossary       map[string]string `json:"glossary"`
		Segments       []Segment         `json:"segments"`
	}{TargetLanguage: strings.TrimSpace(target), Glossary: terms, Segments: segments}
	userContent, err := json.Marshal(userPayload)
	if err != nil {
		return nil, err
	}
	payload := deepSeekRequest{
		Model:          provider.model,
		Temperature:    0,
		ResponseFormat: map[string]string{"type": "json_object"},
		Messages: []deepSeekMessage{
			{Role: "system", Content: deepSeekSystemPrompt},
			{Role: "user", Content: string(userContent)},
		},
	}
	return json.Marshal(payload)
}

func validateProviderInput(segments []Segment, target string) error {
	if strings.TrimSpace(target) == "" {
		return &ProviderError{Kind: ProviderErrorRequestValidation}
	}
	seen := make(map[string]bool, len(segments))
	for _, segment := range segments {
		if !segmentIDPattern.MatchString(segment.ID) || strings.TrimSpace(segment.Text) == "" || seen[segment.ID] {
			return &ProviderError{Kind: ProviderErrorRequestValidation}
		}
		seen[segment.ID] = true
	}
	return nil
}

func readDeepSeekBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxDeepSeekResponse+1))
	if err != nil {
		return data, err
	}
	if int64(len(data)) > maxDeepSeekResponse {
		return data, fmt.Errorf("provider response exceeded %d bytes", maxDeepSeekResponse)
	}
	return data, nil
}

func parseDeepSeekResponse(data []byte, requested []Segment) (map[string]string, *ProviderError) {
	var envelope struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&envelope); err != nil {
		return nil, outerResponseDecodeFailure(err, data)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, newOuterResponseFailure(ResponseJSONSyntax, "unexpected additional JSON value", data)
	}
	if len(envelope.Choices) != 1 || envelope.Choices[0].Message.Content == nil || strings.TrimSpace(*envelope.Choices[0].Message.Content) == "" {
		return nil, newOuterResponseFailure(ResponseMissingField, "response envelope must contain one assistant message", data)
	}
	assistant := *envelope.Choices[0].Message.Content

	var content struct {
		Translations *json.RawMessage `json:"translations"`
		Error        json.RawMessage  `json:"error"`
	}
	contentDecoder := json.NewDecoder(strings.NewReader(assistant))
	contentDecoder.DisallowUnknownFields()
	if err := contentDecoder.Decode(&content); err != nil {
		return nil, responseDecodeFailure(err, data, assistant)
	}
	if err := contentDecoder.Decode(&extra); err != io.EOF {
		return nil, newResponseFailure(ResponseJSONSyntax, "unexpected additional JSON value", data, assistant)
	}
	if content.Translations == nil {
		if len(content.Error) > 0 {
			return nil, newResponseFailure(ResponseModelRefusal, "model returned an error object", data, assistant)
		}
		return nil, newResponseFailure(ResponseMissingField, "translations field is required", data, assistant)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(*content.Translations, &items); err != nil {
		return nil, responseDecodeFailure(err, data, assistant)
	}
	expected := make(map[string]bool, len(requested))
	for _, segment := range requested {
		expected[segment.ID] = true
	}
	translations := make(map[string]string, len(items))
	for _, rawItem := range items {
		var translation struct {
			ID   *string `json:"id"`
			Text *string `json:"text"`
		}
		itemDecoder := json.NewDecoder(bytes.NewReader(rawItem))
		itemDecoder.DisallowUnknownFields()
		if err := itemDecoder.Decode(&translation); err != nil {
			return nil, responseDecodeFailure(err, data, assistant)
		}
		if translation.ID == nil || translation.Text == nil {
			return nil, newResponseFailure(ResponseMissingField, "translation id and text are required", data, assistant)
		}
		if !expected[*translation.ID] {
			return nil, newResponseFailure(ResponseUnknownDuplicateID, "translation id was not requested", data, assistant)
		}
		if _, duplicate := translations[*translation.ID]; duplicate {
			return nil, newResponseFailure(ResponseUnknownDuplicateID, "translation id was duplicated", data, assistant)
		}
		if strings.TrimSpace(*translation.Text) == "" {
			return nil, newResponseFailure(ResponseEmptyTranslation, "translation text was empty", data, assistant)
		}
		if !sameMarkers(requested, *translation.ID, *translation.Text) {
			return nil, newResponseFailure(ResponseProtectedMarker, "translation changed protected markers", data, assistant)
		}
		translations[*translation.ID] = *translation.Text
	}
	if len(translations) != len(expected) {
		return nil, newResponseFailure(ResponseItemCountMismatch, "translation item count did not match request", data, assistant)
	}
	return translations, nil
}

func responseDecodeFailure(err error, raw []byte, assistant string) *ProviderError {
	subcode := ResponseNotJSON
	if strings.HasPrefix(strings.TrimSpace(assistant), "{") {
		subcode = ResponseJSONSyntax
	}
	return newResponseFailure(subcode, err.Error(), raw, assistant)
}

func outerResponseDecodeFailure(err error, raw []byte) *ProviderError {
	subcode := ResponseNotJSON
	var syntaxError *json.SyntaxError
	if errors.As(err, &syntaxError) || errors.Is(err, io.ErrUnexpectedEOF) {
		subcode = ResponseJSONSyntax
	}
	return newOuterResponseFailure(subcode, err.Error(), raw)
}

func newOuterResponseFailure(subcode, cause string, raw []byte) *ProviderError {
	failure := newResponseFailure(subcode, cause, raw, "")
	failure.Failure.ResponseLength = len(raw)
	return failure
}

func sameMarkers(requested []Segment, id, translated string) bool {
	for _, segment := range requested {
		if segment.ID != id {
			continue
		}
		expected := anyMarkerPattern.FindAllString(segment.Text, -1)
		actual := anyMarkerPattern.FindAllString(translated, -1)
		if len(expected) != len(actual) {
			return false
		}
		for index := range expected {
			if expected[index] != actual[index] {
				return false
			}
		}
		return true
	}
	return false
}

func newResponseFailure(subcode, cause string, raw []byte, assistant string) *ProviderError {
	return &ProviderError{
		Kind: ProviderErrorResponseValidation,
		Failure: diagnostics.Failure{
			Stage:           diagnostics.StageValidate,
			Code:            "model_response_format_invalid",
			Subcode:         subcode,
			Message:         "大模型返回的内容不符合翻译格式",
			Cause:           diagnostics.Redact(cause),
			ResponseLength:  len(assistant),
			ResponsePreview: diagnostics.Preview(assistant, 500),
			Retryable:       true,
			Advice:          []string{"程序会自动缩小批次并重试失败内容"},
			Internal:        &diagnostics.Internal{ResponseBody: diagnostics.Redact(string(raw))},
		},
	}
}

func newProviderFailure(kind ProviderErrorKind, code, message, cause string, status int, retryable bool, attempts []diagnostics.Attempt, raw []byte) *ProviderError {
	return &ProviderError{
		Kind: kind,
		Failure: diagnostics.Failure{
			Stage:          diagnostics.StageTranslate,
			Code:           code,
			Message:        message,
			Cause:          diagnostics.Redact(cause),
			HTTPStatus:     status,
			ResponseLength: len(raw),
			Retryable:      retryable,
			Attempts:       append([]diagnostics.Attempt(nil), attempts...),
			Internal:       &diagnostics.Internal{ResponseBody: diagnostics.Redact(string(raw))},
		},
	}
}

func wrapProviderFailure(providerErr *ProviderError, cause error) error {
	return fmt.Errorf("%w: %w", providerErr, cause)
}

func indicatesQuotaExhausted(raw []byte) bool {
	value := strings.ToLower(string(raw))
	return strings.Contains(value, "insufficient balance") || strings.Contains(value, "insufficient_balance") || strings.Contains(value, "quota exhausted")
}

func (provider *deepSeekProvider) waitBeforeRetry(ctx context.Context, attempt int, retryAfter string) error {
	delay := 500 * time.Millisecond * time.Duration(1<<(attempt-1))
	if delay > 8*time.Second {
		delay = 8 * time.Second
	}
	if headerDelay, ok := parseRetryAfter(retryAfter); ok && headerDelay < delay {
		delay = headerDelay
	} else {
		delay = provider.jitter(delay)
		if delay < 0 {
			delay = 0
		}
		if delay > 8*time.Second {
			delay = 8 * time.Second
		}
	}
	return provider.sleep(ctx, delay)
}

func isTransientStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isTimeout(err error) bool {
	var netError net.Error
	return errors.As(err, &netError) && netError.Timeout()
}

func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second, true
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := time.Until(when)
	if delay < 0 {
		delay = 0
	}
	return delay, true
}

func sleepWithContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func boundedJitter(delay time.Duration) time.Duration {
	bound := delay / 4
	if bound <= 0 {
		return delay
	}
	extra, err := rand.Int(rand.Reader, big.NewInt(int64(bound)+1))
	if err != nil {
		return delay
	}
	return delay + time.Duration(extra.Int64())
}
