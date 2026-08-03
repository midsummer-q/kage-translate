package translate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDeepSeekRequestAndResponse(t *testing.T) {
	const apiKey = "sk-request-sentinel"
	segments := []Segment{
		{ID: "seg-000001", Text: "[[KAGE_T0]]Hello[[/KAGE_T0]]"},
		{ID: "seg-000002", Text: "[[KAGE_T0]]World[[/KAGE_T0]]"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			t.Errorf("method = %s", request.Method)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+apiKey {
			t.Errorf("authorization = %q", got)
		}
		if got := request.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		var payload struct {
			Model          string `json:"model"`
			ResponseFormat struct {
				Type string `json:"type"`
			} `json:"response_format"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Model != "deepseek-chat" || payload.ResponseFormat.Type != "json_object" {
			t.Errorf("unexpected model/format: %#v", payload)
		}
		if len(payload.Messages) != 2 || !strings.Contains(payload.Messages[0].Content, "JSON only") {
			t.Fatalf("unexpected messages: %#v", payload.Messages)
		}
		userContent := payload.Messages[1].Content
		for _, required := range []string{"zh-CN", "C++", "C 加加", "seg-000001", "seg-000002", "[[KAGE_T0]]"} {
			if !strings.Contains(userContent, required) {
				t.Errorf("request omitted %q", required)
			}
		}
		if strings.Contains(userContent, "<html") || strings.Contains(userContent, "<p>") {
			t.Errorf("request unexpectedly contained HTML: %s", userContent)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"translations\":[{\"id\":\"seg-000001\",\"text\":\"[[KAGE_T0]]你好[[/KAGE_T0]]\"},{\"id\":\"seg-000002\",\"text\":\"[[KAGE_T0]]世界[[/KAGE_T0]]\"}]}"}}]}`)
	}))
	defer server.Close()

	provider, err := NewDeepSeekProvider(DeepSeekOptions{
		APIKey:   apiKey,
		Model:    "deepseek-chat",
		Endpoint: server.URL,
		Client:   server.Client(),
		Sleep:    noSleep,
		Jitter:   identityDelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Translate(context.Background(), segments, "zh-CN", Glossary{
		Terms:  map[string]string{"C++": "C 加加"},
		Digest: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.APIRequests != 1 || len(result.Translations) != 2 ||
		result.Translations["seg-000001"] != "[[KAGE_T0]]你好[[/KAGE_T0]]" ||
		result.Translations["seg-000002"] != "[[KAGE_T0]]世界[[/KAGE_T0]]" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestDeepSeekClassifiesInvalidResponses(t *testing.T) {
	cases := []struct {
		name, assistant, subcode string
	}{
		{"plain text", "I cannot return JSON", ResponseNotJSON},
		{"truncated", `{"translations":[`, ResponseJSONSyntax},
		{"missing field", `{"translations":[{"id":"seg-000001"}]}`, ResponseMissingField},
		{"wrong count", `{"translations":[]}`, ResponseItemCountMismatch},
		{"duplicate id", `{"translations":[{"id":"seg-000001","text":"甲"},{"id":"seg-000001","text":"乙"}]}`, ResponseUnknownDuplicateID},
		{"empty", `{"translations":[{"id":"seg-000001","text":""}]}`, ResponseEmptyTranslation},
		{"refusal", `{"error":"I cannot translate this request"}`, ResponseModelRefusal},
	}
	segments := []Segment{{ID: "seg-000001", Text: "one"}}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := deepSeekResponseServer(test.assistant)
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: "sk-response-sentinel", Endpoint: server.URL, Client: server.Client(),
				Sleep: noSleep, Jitter: identityDelay,
			})
			result, err := provider.Translate(context.Background(), segments, "zh-CN", Glossary{})
			if err == nil {
				t.Fatalf("invalid response was accepted: %#v", result)
			}
			providerError := assertProviderError(t, err, ProviderErrorResponseValidation)
			failure := providerError.Diagnostic()
			if failure.Subcode != test.subcode {
				t.Fatalf("subcode = %q, want %q", failure.Subcode, test.subcode)
			}
			if result.APIRequests != 1 || strings.Contains(err.Error(), test.assistant) || strings.Contains(err.Error(), "sk-response-sentinel") {
				t.Fatalf("unsafe error/result: result %#v, err %q", result, err)
			}
		})
	}
}

func TestDeepSeekClassifiesMalformedOuterEnvelopes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"truncated", `{"choices":[`},
		{"malformed", `{"choices":[}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := deepSeekRawResponseServer(test.raw)
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: "sk-outer-envelope-sentinel", Endpoint: server.URL, Client: server.Client(), Sleep: noSleep, Jitter: identityDelay,
			})
			_, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
			providerError := assertProviderError(t, err, ProviderErrorResponseValidation)
			failure := providerError.Diagnostic()
			if failure.Subcode != ResponseJSONSyntax || failure.ResponseLength != len(test.raw) || failure.ResponsePreview != "" {
				t.Fatalf("diagnostic = %#v", failure)
			}
			if failure.Internal == nil || failure.Internal.ResponseBody != test.raw {
				t.Fatalf("internal response body = %#v, want %q", failure.Internal, test.raw)
			}
		})
	}
}

func TestDeepSeekRetriesTransientStatuses(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var attempts int
			var delays []time.Duration
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts++
				if attempts == 1 {
					if status == http.StatusTooManyRequests {
						w.Header().Set("Retry-After", "0")
					}
					w.WriteHeader(status)
					_, _ = fmt.Fprint(w, "raw provider body must stay private")
					return
				}
				writeDeepSeekSuccess(w, "seg-000001", "translated")
			}))
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: "sk-retry-sentinel", Endpoint: server.URL, Client: server.Client(),
				Sleep: func(_ context.Context, delay time.Duration) error {
					delays = append(delays, delay)
					return nil
				},
				Jitter: identityDelay,
			})
			result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
			if err != nil {
				t.Fatal(err)
			}
			if attempts != 2 || result.APIRequests != 2 || len(delays) != 1 {
				t.Fatalf("attempts=%d result=%#v delays=%v", attempts, result, delays)
			}
			if status == http.StatusTooManyRequests && delays[0] != 0 {
				t.Fatalf("Retry-After was not honored: %v", delays)
			}
		})
	}
}

func TestDeepSeekDoesNotRetryPermanentErrorsOrLeakSecrets(t *testing.T) {
	for _, test := range []struct {
		status int
		kind   ProviderErrorKind
	}{
		{status: http.StatusBadRequest, kind: ProviderErrorRequestValidation},
		{status: http.StatusUnauthorized, kind: ProviderErrorAuthentication},
	} {
		t.Run(http.StatusText(test.status), func(t *testing.T) {
			const sentinel = "sk-permanent-secret"
			var attempts int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts++
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, "raw body "+sentinel)
			}))
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: sentinel, Endpoint: server.URL, Client: server.Client(), Sleep: noSleep, Jitter: identityDelay,
			})
			result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
			if err == nil || attempts != 1 || result.APIRequests != 1 {
				t.Fatalf("result=%#v attempts=%d err=%v", result, attempts, err)
			}
			assertProviderError(t, err, test.kind)
			if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "raw body") {
				t.Fatalf("error leaked private data: %q", err)
			}
		})
	}
}

func TestDeepSeekDiagnosesHTTPFailuresAndRetries(t *testing.T) {
	const sentinel = "sk-status-sentinel"
	cases := []struct {
		name      string
		status    int
		body      string
		kind      ProviderErrorKind
		code      string
		retryable bool
		requests  int
		waits     int
	}{
		{"unauthorized", http.StatusUnauthorized, "authorization rejected " + sentinel, ProviderErrorAuthentication, "provider_authentication_failed", false, 1, 0},
		{"forbidden", http.StatusForbidden, "access rejected " + sentinel, ProviderErrorAuthentication, "provider_access_denied", false, 1, 0},
		{"payment required", http.StatusPaymentRequired, "balance exhausted " + sentinel, ProviderErrorRequestValidation, "provider_quota_exhausted", false, 1, 0},
		{"rate limited", http.StatusTooManyRequests, "temporary limit " + sentinel, ProviderErrorTransient, "provider_http_transient", true, 4, 3},
		{"server error", http.StatusInternalServerError, "temporary failure " + sentinel, ProviderErrorTransient, "provider_http_transient", true, 4, 3},
		{"insufficient balance response", http.StatusBadRequest, `{"error":{"message":"insufficient balance"}}`, ProviderErrorRequestValidation, "provider_quota_exhausted", false, 1, 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var requests int
			var delays []time.Duration
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				if test.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "0")
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: sentinel, Endpoint: server.URL, Client: server.Client(), Jitter: identityDelay,
				Sleep: func(_ context.Context, delay time.Duration) error { delays = append(delays, delay); return nil },
			})
			result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
			providerError := assertProviderError(t, err, test.kind)
			failure := providerError.Diagnostic()
			if failure.HTTPStatus != test.status || failure.Code != test.code || failure.Retryable != test.retryable {
				t.Fatalf("diagnostic = %#v", failure)
			}
			if requests != test.requests || result.APIRequests != test.requests || len(delays) != test.waits || len(failure.Attempts) != test.waits {
				t.Fatalf("requests=%d result=%#v delays=%v failure=%#v", requests, result, delays, failure)
			}
			if test.status == http.StatusTooManyRequests && len(delays) > 0 && delays[0] != 0 {
				t.Fatalf("Retry-After was not honored: %v", delays)
			}
			assertNoSentinel(t, sentinel, err, failure)
			if failure.ResponsePreview != "" {
				t.Fatalf("public preview contains provider response: %q", failure.ResponsePreview)
			}
			if test.status == http.StatusUnauthorized && (failure.Internal == nil || !strings.Contains(failure.Internal.ResponseBody, "authorization rejected") || strings.Contains(failure.Internal.ResponseBody, sentinel)) {
				t.Fatalf("internal response body was not retained and redacted: %#v", failure.Internal)
			}
		})
	}
}

func TestDeepSeekDiagnosesTransportTimeout(t *testing.T) {
	const sentinel = "sk-timeout-diagnostic-sentinel"
	var attempts int
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return nil, timeoutTestError{}
	})}
	provider := mustDeepSeekProvider(t, DeepSeekOptions{
		APIKey: sentinel, Endpoint: "https://example.invalid", Client: client, Sleep: noSleep, Jitter: identityDelay,
	})
	result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
	providerError := assertProviderError(t, err, ProviderErrorTransient)
	failure := providerError.Diagnostic()
	if failure.HTTPStatus != 0 || failure.Code != "provider_transport_timeout" || !failure.Retryable || attempts != 4 || result.APIRequests != 4 || len(failure.Attempts) != 3 {
		t.Fatalf("attempts=%d result=%#v diagnostic=%#v", attempts, result, failure)
	}
	assertNoSentinel(t, sentinel, err, failure)
}

func TestDeepSeekExhaustsTimeoutAndTransientRetries(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		var attempts int
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			return nil, timeoutTestError{}
		})}
		provider := mustDeepSeekProvider(t, DeepSeekOptions{
			APIKey: "sk-timeout-sentinel", Endpoint: "https://example.invalid", Client: client,
			Sleep: noSleep, Jitter: identityDelay,
		})
		result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
		if err == nil || attempts != 4 || result.APIRequests != 4 {
			t.Fatalf("attempts=%d result=%#v err=%v", attempts, result, err)
		}
		assertProviderError(t, err, ProviderErrorTransient)
	})

	t.Run("status", func(t *testing.T) {
		var attempts int
		var sleeps int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts++
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, "private response")
		}))
		defer server.Close()
		provider := mustDeepSeekProvider(t, DeepSeekOptions{
			APIKey: "sk-exhausted-sentinel", Endpoint: server.URL, Client: server.Client(),
			Sleep: func(context.Context, time.Duration) error { sleeps++; return nil }, Jitter: identityDelay,
		})
		result, err := provider.Translate(context.Background(), []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
		if err == nil || attempts != 4 || sleeps != 3 || result.APIRequests != 4 {
			t.Fatalf("attempts=%d sleeps=%d result=%#v err=%v", attempts, sleeps, result, err)
		}
		assertProviderError(t, err, ProviderErrorTransient)
	})
}

func TestDeepSeekCancellationStopsDuringBackoff(t *testing.T) {
	const sentinel = "sk-cancel-sentinel"
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	provider := mustDeepSeekProvider(t, DeepSeekOptions{
		APIKey: sentinel, Endpoint: server.URL, Client: server.Client(), Jitter: identityDelay,
		Sleep: func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		},
	})
	result, err := provider.Translate(ctx, []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
	if !errors.Is(err, context.Canceled) || attempts != 1 || result.APIRequests != 1 {
		t.Fatalf("attempts=%d result=%#v err=%v", attempts, result, err)
	}
	providerError := assertProviderError(t, err, ProviderErrorTransient)
	failure := providerError.Diagnostic()
	if failure.Code != "provider_request_canceled" || failure.Retryable || len(failure.Attempts) != 1 {
		t.Fatalf("diagnostic = %#v", failure)
	}
	assertNoSentinel(t, sentinel, err, failure)
}

func TestDeepSeekRejectsInvalidOptionsWithoutLeakingKey(t *testing.T) {
	if _, err := NewDeepSeekProvider(DeepSeekOptions{APIKey: ""}); err == nil {
		t.Fatal("empty key was accepted")
	}
	const sentinel = "sk-invalid-option-sentinel"
	if _, err := NewDeepSeekProvider(DeepSeekOptions{APIKey: sentinel, Endpoint: "://bad"}); err == nil || strings.Contains(err.Error(), sentinel) {
		t.Fatalf("invalid endpoint error = %v", err)
	}
}

func deepSeekResponseServer(content string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
		})
	}))
}

func deepSeekRawResponseServer(raw string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, raw)
	}))
}

func writeDeepSeekSuccess(w http.ResponseWriter, id, text string) {
	content, _ := json.Marshal(map[string]any{
		"translations": []map[string]string{{"id": id, "text": text}},
	})
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}},
	})
}

func mustDeepSeekProvider(t *testing.T, options DeepSeekOptions) Provider {
	t.Helper()
	if options.Model == "" {
		options.Model = "deepseek-chat"
	}
	provider, err := NewDeepSeekProvider(options)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func assertProviderError(t *testing.T, err error, kind ProviderErrorKind) *ProviderError {
	t.Helper()
	var providerError *ProviderError
	if !errors.As(err, &providerError) || providerError.Kind != kind {
		t.Fatalf("error %v is not provider kind %q", err, kind)
	}
	return providerError
}

func assertNoSentinel(t *testing.T, sentinel string, err error, failure any) {
	t.Helper()
	if strings.Contains(fmt.Sprintf("%v %#v", err, failure), sentinel) {
		t.Fatalf("provider error leaked sentinel %q: err=%v failure=%#v", sentinel, err, failure)
	}
}

func noSleep(context.Context, time.Duration) error    { return nil }
func identityDelay(delay time.Duration) time.Duration { return delay }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

type timeoutTestError struct{}

func (timeoutTestError) Error() string   { return "test timeout" }
func (timeoutTestError) Timeout() bool   { return true }
func (timeoutTestError) Temporary() bool { return true }

var _ net.Error = timeoutTestError{}
