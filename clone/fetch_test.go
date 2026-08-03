package clone

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchPageChoosesStaticOrBrowser(t *testing.T) {
	static := `<html><body><main><h1>Guide</h1><p>` + strings.Repeat("useful text ", 20) + `</p></main></body></html>`
	dynamic := `<html><body><div id="app"></div><script src="app.js"></script></body></html>`
	if got := classifyFetchedHTML(static); got != fetchUsableStatic {
		t.Fatalf("static classification = %v, want %v", got, fetchUsableStatic)
	}
	if got := classifyFetchedHTML(dynamic); got != fetchNeedsBrowser {
		t.Fatalf("dynamic classification = %v, want %v", got, fetchNeedsBrowser)
	}
}

func TestFetchPageClassifiesEmptyAndMissingBodyAsBrowser(t *testing.T) {
	for _, source := range []string{
		"",
		`<html><head><title>Only metadata</title></head><p>` + strings.Repeat("text ", 20) + `</p></html>`,
	} {
		if got := classifyFetchedHTML(source); got != fetchNeedsBrowser {
			t.Fatalf("classification(%q) = %v, want browser", source, got)
		}
	}
}

func TestFetchPageClassifiesImageOnlyBodyAsStatic(t *testing.T) {
	source := `<html><body><img src="guide.png" alt="Guide diagram"></body></html>`
	if got := classifyFetchedHTML(source); got != fetchUsableStatic {
		t.Fatalf("image-only classification = %v, want static", got)
	}
}

func TestFetchPageAcceptsHTMLAndRecordsRedirectURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/xhtml+xml")
		_, _ = w.Write([]byte(`<html><body><p>` + strings.Repeat("content ", 20) + `</p></body></html>`))
	}))
	defer srv.Close()

	got, err := fetchPage(context.Background(), srv.Client(), srv.URL+"/start", "test-agent", nil)
	if err != nil {
		t.Fatalf("fetchPage: %v", err)
	}
	if got.FinalURL != srv.URL+"/final" {
		t.Fatalf("final URL = %q, want %q", got.FinalURL, srv.URL+"/final")
	}
	if got.Class != fetchUsableStatic {
		t.Fatalf("class = %v, want static", got.Class)
	}
}

func TestFetchPageRejectsNonHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("not html"))
	}))
	defer srv.Close()

	_, err := fetchPage(context.Background(), srv.Client(), srv.URL, "test-agent", nil)
	var notHTML *fetchNotHTMLError
	if !errors.As(err, &notHTML) {
		t.Fatalf("fetchPage error = %v, want fetchNotHTMLError", err)
	}
}

func TestFetchPageRetriesTransientStatusAndUsesRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			http.Error(w, "server error", http.StatusInternalServerError)
			return
		case 2:
			w.Header().Set("Retry-After", "0")
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><p>` + strings.Repeat("recovered ", 20) + `</p></body></html>`))
	}))
	defer srv.Close()

	got, err := fetchPage(context.Background(), srv.Client(), srv.URL, "test-agent", nil)
	if err != nil {
		t.Fatalf("fetchPage: %v", err)
	}
	if got.Class != fetchUsableStatic || calls.Load() != 3 {
		t.Fatalf("class/calls = %v/%d, want static/3", got.Class, calls.Load())
	}
}

func TestRetryAfterParsesPositiveDeltaAndHTTPDate(t *testing.T) {
	now := time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC)
	if got := retryAfter("7", now); got != 7*time.Second {
		t.Fatalf("delta Retry-After = %s, want 7s", got)
	}
	if got := retryAfter(now.Add(9*time.Second).Format(http.TimeFormat), now); got != 9*time.Second {
		t.Fatalf("date Retry-After = %s, want 9s", got)
	}
}

func TestRetryableFetchStatuses(t *testing.T) {
	for _, code := range []int{
		http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	} {
		if !isRetryableFetchError(&fetchStatusError{StatusCode: code}) {
			t.Fatalf("status %d is not retryable", code)
		}
	}
}

func TestFetchPageRetriesTimeout(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 10 * time.Millisecond}
	_, err := fetchPage(context.Background(), client, srv.URL, "test-agent", nil)
	if err == nil {
		t.Fatal("fetchPage succeeded after repeated timeouts")
	}
	if calls.Load() != maxFetchAttempts {
		t.Fatalf("calls = %d, want %d timeout retries", calls.Load(), maxFetchAttempts)
	}
}

func TestFetchPageDoesNotRetryAccessControl(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := fetchPage(context.Background(), srv.Client(), srv.URL, "test-agent", nil)
	var status *fetchStatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
		t.Fatalf("fetchPage error = %v, want 401 fetchStatusError", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestFetchPageReturnsCancellationWithoutRetry(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := fetchPage(ctx, srv.Client(), srv.URL, "test-agent", nil)
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fetchPage error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("fetchPage did not return after cancellation")
	}
}
