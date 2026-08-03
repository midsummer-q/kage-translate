package siteflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tamnd/kage/browser"
	"github.com/tamnd/kage/clone"
	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/translate"
	"github.com/tamnd/kage/urlx"
)

func TestResolveLayoutCreatesSeparatedPrivateAndPublicRoots(t *testing.T) {
	out := filepath.Join(t.TempDir(), "cmake-zh")
	layout, err := ResolveLayout(DefaultConfig("https://cmake.org/", out))
	if err != nil {
		t.Fatal(err)
	}
	if layout.PublicRoot != out ||
		layout.SourceRoot != filepath.Join(out, ".kage", "source") ||
		layout.TranslatedRoot != filepath.Join(out, ".kage", "translated") ||
		layout.DiagnosticsRoot != filepath.Join(out, ".kage", "diagnostics") ||
		layout.ReportErrorsRoot != filepath.Join(out, "reports", "errors") {
		t.Fatalf("layout=%+v", layout)
	}
	if err := EnsureLayout(layout); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "/.kage/") != 1 {
		t.Fatalf("gitignore=%q", data)
	}
}

func TestPublicCloneSummaryUsesUncappedFailureTotal(t *testing.T) {
	seed, err := urlx.ParseSeed("https://example.test/")
	if err != nil {
		t.Fatal(err)
	}
	result := clone.Result{Progress: clone.Progress{FailuresTotal: 125}, Failures: make([]clone.Failure, 100)}
	if got := publicCloneSummary(seed, clone.DefaultConfig(), result); got.Failed != 125 || len(result.Failures) != 100 {
		t.Fatalf("summary=%+v retained=%d", got, len(result.Failures))
	}
}

func TestWorkspaceIdentityRejectsDifferentSeedAndCaptureFingerprint(t *testing.T) {
	root := t.TempDir()
	first, err := urlx.ParseSeed("https://example.test/docs/")
	if err != nil {
		t.Fatal(err)
	}
	second, err := urlx.ParseSeed("https://other.test/docs/")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "workflow.json")
	if err := ensureWorkspaceIdentity(marker, first.String(), "capture-a"); err != nil {
		t.Fatalf("initial identity: %v", err)
	}
	if err := ensureWorkspaceIdentity(marker, first.String(), "capture-a"); err != nil {
		t.Fatalf("matching identity: %v", err)
	}
	if err := ensureWorkspaceIdentity(marker, first.String(), "capture-b"); err == nil {
		t.Fatal("changed capture fingerprint was accepted")
	}
	if err := ensureWorkspaceIdentity(marker, second.String(), "capture-a"); err == nil {
		t.Fatal("different seed was accepted")
	}
}

func TestCaptureFingerprintIsDeterministicAndTracksCaptureOverrides(t *testing.T) {
	base := clone.DefaultConfig()
	if first, second := captureFingerprint(base), captureFingerprint(base); first != second {
		t.Fatalf("fingerprint is not deterministic: %q != %q", first, second)
	}
	changed := base
	changed.ScopePrefix = "/docs/"
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("scope override did not alter fingerprint")
	}
	changed = base
	changed.MaxPages++
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("page limit did not alter fingerprint")
	}
	changed = base
	changed.BrowserPages++
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("browser worker limit did not alter fingerprint")
	}
	changed = base
	changed.CrawlDelay = time.Second
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("crawl delay did not alter fingerprint")
	}
	changed = base
	changed.Reserved = "_other"
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("reserved path did not alter fingerprint")
	}
	changed = base
	changed.CaptureIdentity = "renderer-v2"
	if captureFingerprint(base) == captureFingerprint(changed) {
		t.Fatal("capture identity did not alter fingerprint")
	}
}

func TestRunRejectsSameSiteCaptureOverrideAndDifferentSiteWithoutTouchingPublicFiles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main><p>This page has enough useful static prose to establish a deterministic private capture identity.</p></main></body></html>`))
	}))
	defer server.Close()
	out := filepath.Join(t.TempDir(), "shared-output")
	cfg := DefaultConfig(server.URL, out)
	cfg.HTTPClient = server.Client()
	cfg.CaptureIdentity = "httptest-capture-v1"
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	if _, err := Run(context.Background(), cfg, &workflowProvider{}, nil); err != nil {
		t.Fatalf("initial run: %v", err)
	}
	index := filepath.Join(out, "index.html")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "user-notes.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	override := cfg
	override.Overrides.MaxPagesSet, override.Overrides.MaxPages = true, 1
	if _, err := Run(context.Background(), override, &workflowProvider{}, nil); err == nil || !strings.Contains(err.Error(), "capture settings differ") {
		t.Fatalf("same-site override error = %v", err)
	}
	changedIdentity := cfg
	changedIdentity.CaptureIdentity = "httptest-capture-v2"
	if _, err := Run(context.Background(), changedIdentity, &workflowProvider{}, nil); err == nil || !strings.Contains(err.Error(), "capture settings differ") {
		t.Fatalf("changed capture identity error = %v", err)
	}
	different := DefaultConfig("https://other.test/", out)
	if _, err := Run(context.Background(), different, nil, nil); err == nil || !strings.Contains(err.Error(), "different site") {
		t.Fatalf("different-site error = %v", err)
	}
	after, err := os.ReadFile(index)
	if err != nil || string(after) != string(before) || !fileContains(filepath.Join(out, "user-notes.txt"), "keep") {
		t.Fatalf("public output changed after rejected run: index=%q notes=%v err=%v", after, fileContains(filepath.Join(out, "user-notes.txt"), "keep"), err)
	}
}

func TestPublishMirrorReplacesOnlyPriorManagedFiles(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	write := func(root, rel, text string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(staging, "old/index.html", "old")
	write(staging, "keep/index.html", "first")
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	write(public, "notes.txt", "user-owned")
	if err := os.Remove(filepath.Join(staging, "old", "index.html")); err != nil {
		t.Fatal(err)
	}
	write(staging, "keep/index.html", "second")
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if _, err := os.Stat(filepath.Join(public, "old", "index.html")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale managed page remains: %v", err)
	}
	if !fileContains(filepath.Join(public, "keep", "index.html"), "second") {
		t.Fatal("current managed page was not updated")
	}
	if !fileContains(filepath.Join(public, "notes.txt"), "user-owned") {
		t.Fatal("user-owned file was removed")
	}
}

func TestRejectLegacyPublicTranslationStateHandlesCaseVariants(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "_KAGE", "TrAnSlAtE")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rejectLegacyPublicTranslationState(root); err == nil {
		t.Fatal("case-variant private staging was accepted")
	}
}

func TestRejectLegacyPublicTranslationStateRejectsTopAndChildSymlinks(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(map[bool]string{false: "top", true: "child"}[child], func(t *testing.T) {
			root, target := t.TempDir(), t.TempDir()
			var link string
			if child {
				if err := os.MkdirAll(filepath.Join(root, "_kage"), 0o755); err != nil {
					t.Fatal(err)
				}
				link = filepath.Join(root, "_kage", "translate")
			} else {
				link = filepath.Join(root, "_kage")
			}
			if err := os.Symlink(target, link); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "privilege") || strings.Contains(err.Error(), "1314") {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			if err := rejectLegacyPublicTranslationState(root); err == nil {
				t.Fatal("symlink private staging was accepted")
			}
		})
	}
}

func TestRunCapturesTranslatesAndPublishesPrivateWorkflow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><main><h1>Hello</h1><p>This static page has enough useful source text to remain a static capture in automatic mode.</p><a href="/shell">Shell</a><img src="/logo.png"></main></body></html>`))
		case "/shell":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><div id="app"></div><script src="/app.js"></script></body></html>`))
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("asset"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "cmake-zh"))
	cfg.HTTPClient = server.Client()
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	cfg.Renderer = &workflowRenderer{html: `<html><body><main><h1>Rendered shell</h1><p>Rendered content for the browser fallback.</p></main></body></html>`}
	provider := &workflowProvider{}
	var events []Event
	summary, err := Run(context.Background(), cfg, provider, func(event Event) { events = append(events, event) })
	if err != nil {
		t.Fatal(err)
	}
	if summary.Translation.Cancelled || len(summary.Translation.Failed) != 0 {
		t.Fatalf("summary=%+v", summary)
	}
	if !validRunID(summary.RunID) || summary.Translation.RunID != summary.RunID {
		t.Fatalf("run identity summary=%q translation=%q", summary.RunID, summary.Translation.RunID)
	}
	if !fileContains(filepath.Join(cfg.OutDir, "index.html"), "中文") {
		t.Fatal("missing published translation")
	}
	layout, err := ResolveLayout(cfg)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := urlx.ParseSeed(cfg.URL)
	if err != nil {
		t.Fatal(err)
	}
	sourceIndex := filepath.Join(layout.SourceRoot, seed.Hostname(), "index.html")
	if !fileExists(sourceIndex) {
		t.Fatal("missing private source mirror")
	}
	if !fileExists(filepath.Join(cfg.OutDir, ".kage", "diagnostics")) {
		t.Fatal("missing diagnostics directory")
	}
	if fileExists(filepath.Join(cfg.OutDir, "_kage", "translate", "state.json")) {
		t.Fatal("published private translation metadata")
	}
	summaryJSON, err := os.ReadFile(filepath.Join(cfg.OutDir, "reports", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	assertPublicSummarySchema(t, summaryJSON)
	for _, private := range []string{layout.SourceRoot, layout.TranslatedRoot, layout.DiagnosticsRoot, `"out_dir": "` + layout.SourceRoot} {
		if strings.Contains(string(summaryJSON), private) {
			t.Fatalf("public summary leaked %q: %s", private, summaryJSON)
		}
	}
	if len(events) == 0 || events[len(events)-1].Phase != "complete" {
		t.Fatalf("events=%+v", events)
	}
	if !hasEventStatus(events, "browser_fallback") || !hasEventStatus(events, "batch_shrinking") {
		t.Fatalf("missing canonical engine progress events: %+v", events)
	}
}

func TestRunRetriesRetryableCloneFailureWithFreshOwnedRenderers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><div id="app"></div><script src="app.js"></script></body></html>`))
	}))
	defer server.Close()

	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "retry"))
	cfg.HTTPClient = server.Client()
	cfg.CaptureIdentity = "factory-retry-v1"
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	first := &workflowRetryRenderer{err: errors.New("launch chrome failed temporarily")}
	second := &workflowRetryRenderer{html: `<html><body><main><h1>Recovered</h1><p>This recovered browser page contains enough useful text to translate after the coordinator retries capture.</p></main></body></html>`}
	var made int
	cfg.RendererFactory = func() clone.PageRenderer {
		made++
		if made == 1 {
			return first
		}
		return second
	}

	summary, err := Run(context.Background(), cfg, workflowPassthroughProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Clone.Failed != 0 || summary.Clone.Pages != 1 {
		t.Fatalf("summary clone=%+v, want successful retry", summary.Clone)
	}
	if made != 2 || first.closes != 1 || second.closes != 1 || first.calls != 1 || second.calls != 1 {
		t.Fatalf("factory retry renderers made=%d first=%+v second=%+v", made, first, second)
	}
}

func hasEventStatus(events []Event, want string) bool {
	for _, event := range events {
		if event.Status == want {
			return true
		}
	}
	return false
}

func TestRunResumesCaptureAndTranslationWithoutFreshRequests(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body><main><h1>Hello</h1><p>This static page has enough useful source text to remain a static capture in automatic mode.</p></main></body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "resume"))
	cfg.HTTPClient = server.Client()
	cfg.CaptureIdentity = "httptest-resume-v1"
	provider := &workflowProvider{}
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	firstCalls := provider.calls
	provider.mu.Unlock()
	mu.Lock()
	firstRequests := requests
	mu.Unlock()
	layout, err := ResolveLayout(cfg)
	if err != nil {
		t.Fatal(err)
	}
	profileBefore, err := os.ReadFile(layout.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	secondCalls := provider.calls
	provider.mu.Unlock()
	mu.Lock()
	secondRequests := requests
	mu.Unlock()
	if secondCalls != firstCalls {
		t.Fatalf("provider calls %d -> %d", firstCalls, secondCalls)
	}
	if secondRequests != firstRequests {
		t.Fatalf("clone policy/page requests %d -> %d", firstRequests, secondRequests)
	}
	profileAfter, err := os.ReadFile(layout.ProfilePath)
	if err != nil || string(profileBefore) != string(profileAfter) {
		t.Fatalf("profile changed: %q -> %q, err=%v", profileBefore, profileAfter, err)
	}
}

func TestResolveLayoutRejectsUnsafeRootsAndGitignoreComments(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{file, filepath.Join(root, ".kage", "nested"), filepath.Join(root, "_KAGE", "nested"), root + `\_kage`, filepath.VolumeName(root) + string(filepath.Separator)} {
		if _, err := ResolveLayout(DefaultConfig("https://example.test", out)); err == nil {
			t.Fatalf("accepted unsafe root %q", out)
		}
	}
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, ".gitignore"), []byte("# user comment /.kage/\n# # >>> kage private workflow >>>\n# # <<< kage private workflow <<<\nuser-entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	layout, err := ResolveLayout(DefaultConfig("https://example.test", out))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureLayout(layout); err != nil {
		t.Fatal(err)
	}
	if err := EnsureLayout(layout); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(out, ".gitignore"))
	if strings.Count(string(data), "# >>> kage private workflow >>>\n/.kage/\n# <<< kage private workflow <<<\n") != 1 || !strings.Contains(string(data), "user-entry") {
		t.Fatalf("gitignore=%q", data)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(out, link); err == nil {
		if _, err := ResolveLayout(DefaultConfig("https://example.test", link)); err == nil {
			t.Fatal("accepted symlink output")
		}
	} else {
		t.Logf("symlink test skipped: %v", err)
	}
}

func TestPublishMirrorExcludesCaseVariantInternalAndReportRoots(t *testing.T) {
	root := t.TempDir()
	staging, public := filepath.Join(root, "staging"), filepath.Join(root, "public")
	for _, rel := range []string{"Reports/hidden.html", "REPORTS/hidden.html", "_KAGE/hidden.html", ".KAGE/hidden.html", "ok/index.html"} {
		path := filepath.Join(staging, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if !fileExists(filepath.Join(public, "ok", "index.html")) {
		t.Fatal("missing public file")
	}
	for _, rel := range []string{"Reports/hidden.html", "REPORTS/hidden.html", "_KAGE/hidden.html", ".KAGE/hidden.html"} {
		if fileExists(filepath.Join(public, filepath.FromSlash(rel))) {
			t.Fatalf("published internal %s", rel)
		}
	}
}

func TestPublishMirrorRemovesOnlyVerifiedInScopeCaptureFailure(t *testing.T) {
	root := t.TempDir()
	staging, public := filepath.Join(root, "stage"), filepath.Join(root, "public")
	for _, path := range []string{filepath.Join(staging, "bad", "index.html")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "keep.html"), []byte("user"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, map[string]bool{"bad/index.html": true}); err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(public, "bad", "index.html")) || !fileExists(filepath.Join(public, "keep.html")) {
		t.Fatal("stale or unrelated public file handling is unsafe")
	}
	seed, _ := urlx.ParseSeed("https://example.test/docs/")
	cfg := clone.DefaultConfig()
	cfg.ScopePrefix = "/docs/"
	for _, raw := range []string{"https://evil.test/docs/x", "https://example.test/other", "%%%"} {
		if _, ok := cloneFailurePath(seed, cfg, clone.Failure{Kind: "page", URL: raw}); ok {
			t.Fatalf("unsafe failure accepted: %q", raw)
		}
	}
}

func TestSummaryFailuresAreSortedDeduplicatedAndByteStable(t *testing.T) {
	seed, _ := urlx.ParseSeed("https://example.test/")
	cfg := clone.DefaultConfig()
	// These two records intentionally collide under the former partial key:
	// RelPath, URL, Stage, Code, and Subcode are exactly equal. Their emitted
	// public fields differ, so both must survive and sort deterministically.
	firstFailure := diagnostics.Failure{RunID: "run", Time: time.Date(2026, 8, 3, 1, 2, 3, 0, time.UTC), URL: "https://example.test/a", RelPath: "a/index.html", Stage: diagnostics.StageTranslate, Code: "same", Subcode: "same", Message: "first message", Cause: "first cause", HTTPStatus: 400, ResponseLength: 7, ResponsePreview: "first preview", Retryable: true, Attempts: []diagnostics.Attempt{{Action: "request", Outcome: "first", Count: 1}}, Advice: []string{"first advice"}}
	secondFailure := diagnostics.Failure{RunID: "run", Time: time.Date(2026, 8, 3, 1, 2, 4, 0, time.UTC), URL: "https://example.test/a", RelPath: "a/index.html", Stage: diagnostics.StageTranslate, Code: "same", Subcode: "same", Message: "second message", Cause: "second cause", HTTPStatus: 429, ResponseLength: 8, ResponsePreview: "second preview", Retryable: false, Attempts: []diagnostics.Attempt{{Action: "request", Outcome: "second", Count: 2}}, Advice: []string{"second advice"}}
	duplicate := firstFailure
	duplicate.Internal = &diagnostics.Internal{ResponseBody: "private and never public"}
	path := filepath.Join(t.TempDir(), "summary.json")
	orders := [][]diagnostics.Failure{
		{firstFailure, secondFailure, duplicate},
		{duplicate, secondFailure, firstFailure},
		{secondFailure, firstFailure, duplicate},
	}
	var wantBytes []byte
	for orderIndex, order := range orders {
		cloneResult := clone.Result{Failures: make([]clone.Failure, len(order))}
		for index, detail := range order {
			cloneResult.Failures[index] = clone.Failure{Kind: "page", URL: "https://example.test/a", Detail: detail}
		}
		failures := summaryFailures(seed, cfg, cloneResult, translate.Report{})
		if len(failures) != 2 {
			t.Fatalf("only exact public duplicates must dedupe (order %d): %+v", orderIndex, failures)
		}
		if failures[0].Message != "first message" || failures[1].Message != "second message" {
			t.Fatalf("legacy-key ties lost deterministic total order (order %d): %+v", orderIndex, failures)
		}
		for _, failure := range failures {
			if failure.RelPath != "a/index.html" || failure.URL != "https://example.test/a" || failure.Stage != diagnostics.StageTranslate || failure.Code != "same" || failure.Subcode != "same" {
				t.Fatalf("fixture did not preserve the former key collision: %+v", failure)
			}
		}
		for repeat := 0; repeat < 2; repeat++ {
			if err := saveSummary(path, Summary{SchemaVersion: 1, Clone: publicCloneSummary(seed, cfg, cloneResult), Failures: failures}); err != nil {
				t.Fatal(err)
			}
			gotBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if wantBytes == nil {
				wantBytes = gotBytes
			} else if string(wantBytes) != string(gotBytes) {
				t.Fatalf("permuted/repeated saves differ (order %d repeat %d):\n%s\n%s", orderIndex, repeat, wantBytes, gotBytes)
			}
		}
	}
}

func assertPublicSummarySchema(t *testing.T, data []byte) {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"schema_version": true, "run_id": true, "url": true, "clone": true, "translation": true, "cancelled": true}
	for key := range value {
		if !want[key] && key != "failures" && key != "overrides" {
			t.Fatalf("unexpected summary key %q", key)
		}
	}
	for key := range want {
		if _, ok := value[key]; !ok {
			t.Fatalf("missing summary key %q", key)
		}
	}
	cloneMap, ok := value["clone"].(map[string]any)
	if !ok {
		t.Fatal("clone not object")
	}
	for key := range cloneMap {
		if key != "pages" && key != "assets" && key != "skipped" && key != "failed" {
			t.Fatalf("unexpected clone key %q", key)
		}
	}
	if len(cloneMap) != 4 {
		t.Fatalf("clone=%v", cloneMap)
	}
}

func TestGitignoreRejectsMalformedExactSentinels(t *testing.T) {
	for _, data := range []string{"# >>> kage private workflow >>>\n/.kage/\n", "# <<< kage private workflow <<<\n", "# <<< kage private workflow <<<\n/.kage/\n# >>> kage private workflow >>>\n", "# >>> kage private workflow >>>\nwrong\n# <<< kage private workflow <<<\n", "# >>> kage private workflow >>>\n/.kage/\n# <<< kage private workflow <<<\n# >>> kage private workflow >>>\n/.kage/\n# <<< kage private workflow <<<\n"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := updateGitignore(root); err == nil {
			t.Fatalf("accepted malformed %q", data)
		}
	}
}

func TestRunCancellationThenResumeReusesCompletedTranslation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<html><body><main><p>ROOT_UNIQUE: This root has enough static prose to be captured safely and links onward.</p><a href="/two"></a></main></body></html>`))
		case "/two":
			_, _ = w.Write([]byte(`<html><body><main><p>TWO_UNIQUE: This second page has enough static prose to be captured safely too.</p></main></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "resume-cancel"))
	cfg.HTTPClient = server.Client()
	cfg.Overrides.WorkersSet = true
	cfg.Overrides.Workers = 1
	cfg.Overrides.BatchSizeSet = true
	cfg.Overrides.BatchSize = 1
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	firstProvider := &cancelAfterWrittenProvider{}
	first, err := Run(ctx, cfg, firstProvider, func(event Event) {
		if event.Phase == "translate" && event.Status == "written" && event.RelPath == "index.html" {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || !first.Cancelled || firstProvider.calls < 1 {
		t.Fatalf("first=%+v err=%v calls=%d", first, err, firstProvider.calls)
	}
	layout, err := ResolveLayout(cfg)
	if err != nil {
		t.Fatal(err)
	}
	state, err := translate.LoadRunState(layout.TranslatedRoot)
	if err != nil {
		t.Fatal(err)
	}
	completedPath := "index.html"
	if page, ok := state.Pages[completedPath]; !ok || page.Status != translate.StatusWritten {
		t.Fatalf("completed page state=%+v", state.Pages)
	}
	for _, metadata := range []string{"state.json", "report.json"} {
		if !fileExists(filepath.Join(layout.TranslatedRoot, "_kage", "translate", metadata)) {
			t.Fatalf("missing persisted translation %s", metadata)
		}
	}
	cacheEntries, err := filepath.Glob(filepath.Join(layout.TranslatedRoot, "_kage", "translate", "cache", "*", "*.json"))
	if err != nil || len(cacheEntries) == 0 {
		t.Fatalf("cache entries=%v err=%v", cacheEntries, err)
	}
	secondProvider := &recordingProvider{}
	second, err := Run(context.Background(), cfg, secondProvider, nil)
	if err != nil || second.Cancelled || second.Translation.Cancelled {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	seen := secondProvider.texts()
	if len(seen) != 1 || !containsText(seen, "TWO_UNIQUE") || containsText(seen, "ROOT_UNIQUE") {
		t.Fatalf("resume provider inputs=%q", seen)
	}
	if len(second.Translation.Failed) != 0 || !fileContains(filepath.Join(cfg.OutDir, "index.html"), "中文") || !fileContains(filepath.Join(cfg.OutDir, "two", "index.html"), "中文") {
		t.Fatalf("resume did not publish both current translations: %+v", second.Translation)
	}
}

func TestRunRetryFailedTranslatesOnlyPreviouslyFailedPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<html><body><main><p>This index contains enough useful static prose to be captured without a browser during this deterministic retry test.</p><a href="/good">good</a><a href="/bad">bad</a></main></body></html>`))
		case "/good":
			_, _ = w.Write([]byte(`<html><body><main><h1>GOOD</h1><p>This good page has enough useful static prose for automatic capture.</p></main></body></html>`))
		case "/bad":
			_, _ = w.Write([]byte(`<html><body><main><h1>BAD</h1><p>This bad page has enough useful static prose for automatic capture.</p></main></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "retry"))
	cfg.HTTPClient = server.Client()
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	provider := &retryProvider{failBad: true}
	first, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Translation.Failed) != 1 || first.Translation.Failed[0] != "bad/index.html" {
		t.Fatalf("first report=%+v", first.Translation)
	}
	if first.RunID == "" || first.Translation.RunID != first.RunID || diagnostics.PublicReportReference(first.Translation.Failures[0].Detail.PublicReportPath) == "" {
		t.Fatalf("run/report identity=%+v", first)
	}
	provider.reset(false)
	cfg.RetryFailed = true
	second, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Translation.Failed) != 0 || !fileContains(filepath.Join(cfg.OutDir, "bad", "index.html"), "中文") {
		t.Fatalf("second=%+v", second.Translation)
	}
	for _, text := range provider.texts() {
		if !strings.Contains(text, "BAD") {
			t.Fatalf("non-failed page reached provider: %q", text)
		}
	}
}

func TestRunRetryFailedWithoutPriorReportStopsBeforeProviderWork(t *testing.T) {
	cfg := DefaultConfig("https://example.test/", filepath.Join(t.TempDir(), "fresh"))
	cfg.RetryFailed = true
	provider := &workflowProvider{}
	summary, err := Run(context.Background(), cfg, provider, nil)
	if err == nil || !strings.Contains(err.Error(), "requires a prior translation report") {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	if provider.calls != 0 {
		t.Fatalf("provider calls=%d, want 0", provider.calls)
	}
}

func TestRunRetryFailedWithCorruptReportStopsBeforeProviderWork(t *testing.T) {
	cfg := DefaultConfig("https://example.test/", filepath.Join(t.TempDir(), "corrupt"))
	cfg.RetryFailed = true
	layout, err := ResolveLayout(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(layout.TranslatedRoot, "_kage", "translate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.TranslatedRoot, "_kage", "translate", "report.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	provider := &workflowProvider{}
	_, err = Run(context.Background(), cfg, provider, nil)
	if err == nil || !strings.Contains(err.Error(), "requires a valid prior translation report") || provider.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, provider.calls)
	}
}

func TestRunRetryFailedEmptyReportRefreshesRunIdentity(t *testing.T) {
	cfg := DefaultConfig("https://example.test/", filepath.Join(t.TempDir(), "empty-report"))
	layout, err := ResolveLayout(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureLayout(layout); err != nil {
		t.Fatal(err)
	}
	if err := translate.SaveReport(layout.TranslatedRoot, translate.Report{RunID: "old-run", Selected: []string{"index.html"}, Succeeded: []string{"index.html"}}); err != nil {
		t.Fatal(err)
	}
	cfg.RetryFailed = true
	summary, err := Run(context.Background(), cfg, nil, nil)
	if err != nil || summary.RunID == "old-run" || summary.Translation.RunID != summary.RunID {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	reloaded, exists, err := translate.LoadReport(layout.TranslatedRoot)
	if err != nil || !exists || reloaded.RunID != summary.RunID {
		t.Fatalf("report=%+v exists=%v err=%v", reloaded, exists, err)
	}
}

func TestRunRejectsCredentialShapedExplicitRunIDBeforeProviderWork(t *testing.T) {
	cfg := DefaultConfig("https://example.test/", filepath.Join(t.TempDir(), "run-id"))
	cfg.RunID = "sk-secret-run-id"
	provider := &workflowProvider{}
	_, err := Run(context.Background(), cfg, provider, nil)
	if err == nil || provider.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, provider.calls)
	}
}

func TestWorkflowSummaryUsesGeneratedRunIDAndOverrideNames(t *testing.T) {
	cfg := DefaultConfig("https://example.test/", filepath.Join(t.TempDir(), "summary"))
	cfg.Overrides.WorkersSet, cfg.Overrides.Workers = true, 2
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, `#private-selector`
	if id := workflowRunID(""); !validRunID(id) || id == "" {
		t.Fatalf("generated run id=%q", id)
	}
	if got := overrideNames(cfg.Overrides); strings.Join(got, ",") != "selector,workers" {
		t.Fatalf("override names=%v", got)
	}
}

func TestRunPersistsAllOverrideNamesWithoutValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main><p>This page has enough ordinary prose to be captured and translated by the workflow.</p></main></body></html>`))
	}))
	defer server.Close()
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "overrides"))
	cfg.HTTPClient = server.Client()
	cfg.Overrides = Overrides{ScopePrefixSet: true, ScopePrefix: "/", MaxPagesSet: true, MaxPages: 7, SelectorSet: true, Selector: "#selector-value-sentinel", WorkersSet: true, Workers: 1, BatchSizeSet: true, BatchSize: 1, BrowserPagesSet: true, BrowserPages: 1, CrawlDelaySet: true, CrawlDelay: 0}
	summary, err := Run(context.Background(), cfg, &workflowProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"batch-size", "browser-pages", "crawl-delay", "max-pages", "scope-prefix", "selector", "workers"}
	if strings.Join(summary.Overrides, ",") != strings.Join(want, ",") {
		t.Fatalf("overrides=%v", summary.Overrides)
	}
	data, err := os.ReadFile(filepath.Join(cfg.OutDir, "reports", "summary.json"))
	if err != nil || strings.Contains(string(data), "selector-value-sentinel") || strings.Contains(string(data), `"selector":`) {
		t.Fatalf("summary=%q err=%v", data, err)
	}
}

func TestRunPropagatesGeneratedRunIDToPublicFailureArtifacts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main><p>BAD workflow prose remains long enough for strict content selection in this run.</p></main></body></html>`))
	}))
	defer server.Close()
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "run-id-failure"))
	cfg.HTTPClient = server.Client()
	cfg.Overrides.SelectorSet, cfg.Overrides.Selector = true, "main"
	summary, err := Run(context.Background(), cfg, &retryProvider{failBad: true}, nil)
	if err != nil || summary.RunID == "" || summary.Translation.RunID != summary.RunID || len(summary.Translation.Failures) != 1 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	detail := summary.Translation.Failures[0].Detail
	if detail.RunID != summary.RunID || diagnostics.PublicReportReference(detail.PublicReportPath) == "" {
		t.Fatalf("detail=%+v", detail)
	}
	public, readErr := os.ReadFile(filepath.Join(cfg.OutDir, filepath.FromSlash(detail.PublicReportPath)))
	if readErr != nil || !strings.Contains(string(public), summary.RunID) {
		t.Fatalf("public=%q err=%v", public, readErr)
	}
	stored, exists, loadErr := translate.LoadReport(filepath.Join(cfg.OutDir, ".kage", "translated"))
	if loadErr != nil || !exists || stored.RunID != summary.RunID {
		t.Fatalf("report=%+v exists=%v err=%v", stored, exists, loadErr)
	}
}

func TestRunPersistsCancelledSummary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main><h1>Hello</h1><p>This static page has enough useful source text to remain a static capture in automatic mode.</p></main></body></html>`))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "cancelled"))
	cfg.HTTPClient = server.Client()
	summary, err := Run(ctx, cfg, cancelProvider{cancel: cancel}, nil)
	if !errors.Is(err, context.Canceled) || !summary.Cancelled || !summary.Translation.Cancelled {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	if !fileContains(filepath.Join(cfg.OutDir, "reports", "summary.json"), `"cancelled": true`) {
		t.Fatal("missing persisted cancellation summary")
	}
}

type workflowRenderer struct{ html string }

func (r *workflowRenderer) Render(_ context.Context, rawURL string) (browser.RenderResult, error) {
	return browser.RenderResult{HTML: r.html, FinalURL: rawURL}, nil
}
func (r *workflowRenderer) Close() error { return nil }

type workflowRetryRenderer struct {
	html   string
	err    error
	calls  int
	closes int
}

func (r *workflowRetryRenderer) Render(_ context.Context, rawURL string) (browser.RenderResult, error) {
	r.calls++
	if r.err != nil {
		return browser.RenderResult{}, r.err
	}
	return browser.RenderResult{HTML: r.html, FinalURL: rawURL}, nil
}

func (r *workflowRetryRenderer) Close() error {
	r.closes++
	return nil
}

type workflowPassthroughProvider struct{}

func (workflowPassthroughProvider) Translate(_ context.Context, segments []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = "中文 " + segment.Text
	}
	return translate.BatchResult{Translations: translations, APIRequests: 1}, nil
}

type workflowProvider struct {
	mu    sync.Mutex
	calls int
}

type retryProvider struct {
	mu      sync.Mutex
	failBad bool
	seen    []string
}

type cancelProvider struct{ cancel context.CancelFunc }
type cancelAfterWrittenProvider struct{ calls int }

type recordingProvider struct {
	mu   sync.Mutex
	seen []string
}

func (p *cancelAfterWrittenProvider) Translate(ctx context.Context, segments []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	p.calls++
	if p.calls > 1 {
		<-ctx.Done()
		return translate.BatchResult{}, ctx.Err()
	}
	values := map[string]string{}
	for _, s := range segments {
		values[s.ID] = strings.ReplaceAll(s.Text, "ROOT_UNIQUE", "中文 ROOT_UNIQUE")
	}
	return translate.BatchResult{Translations: values, APIRequests: 1}, nil
}

func (p *recordingProvider) Translate(_ context.Context, segments []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	values := make(map[string]string, len(segments))
	for _, segment := range segments {
		p.seen = append(p.seen, segment.Text)
		translated := strings.ReplaceAll(segment.Text, "ROOT_UNIQUE", "中文 ROOT_UNIQUE")
		values[segment.ID] = strings.ReplaceAll(translated, "TWO_UNIQUE", "中文 TWO_UNIQUE")
	}
	return translate.BatchResult{Translations: values, APIRequests: 1}, nil
}

func (p *recordingProvider) texts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func containsText(values []string, want string) bool {
	for _, value := range values {
		if strings.Contains(value, want) {
			return true
		}
	}
	return false
}

func (p cancelProvider) Translate(ctx context.Context, _ []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	p.cancel()
	<-ctx.Done()
	return translate.BatchResult{}, ctx.Err()
}

func (p *retryProvider) Translate(_ context.Context, segments []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, segment := range segments {
		p.seen = append(p.seen, segment.Text)
		if p.failBad && strings.Contains(segment.Text, "BAD") {
			return translate.BatchResult{APIRequests: 1}, &translate.ProviderError{Kind: translate.ProviderErrorResponseValidation}
		}
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = strings.ReplaceAll(segment.Text, "BAD", "中文")
	}
	return translate.BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (p *retryProvider) reset(failBad bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failBad = failBad
	p.seen = nil
}

func (p *retryProvider) texts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func (p *workflowProvider) Translate(_ context.Context, segments []translate.Segment, _ string, _ translate.Glossary) (translate.BatchResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(segments) > 1 {
		return translate.BatchResult{APIRequests: 1}, &translate.ProviderError{Kind: translate.ProviderErrorResponseValidation}
	}
	text := strings.ReplaceAll(segments[0].Text, "Hello", "中文")
	return translate.BatchResult{Translations: map[string]string{segments[0].ID: text}, APIRequests: 1}, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && (info.Mode().IsRegular() || info.IsDir())
}

func fileContains(path, text string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(data), text)
}
