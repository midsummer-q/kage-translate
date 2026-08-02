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

func TestDeepSeekRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "malformed", content: `not json`},
		{name: "missing", content: `{"translations":[{"id":"seg-000001","text":"one"}]}`},
		{name: "duplicate", content: `{"translations":[{"id":"seg-000001","text":"one"},{"id":"seg-000001","text":"two"}]}`},
		{name: "unknown", content: `{"translations":[{"id":"seg-000001","text":"one"},{"id":"seg-999999","text":"two"}]}`},
		{name: "empty", content: `{"translations":[{"id":"seg-000001","text":"one"},{"id":"seg-000002","text":" "}]}`},
		{name: "unknown field", content: `{"translations":[{"id":"seg-000001","text":"one"},{"id":"seg-000002","text":"two"}],"extra":true}`},
	}
	segments := []Segment{{ID: "seg-000001", Text: "one"}, {ID: "seg-000002", Text: "two"}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := deepSeekResponseServer(test.content)
			defer server.Close()
			provider := mustDeepSeekProvider(t, DeepSeekOptions{
				APIKey: "sk-response-sentinel", Endpoint: server.URL, Client: server.Client(),
				Sleep: noSleep, Jitter: identityDelay,
			})
			result, err := provider.Translate(context.Background(), segments, "zh-CN", Glossary{})
			if err == nil {
				t.Fatalf("invalid response was accepted: %#v", result)
			}
			assertProviderError(t, err, ProviderErrorResponseValidation)
			if result.APIRequests != 1 || strings.Contains(err.Error(), test.content) || strings.Contains(err.Error(), "sk-response-sentinel") {
				t.Fatalf("unsafe error/result: result %#v, err %q", result, err)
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
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	provider := mustDeepSeekProvider(t, DeepSeekOptions{
		APIKey: "sk-cancel-sentinel", Endpoint: server.URL, Client: server.Client(), Jitter: identityDelay,
		Sleep: func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		},
	})
	result, err := provider.Translate(ctx, []Segment{{ID: "seg-000001", Text: "source"}}, "zh-CN", Glossary{})
	if !errors.Is(err, context.Canceled) || attempts != 1 || result.APIRequests != 1 {
		t.Fatalf("attempts=%d result=%#v err=%v", attempts, result, err)
	}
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

func assertProviderError(t *testing.T, err error, kind ProviderErrorKind) {
	t.Helper()
	var providerError *ProviderError
	if !errors.As(err, &providerError) || providerError.Kind != kind {
		t.Fatalf("error %v is not provider kind %q", err, kind)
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
