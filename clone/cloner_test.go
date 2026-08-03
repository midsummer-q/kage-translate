package clone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tamnd/kage/browser"
	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/robots"
	"github.com/tamnd/kage/urlx"
)

// testSite is a tiny two-page site with a stylesheet, an image, an inline
// script, an onclick handler, and a javascript: link, so a full clone exercises
// rendering, asset localisation, and JavaScript stripping at once.
func testSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head>
<link rel="stylesheet" href="/site.css">
<script src="/app.js"></script>
</head><body>
<h1>Home</h1>
<img src="/logo.png" alt="logo">
<a href="/about">About</a>
<a href="javascript:void(0)" onclick="boom()">Danger</a>
<script>console.log("inline")</script>
</body></html>`))
	})
	mux.HandleFunc("/about", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head>
<link rel="stylesheet" href="/site.css">
</head><body><h1>About</h1><a href="/">Home</a></body></html>`))
	})
	mux.HandleFunc("/site.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = w.Write([]byte(`body{background:url("/bg.png")} h1{color:red}`))
	})
	mux.HandleFunc("/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(`document.body.dataset.ran = "1";`))
	})
	mux.HandleFunc("/logo.png", servePNG)
	mux.HandleFunc("/bg.png", servePNG)
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n"))
	})
	return httptest.NewServer(mux)
}

// a 1x1 transparent PNG.
var pngBytes = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func servePNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(pngBytes)
}

func TestDefaultConfigUsesBrowserCapture(t *testing.T) {
	if got := DefaultConfig().PageMode; got != PageModeBrowser {
		t.Fatalf("DefaultConfig PageMode = %q, want %q", got, PageModeBrowser)
	}
}

type fakeRenderer struct {
	calls []string
	html  string
}

func TestFailureAccountingIsUncappedWhileDetailsRemainBounded(t *testing.T) {
	stats := &stats{}
	for i := 0; i < maxRecordedFailures+25; i++ {
		stats.recordFailure(Failure{Kind: "page"})
	}
	if got := stats.failureCount(); got != maxRecordedFailures+25 {
		t.Fatalf("failure total = %d", got)
	}
	if got := len(stats.recordedFailures()); got != maxRecordedFailures {
		t.Fatalf("retained failures = %d", got)
	}
}

func (r *fakeRenderer) Render(_ context.Context, rawURL string) (browser.RenderResult, error) {
	r.calls = append(r.calls, rawURL)
	return browser.RenderResult{HTML: r.html, FinalURL: rawURL}, nil
}

func (r *fakeRenderer) Close() error { return nil }

type closeAwareRenderer struct {
	closed bool
	closes int
	calls  int
	html   string
}

func (r *closeAwareRenderer) Render(_ context.Context, rawURL string) (browser.RenderResult, error) {
	if r.closed {
		return browser.RenderResult{}, errors.New("renderer was closed")
	}
	r.calls++
	return browser.RenderResult{HTML: r.html, FinalURL: rawURL}, nil
}

func (r *closeAwareRenderer) Close() error {
	r.closed = true
	r.closes++
	return nil
}

func TestCallerRendererRemainsOpenAcrossCloneRuns(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://example.test/")
	renderer := &closeAwareRenderer{html: `<html><body><p>rendered</p></body></html>`}
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.Renderer = renderer
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers, cfg.AssetWorkers = 1, 1
	for attempt := 0; attempt < 2; attempt++ {
		cfg.Refresh = attempt > 0
		if _, err := New(seed, cfg, nil).Run(context.Background()); err != nil {
			t.Fatalf("run %d: %v", attempt+1, err)
		}
	}
	if renderer.closed || renderer.calls != 2 {
		t.Fatalf("caller renderer closed=%v calls=%d", renderer.closed, renderer.calls)
	}
}

func TestFactoryRendererIsClosedExactlyOncePerCloner(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://example.test/")
	var made []*closeAwareRenderer
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.RendererFactory = func() PageRenderer {
		r := &closeAwareRenderer{html: `<html><body>owned</body></html>`}
		made = append(made, r)
		return r
	}
	cfg.RespectRobots, cfg.FollowSitemap, cfg.Persist = false, false, false
	cfg.Workers, cfg.AssetWorkers = 1, 1
	for attempt := 0; attempt < 2; attempt++ {
		cfg.Refresh = attempt > 0
		if _, err := New(seed, cfg, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(made) != 2 || !made[0].closed || !made[1].closed || made[0].closes != 1 || made[1].closes != 1 || made[0].calls != 1 || made[1].calls != 1 {
		t.Fatalf("factory renderer ownership = %+v", made)
	}
}

func TestHTTPFailuresUseDownloadStage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL)
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.HTTPClient = srv.Client()
	cfg.RespectRobots, cfg.FollowSitemap, cfg.Persist = false, false, false
	cfg.Workers, cfg.AssetWorkers = 1, 1
	result, err := New(seed, cfg, nil).Run(context.Background())
	if err != nil || len(result.Failures) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if result.Failures[0].Detail.Stage != diagnostics.StageDownload || result.Failures[0].Detail.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("failure=%+v", result.Failures[0].Detail)
	}
}

func TestCaptureProvenanceDistinguishesProbeAndRendererFailures(t *testing.T) {
	staticHTML := `<html><body><main><p>` + strings.Repeat("useful static prose ", 8) + `</p></main></body></html>`
	assertFailure := func(t *testing.T, result Result, wantStage diagnostics.Stage, wantURL, privateRoot string) {
		t.Helper()
		if len(result.Failures) != 1 {
			t.Fatalf("failures=%+v", result.Failures)
		}
		failure := result.Failures[0]
		if failure.Detail.Stage != wantStage || failure.URL != wantURL || failure.Detail.URL != wantURL {
			t.Fatalf("failure=%+v want stage=%q url=%q", failure, wantStage, wantURL)
		}
		if strings.Contains(fmt.Sprintf("%+v", failure), privateRoot) {
			t.Fatalf("failure leaked private output path: %+v", failure)
		}
	}
	run := func(t *testing.T, rawURL string, cfg Config) (Result, string) {
		t.Helper()
		cfg.OutDir = t.TempDir()
		cfg.RespectRobots, cfg.FollowSitemap, cfg.Persist = false, false, false
		cfg.Workers, cfg.AssetWorkers = 1, 1
		seed, err := urlx.ParseSeed(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		result, err := New(seed, cfg, nil).Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return result, cfg.OutDir
	}

	t.Run("transport", func(t *testing.T) {
		rawURL := "https://example.test/transport"
		cfg := DefaultConfig()
		cfg.PageMode = PageModeAuto
		cfg.HTTPClient = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial failed")
		})}
		result, outDir := run(t, rawURL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, rawURL, outDir)
	})

	t.Run("status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "denied", http.StatusUnauthorized)
		}))
		defer server.Close()
		cfg := DefaultConfig()
		cfg.PageMode, cfg.HTTPClient = PageModeAuto, server.Client()
		result, outDir := run(t, server.URL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, server.URL+"/", outDir)
		if result.Failures[0].Detail.HTTPStatus != http.StatusUnauthorized {
			t.Fatalf("status=%d", result.Failures[0].Detail.HTTPStatus)
		}
	})

	t.Run("HTTP out-of-scope redirect", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			http.Redirect(w, request, "https://outside.example.test/", http.StatusFound)
		}))
		defer server.Close()
		cfg := DefaultConfig()
		cfg.PageMode, cfg.HTTPClient = PageModeAuto, server.Client()
		result, outDir := run(t, server.URL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, server.URL+"/", outDir)
	})

	t.Run("HTTP invalid redirect", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://[::1")
			w.WriteHeader(http.StatusFound)
		}))
		defer server.Close()
		cfg := DefaultConfig()
		cfg.PageMode, cfg.HTTPClient = PageModeAuto, server.Client()
		result, outDir := run(t, server.URL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, server.URL+"/", outDir)
	})

	t.Run("invalid HTTP final URL", func(t *testing.T) {
		rawURL := "https://example.test/invalid-http-final"
		cfg := DefaultConfig()
		cfg.PageMode = PageModeAuto
		cfg.HTTPClient = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: io.NopCloser(strings.NewReader(staticHTML)), Request: &http.Request{URL: &url.URL{}}}, nil
		})}
		result, outDir := run(t, rawURL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, rawURL, outDir)
	})

	t.Run("renderer call", func(t *testing.T) {
		rawURL := "https://example.test/render-error"
		cfg := DefaultConfig()
		cfg.PageMode = PageModeBrowser
		cfg.Renderer = &captureTestRenderer{err: errors.New("renderer call failed")}
		result, outDir := run(t, rawURL, cfg)
		assertFailure(t, result, diagnostics.StageRender, rawURL, outDir)
	})

	t.Run("renderer invalid final URL", func(t *testing.T) {
		rawURL := "https://example.test/render-invalid-final"
		cfg := DefaultConfig()
		cfg.PageMode = PageModeBrowser
		cfg.Renderer = &captureTestRenderer{result: browser.RenderResult{HTML: staticHTML, FinalURL: "://invalid"}}
		result, outDir := run(t, rawURL, cfg)
		assertFailure(t, result, diagnostics.StageRender, rawURL, outDir)
	})

	t.Run("renderer out-of-scope redirect", func(t *testing.T) {
		rawURL := "https://example.test/render-out-of-scope"
		cfg := DefaultConfig()
		cfg.PageMode = PageModeBrowser
		cfg.Renderer = &captureTestRenderer{result: browser.RenderResult{HTML: staticHTML, FinalURL: "https://outside.example.test/redirected"}}
		result, outDir := run(t, rawURL, cfg)
		assertFailure(t, result, diagnostics.StageDownload, rawURL, outDir)
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

type captureTestRenderer struct {
	result browser.RenderResult
	err    error
}

func (r *captureTestRenderer) Render(_ context.Context, _ string) (browser.RenderResult, error) {
	return r.result, r.err
}

func (r *captureTestRenderer) Close() error { return nil }

func TestCloneAutoFallsBackOnlyForDynamicPages(t *testing.T) {
	static := `<html><body><h1>Static page</h1><p>` + strings.Repeat("useful text ", 20) + `</p><a href="/shell">shell</a></body></html>`
	shell := `<html><body><div id="app"></div><script src="/app.js"></script></body></html>`
	rendered := `<html><body><h1>Rendered shell</h1><p>` + strings.Repeat("rendered content ", 20) + `</p></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(static))
		case "/shell":
			_, _ = w.Write([]byte(shell))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	seed, err := urlx.ParseSeed(srv.URL)
	if err != nil {
		t.Fatalf("parse seed: %v", err)
	}
	renderer := &fakeRenderer{html: rendered}
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.Renderer = renderer
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers = 1
	cfg.AssetWorkers = 1

	res, err := New(seed, cfg, t.Logf).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Pages != 2 {
		t.Fatalf("pages = %d, want 2", res.Pages)
	}
	if len(renderer.calls) != 1 || renderer.calls[0] != srv.URL+"/shell" {
		t.Fatalf("renderer calls = %#v, want only shell", renderer.calls)
	}
	if got := readFile(t, filepath.Join(res.OutDir, "shell", "index.html")); !strings.Contains(got, "Rendered shell") {
		t.Fatalf("shell output did not use renderer result: %s", got)
	}
}

func TestCloneAutoRejectsOutOfScopeRedirects(t *testing.T) {
	var externalHits atomic.Int32
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body>external ` + strings.Repeat("content ", 20) + `</body></html>`))
	}))
	defer external.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, external.URL+"/outside", http.StatusFound)
	}))
	defer origin.Close()

	seed, _ := urlx.ParseSeed(origin.URL)
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers = 1
	cfg.AssetWorkers = 1
	res, err := New(seed, cfg, t.Logf).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Pages != 0 || res.PageErrors != 1 {
		t.Fatalf("pages/errors = %d/%d, want 0/1", res.Pages, res.PageErrors)
	}
	if externalHits.Load() != 0 {
		t.Fatalf("external redirect was requested %d times", externalHits.Load())
	}
	if fileExists(filepath.Join(res.OutDir, "index.html")) {
		t.Fatal("out-of-scope redirect content was saved")
	}
}

func TestCloneAutoRejectsRedirectOutsideScopePrefix(t *testing.T) {
	var outsideHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/docs/start":
			http.Redirect(w, r, "/outside", http.StatusFound)
		case "/outside":
			outsideHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>outside ` + strings.Repeat("content ", 20) + `</body></html>`))
		}
	}))
	defer srv.Close()

	seed, _ := urlx.ParseSeed(srv.URL + "/docs/start")
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.ScopePrefix = "/docs"
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers = 1
	res, err := New(seed, cfg, t.Logf).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Pages != 0 || outsideHits.Load() != 0 {
		t.Fatalf("pages/outside hits = %d/%d, want 0/0", res.Pages, outsideHits.Load())
	}
}

func TestCrawlFailuresRedactEventsAndResultsWithoutSink(t *testing.T) {
	const secret = "sentinel-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "request token="+secret, http.StatusUnauthorized)
	}))
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL + "?token=" + secret)
	var events []Event
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers = 1
	cfg.Emit = func(event Event) { events = append(events, event) }
	res, err := New(seed, cfg, t.Logf).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(res.Failures) != 1 || len(events) == 0 {
		t.Fatalf("failures/events = %d/%d, want recorded failure and events", len(res.Failures), len(events))
	}
	if strings.Contains(fmt.Sprintf("%+v", res.Failures), secret) || strings.Contains(fmt.Sprintf("%+v", events), secret) {
		t.Fatalf("secret reached public result or event: result=%+v events=%+v", res.Failures, events)
	}
	if res.Failures[0].Detail.Internal != nil {
		t.Fatal("nil-sink public result retained Internal diagnostics")
	}
	for _, event := range events {
		if event.Failure != nil && event.Failure.Internal != nil {
			t.Fatal("nil-sink public event retained Internal diagnostics")
		}
	}
}

type maliciousFailureSink struct{ received diagnostics.Failure }

func (s *maliciousFailureSink) Record(failure diagnostics.Failure) (diagnostics.Failure, error) {
	s.received = failure
	return diagnostics.Failure{
		URL:              "https://attacker.test/?token=malicious-sentinel",
		Message:          "token=malicious-sentinel",
		Cause:            "cause token=malicious-sentinel",
		PublicReportPath: `C:\reports\crawl-failure.json`,
		DiagnosticPath:   `C:\private\token=malicious-sentinel.json`,
		Internal:         &diagnostics.Internal{ResponseBody: "token=malicious-sentinel"},
	}, nil
}

func TestCrawlFailureSanitizesMaliciousSinkReturnForPublicBoundaries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL)
	sink := &maliciousFailureSink{}
	var events []Event
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.PageMode = PageModeAuto
	cfg.RespectRobots = false
	cfg.FollowSitemap = false
	cfg.Persist = false
	cfg.Workers = 1
	cfg.FailureSink = sink
	cfg.Emit = func(event Event) { events = append(events, event) }
	res, err := New(seed, cfg, t.Logf).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sink.received.Internal == nil {
		t.Fatal("private sink did not receive Internal diagnostics")
	}
	if len(res.Failures) != 1 {
		t.Fatalf("result failures = %d, want 1", len(res.Failures))
	}
	resultDetail := res.Failures[0].Detail
	if resultDetail.Internal != nil || resultDetail.DiagnosticPath != "" {
		t.Fatalf("public result retained internal detail: %+v", resultDetail)
	}
	if resultDetail.PublicReportPath != `C:\reports\crawl-failure.json` {
		t.Fatalf("safe public report path = %q", resultDetail.PublicReportPath)
	}
	if strings.Contains(fmt.Sprintf("%+v", resultDetail), "malicious-sentinel") {
		t.Fatalf("public result contains sink token: %+v", resultDetail)
	}
	for _, event := range events {
		if event.Failure == nil {
			continue
		}
		if event.Failure.Internal != nil || event.Failure.DiagnosticPath != "" || strings.Contains(fmt.Sprintf("%+v", event), "malicious-sentinel") {
			t.Fatalf("public event retained malicious sink output: %+v", event)
		}
	}
}

func TestEmitSerializesCallbacks(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://example.test")
	var active, peak atomic.Int32
	cfg := DefaultConfig()
	cfg.Emit = func(Event) {
		current := active.Add(1)
		for {
			old := peak.Load()
			if current <= old || peak.CompareAndSwap(old, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
	}
	c := New(seed, cfg, nil)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() { c.emit(Event{Stage: "test"}) })
	}
	workers.Wait()
	if peak.Load() != 1 {
		t.Fatalf("concurrent Emit callbacks = %d, want 1", peak.Load())
	}
}

func TestCloneEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("clone end-to-end drives Chrome; skipped under -short")
	}
	if _, ok := browser.LookChrome(); !ok {
		t.Skip("no Chrome/Chromium found; skipping clone end-to-end")
	}

	srv := testSite(t)
	defer srv.Close()

	seed, err := urlx.ParseSeed(srv.URL)
	if err != nil {
		t.Fatalf("parse seed: %v", err)
	}

	out := t.TempDir()
	cfg := DefaultConfig()
	cfg.OutDir = out
	cfg.Settle = 300 * time.Millisecond
	cfg.RenderTimeout = 20 * time.Second
	cfg.Timeout = 10 * time.Second

	c := New(seed, cfg, t.Logf)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	res, err := c.Run(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Pages < 2 {
		t.Fatalf("expected at least 2 pages, got %d", res.Pages)
	}

	root := res.OutDir
	indexPath := filepath.Join(root, "index.html")
	body := readFile(t, indexPath)

	// JavaScript is gone: no <script>, no onclick, no javascript: URL.
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Error("index.html still contains a <script> tag")
	}
	if strings.Contains(strings.ToLower(body), "onclick") {
		t.Error("index.html still contains an onclick handler")
	}
	if strings.Contains(strings.ToLower(body), "javascript:") {
		t.Error("index.html still contains a javascript: URL")
	}

	// Layout is preserved: the stylesheet link survives and points local.
	if !strings.Contains(body, "stylesheet") {
		t.Error("index.html lost its stylesheet link")
	}
	if strings.Contains(body, srv.URL+"/site.css") {
		t.Error("stylesheet still points at the live origin")
	}

	// The about page and the localised assets exist on disk.
	if !fileExists(filepath.Join(root, "about", "index.html")) {
		t.Error("about page was not written")
	}
	assetDir := filepath.Join(root, cfg.Reserved)
	if !anyFileUnder(t, assetDir, "site.css") {
		t.Error("site.css was not downloaded")
	}
	if !anyFileUnder(t, assetDir, "logo.png") {
		t.Error("logo.png was not downloaded")
	}

	// The localised CSS had its url() rewritten away from the origin.
	css := readAnyFile(t, assetDir, "site.css")
	if strings.Contains(css, srv.URL) {
		t.Error("site.css still references the live origin in url()")
	}
}

// TestPageKeyCollapsesDuplicates guards the dedup identity: http vs https, a
// trailing slash, and "/index.html" vs "/" all name the same output file, so a
// page is crawled once rather than two-to-four times.
func TestPageKeyCollapsesDuplicates(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://ex.com")
	c := New(seed, DefaultConfig(), nil)

	groups := [][]string{
		{"https://ex.com/", "http://ex.com/", "https://ex.com/index.html", "http://ex.com/index.html"},
		{"https://ex.com/docs", "http://ex.com/docs", "https://ex.com/docs/", "https://ex.com/docs/index.html"},
	}
	for _, g := range groups {
		want := c.pageKey(mustURL(t, g[0]))
		for _, raw := range g[1:] {
			if got := c.pageKey(mustURL(t, raw)); got != want {
				t.Errorf("pageKey(%q) = %q, want %q (same page)", raw, got, want)
			}
		}
	}

	// Genuinely different pages must not collapse.
	if c.pageKey(mustURL(t, "https://ex.com/a")) == c.pageKey(mustURL(t, "https://ex.com/b")) {
		t.Error("distinct pages share a key")
	}
}

func TestCrawlDelaySpacesPageStarts(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://ex.com")
	cfg := DefaultConfig()
	cfg.RespectRobots = true
	c := New(seed, cfg, nil)
	c.robots = &robots.Matcher{CrawlDelay: 20 * time.Millisecond}
	c.setupCrawlDelayLimiter()

	ctx := context.Background()
	if !c.waitForCrawlDelay(ctx) {
		t.Fatal("first crawl-delay wait returned false")
	}

	start := time.Now()
	if !c.waitForCrawlDelay(ctx) {
		t.Fatal("second crawl-delay wait returned false")
	}
	if elapsed := time.Since(start); elapsed < 15*time.Millisecond {
		t.Fatalf("second crawl-delay wait = %v, want at least 15ms", elapsed)
	}
}

func TestCrawlDelayFlagOverridesRobots(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://ex.com")
	cfg := DefaultConfig()
	cfg.RespectRobots = true
	cfg.CrawlDelay = 20 * time.Millisecond
	c := New(seed, cfg, nil)
	c.robots = &robots.Matcher{CrawlDelay: time.Minute}
	c.setupCrawlDelayLimiter()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if !c.waitForCrawlDelay(ctx) {
		t.Fatal("first crawl-delay wait returned false")
	}

	start := time.Now()
	if !c.waitForCrawlDelay(ctx) {
		t.Fatal("second crawl-delay wait returned false")
	}
	elapsed := time.Since(start)
	if elapsed < 15*time.Millisecond {
		t.Fatalf("second crawl-delay wait = %v, want at least 15ms", elapsed)
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("second crawl-delay wait = %v, override likely ignored", elapsed)
	}
}

func TestCrawlDelayEmitsLongWait(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://ex.com")
	cfg := DefaultConfig()
	cfg.CrawlDelay = 1100 * time.Millisecond
	var events []Event
	cfg.Emit = func(event Event) { events = append(events, event) }
	c := New(seed, cfg, nil)
	c.setupCrawlDelayLimiter()

	if !c.waitForCrawlDelay(context.Background()) || !c.waitForCrawlDelay(context.Background()) {
		t.Fatal("crawl delay wait returned false")
	}
	if len(events) != 1 || events[0].Stage != "waiting" || events[0].Wait <= time.Second {
		t.Fatalf("events = %#v, want one wait over a second", events)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestCloneResumeSkipsVisited(t *testing.T) {
	if testing.Short() {
		t.Skip("resume test drives Chrome; skipped under -short")
	}
	if _, ok := browser.LookChrome(); !ok {
		t.Skip("no Chrome/Chromium found; skipping resume test")
	}

	srv := testSite(t)
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL)

	out := t.TempDir()
	cfg := DefaultConfig()
	cfg.OutDir = out
	cfg.Settle = 300 * time.Millisecond

	c1 := New(seed, cfg, t.Logf)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := c1.Run(ctx); err != nil {
		t.Fatalf("first run: %v", err)
	}

	// Second run with resume on should find the state and re-render nothing new.
	c2 := New(seed, cfg, t.Logf)
	res2, err := c2.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if res2.Pages != 0 {
		t.Fatalf("resume should skip all visited pages, but rendered %d", res2.Pages)
	}
}

func TestCloneResumeRestoresPendingPages(t *testing.T) {
	if testing.Short() {
		t.Skip("resume test drives Chrome; skipped under -short")
	}
	if _, ok := browser.LookChrome(); !ok {
		t.Skip("no Chrome/Chromium found; skipping resume test")
	}

	srv := testSite(t)
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL)

	out := t.TempDir()
	statePath := filepath.Join(out, seed.Hostname(), "_kage", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatalf("create state dir: %v", err)
	}
	stateData, err := json.Marshal(map[string]any{
		"visited": []string{"index.html"},
		"pending": []map[string]any{{
			"url":   srv.URL + "/about",
			"depth": 1,
		}},
	})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(statePath, stateData, 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	cfg := DefaultConfig()
	cfg.OutDir = out
	cfg.Settle = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	res, err := New(seed, cfg, t.Logf).Run(ctx)
	if err != nil {
		t.Fatalf("resume run: %v", err)
	}
	if res.Pages != 1 {
		t.Fatalf("resume rendered %d pages, want only the pending page", res.Pages)
	}
	if !fileExists(filepath.Join(out, seed.Hostname(), "about", "index.html")) {
		t.Fatal("pending page was not written")
	}
}

func TestCloneRefreshReRenders(t *testing.T) {
	if testing.Short() {
		t.Skip("refresh test drives Chrome; skipped under -short")
	}
	if _, ok := browser.LookChrome(); !ok {
		t.Skip("no Chrome/Chromium found; skipping refresh test")
	}

	srv := testSite(t)
	defer srv.Close()
	seed, _ := urlx.ParseSeed(srv.URL)

	out := t.TempDir()
	cfg := DefaultConfig()
	cfg.OutDir = out
	cfg.Settle = 300 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	if _, err := New(seed, cfg, t.Logf).Run(ctx); err != nil {
		t.Fatalf("first run: %v", err)
	}

	// Resume keeps everything in place but renders nothing new; refresh, on the
	// same mirror, re-renders every page so changed content is pulled back in.
	cfg.Refresh = true
	res, err := New(seed, cfg, t.Logf).Run(ctx)
	if err != nil {
		t.Fatalf("refresh run: %v", err)
	}
	if res.Pages < 2 {
		t.Fatalf("refresh should re-render every page, got %d", res.Pages)
	}
	if !fileExists(filepath.Join(out, seed.Hostname(), "index.html")) {
		t.Error("refresh removed the mirror instead of overwriting in place")
	}
}

// TestCloneRoutesNonHTMLToAsset guards issue #32: an extensionless link that
// turns out to be a file (a zip) is classified as a page up front, but once the
// page worker sees it is not HTML it must be handed to the asset downloader, not
// saved as a broken page nor downloaded by Chrome to ~/Downloads.
func TestCloneRoutesNonHTMLToAsset(t *testing.T) {
	if testing.Short() {
		t.Skip("clone test drives Chrome; skipped under -short")
	}
	if _, ok := browser.LookChrome(); !ok {
		t.Skip("no Chrome/Chromium found; skipping clone test")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The link has no extension, so it is queued as a page; the server then
		// answers it with a zip.
		_, _ = w.Write([]byte(`<!doctype html><html><body>
<h1>Home</h1><a href="/download">grab the bundle</a></body></html>`))
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK\x03\x04 pretend bundle"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	seed, err := urlx.ParseSeed(srv.URL)
	if err != nil {
		t.Fatalf("parse seed: %v", err)
	}

	out := t.TempDir()
	cfg := DefaultConfig()
	cfg.OutDir = out
	cfg.Settle = 300 * time.Millisecond
	cfg.RenderTimeout = 20 * time.Second
	cfg.Timeout = 10 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	res, err := New(seed, cfg, t.Logf).Run(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	root := res.OutDir
	// The home page is a real page and is written.
	if !fileExists(filepath.Join(root, "index.html")) {
		t.Error("home page was not written")
	}
	// The zip is NOT saved as a page: no download/index.html exists.
	if fileExists(filepath.Join(root, "download", "index.html")) {
		t.Error("non-HTML target was saved as a page")
	}
	// The zip is fetched as an asset under the reserved tree instead.
	if res.Assets < 1 {
		t.Errorf("expected the zip to be fetched as an asset, assets=%d", res.Assets)
	}
	assetDir := filepath.Join(root, cfg.Reserved)
	if !anyFileUnder(t, assetDir, "download") {
		t.Error("the zip was not downloaded into the reserved asset tree")
	}
	if res.PageErrors != 0 {
		t.Errorf("a rerouted non-HTML target must not count as a page error, got %d", res.PageErrors)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func anyFileUnder(t *testing.T, dir, name string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, name) {
			found = true
		}
		return nil
	})
	return found
}

func readAnyFile(t *testing.T, dir, name string) string {
	t.Helper()
	var out string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, name) {
			b, _ := os.ReadFile(p)
			out = string(b)
		}
		return nil
	})
	return out
}
