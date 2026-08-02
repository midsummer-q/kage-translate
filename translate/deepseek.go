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

	for attempt := 1; attempt <= maxDeepSeekAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return result, err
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
				return result, ctxErr
			}
			if isTimeout(requestErr) && attempt < maxDeepSeekAttempts {
				if err := provider.waitBeforeRetry(ctx, attempt, ""); err != nil {
					return result, err
				}
				continue
			}
			return result, &ProviderError{Kind: ProviderErrorTransient}
		}

		if response.StatusCode >= 200 && response.StatusCode < 300 {
			translations, parseErr := parseDeepSeekResponse(response.Body, segments)
			_ = response.Body.Close()
			if parseErr != nil {
				return result, &ProviderError{Kind: ProviderErrorResponseValidation}
			}
			result.Translations = translations
			return result, nil
		}

		retryAfter := response.Header.Get("Retry-After")
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxDeepSeekResponse+1))
		_ = response.Body.Close()
		if isTransientStatus(response.StatusCode) {
			if attempt < maxDeepSeekAttempts {
				if err := provider.waitBeforeRetry(ctx, attempt, retryAfter); err != nil {
					return result, err
				}
				continue
			}
			return result, &ProviderError{Kind: ProviderErrorTransient}
		}
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return result, &ProviderError{Kind: ProviderErrorAuthentication}
		}
		return result, &ProviderError{Kind: ProviderErrorRequestValidation}
	}
	return result, &ProviderError{Kind: ProviderErrorTransient}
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

func parseDeepSeekResponse(body io.Reader, requested []Segment) (map[string]string, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxDeepSeekResponse+1))
	if err != nil || int64(len(data)) > maxDeepSeekResponse {
		return nil, fmt.Errorf("invalid provider response")
	}
	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&envelope); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF || len(envelope.Choices) != 1 || strings.TrimSpace(envelope.Choices[0].Message.Content) == "" {
		return nil, fmt.Errorf("invalid provider response")
	}

	var content struct {
		Translations []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"translations"`
	}
	contentDecoder := json.NewDecoder(strings.NewReader(envelope.Choices[0].Message.Content))
	contentDecoder.DisallowUnknownFields()
	if err := contentDecoder.Decode(&content); err != nil {
		return nil, err
	}
	if err := contentDecoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("invalid provider response")
	}
	expected := make(map[string]bool, len(requested))
	for _, segment := range requested {
		expected[segment.ID] = true
	}
	translations := make(map[string]string, len(content.Translations))
	for _, translation := range content.Translations {
		if !expected[translation.ID] || strings.TrimSpace(translation.Text) == "" {
			return nil, fmt.Errorf("invalid provider response")
		}
		if _, duplicate := translations[translation.ID]; duplicate {
			return nil, fmt.Errorf("invalid provider response")
		}
		translations[translation.ID] = translation.Text
	}
	if len(translations) != len(expected) {
		return nil, fmt.Errorf("invalid provider response")
	}
	return translations, nil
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
