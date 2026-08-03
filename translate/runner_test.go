package translate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tamnd/kage/diagnostics"
)

func TestRunTranslatesSelectedPagesAndPreservesMirror(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	before := fileHashes(t, source)
	provider := &fakeProvider{}
	cfg := runnerConfig(source, out)
	var events []Event

	result, err := Run(context.Background(), cfg, provider, func(event Event) { events = append(events, event) })
	if err != nil {
		t.Fatal(err)
	}
	if result.OutDir != out || len(result.Report.Selected) != 2 || len(result.Report.Succeeded) != 2 || len(result.Report.Failed) != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if result.Report.CacheHits < 2 || result.Report.APIRequests != 2 || provider.callCount() != 2 {
		t.Fatalf("cache/API accounting: report %#v, calls %d", result.Report, provider.callCount())
	}
	if len(events) == 0 || events[len(events)-1].Completed != 2 {
		t.Fatalf("unexpected events: %#v", events)
	}

	for _, rel := range []string{"selected/a.html", "selected/b.html"} {
		data, readErr := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if readErr != nil {
			t.Fatal(readErr)
		}
		text := string(data)
		if !strings.Contains(text, "重复内容") || !strings.Contains(text, "中文") {
			t.Fatalf("page %s was not translated: %s", rel, text)
		}
		if !strings.Contains(text, `data-note="English attribute"`) || !strings.Contains(text, `printf(&#34;hello&#34;)`) {
			t.Fatalf("page %s changed protected HTML/code: %s", rel, text)
		}
	}
	for _, rel := range []string{"other.html", "assets/site.css"} {
		sourceData, _ := os.ReadFile(filepath.Join(source, filepath.FromSlash(rel)))
		outputData, readErr := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if readErr != nil || string(outputData) != string(sourceData) {
			t.Fatalf("unselected file %s changed: %q, err %v", rel, outputData, readErr)
		}
	}
	if after := fileHashes(t, source); !equalStringMaps(before, after) {
		t.Fatalf("source mirror changed:\n before %#v\n after %#v", before, after)
	}
	state, err := LoadRunState(out)
	if err != nil || len(state.Pages) != 2 {
		t.Fatalf("state = %#v, err %v", state, err)
	}
	for _, page := range state.Pages {
		if page.Status != StatusWritten {
			t.Fatalf("page did not reach written: %#v", page)
		}
	}
}

func TestRunResumesAndRepairsOnlyStalePages(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	provider := &fakeProvider{}
	cfg := runnerConfig(source, out)
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	initialCalls := provider.callCount()
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	if provider.callCount() != initialCalls {
		t.Fatalf("current pages called provider again: %d -> %d", initialCalls, provider.callCount())
	}

	changedPath := filepath.Join(source, "selected", "a.html")
	data, _ := os.ReadFile(changedPath)
	changed := strings.Replace(string(data), "Unique A.", "Brand new source.", 1)
	if err := os.WriteFile(changedPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	afterSourceChange := provider.callCount()
	if afterSourceChange != initialCalls+1 {
		t.Fatalf("source change provider calls = %d, want %d", afterSourceChange, initialCalls+1)
	}

	destination := filepath.Join(out, "selected", "b.html")
	if err := os.WriteFile(destination, []byte("corrupted output"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	if provider.callCount() != afterSourceChange {
		t.Fatalf("cached repair called provider: %d -> %d", afterSourceChange, provider.callCount())
	}
	repaired, _ := os.ReadFile(destination)
	if !strings.Contains(string(repaired), "重复内容") {
		t.Fatalf("corrupt destination was not repaired: %s", repaired)
	}
}

func TestRunRejectsIncompatibleResumeBeforeProviderCalls(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	cfg := runnerConfig(source, out)
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{}
	cfg.Model = "different-model"
	if _, err := Run(context.Background(), cfg, provider, nil); err == nil {
		t.Fatal("incompatible resumed configuration was accepted")
	}
	if provider.callCount() != 0 {
		t.Fatalf("provider called before compatibility failure: %d", provider.callCount())
	}
}

func TestRunAllowReconfigureReprocessesPages(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	cfg := runnerConfig(source, out)
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	reconfigured := &fakeProvider{}
	cfg.Model = "different-model"
	cfg.AllowReconfigure = true
	result, err := Run(context.Background(), cfg, reconfigured, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 2 || reconfigured.callCount() != 2 {
		t.Fatalf("result=%+v provider calls=%d", result.Report, reconfigured.callCount())
	}
	state, err := LoadRunState(out)
	snapshot, exists, snapshotErr := LoadConfigSnapshot(out)
	if snapshotErr != nil || !exists || snapshot.Model != "different-model" || err != nil || state.Pages["selected/a.html"].ConfigFingerprint != snapshot.Fingerprint {
		t.Fatalf("state=%+v err=%v snapshot=%+v exists=%v snapshotErr=%v", state, err, snapshot, exists, snapshotErr)
	}
}

func TestRunAllowReconfigureRetainsPrivateCacheAndGeneratedOutputs(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	cfg := runnerConfig(source, out)
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	privatePath := filepath.Join(out, cfg.Reserved, "translate", "private-output.txt")
	if err := os.WriteFile(privatePath, []byte("private generated output"), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(out, cfg.Reserved, "translate", "cache")
	cacheFiles, err := filepath.Glob(filepath.Join(cacheRoot, "*", "*.json"))
	if err != nil || len(cacheFiles) == 0 {
		t.Fatalf("cache files=%v err=%v", cacheFiles, err)
	}
	cfg.Model = "different-model"
	cfg.AllowReconfigure = true
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(privatePath); err != nil {
		t.Fatalf("private generated output was removed: %v", err)
	}
	for _, path := range cacheFiles {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("retained cache entry %q was removed: %v", path, err)
		}
	}
}

func TestRunResumesLegacySnapshotWhenProfileRuleIsZero(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	cfg := runnerConfig(source, out)
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	glossary, err := LoadGlossary(cfg.GlossaryPath)
	if err != nil {
		t.Fatal(err)
	}
	legacy := legacyConfigFingerprint(cfg, glossary)
	snapshot, exists, err := LoadConfigSnapshot(out)
	if err != nil || !exists {
		t.Fatalf("snapshot=%+v exists=%v err=%v", snapshot, exists, err)
	}
	snapshot.Fingerprint = legacy
	if err := SaveConfigSnapshot(out, snapshot); err != nil {
		t.Fatal(err)
	}
	state, err := LoadRunState(out)
	if err != nil {
		t.Fatal(err)
	}
	for rel, page := range state.Pages {
		page.ConfigFingerprint = legacy
		state.Pages[rel] = page
	}
	if err := SaveRunState(out, state); err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{}
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil || provider.callCount() != 0 || len(result.Report.Succeeded) != 2 {
		t.Fatalf("result=%+v calls=%d err=%v", result.Report, provider.callCount(), err)
	}
}

func TestRunReturnsSortedScopeDecisions(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	writeTestFile(t, filepath.Join(source, "z.html"), `<body><main><p>z text</p></main></body>`)
	writeTestFile(t, filepath.Join(source, "a.html"), `<body><main><p>a text</p></main></body>`)
	cfg := DefaultConfig(source)
	cfg.OutDir = filepath.Join(root, "out")
	cfg.Workers = 2
	result, err := Run(context.Background(), cfg, &fakeProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ScopeDecisions) != 2 || result.ScopeDecisions[0].RelPath != "a.html" || result.ScopeDecisions[1].RelPath != "z.html" {
		t.Fatalf("decisions=%+v", result.ScopeDecisions)
	}
}

func TestRunScopeDecisionsDescribeOnlyPagesProcessedThisRun(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	cfg := runnerConfig(source, out)
	first, err := Run(context.Background(), cfg, &fakeProvider{}, nil)
	if err != nil || len(first.ScopeDecisions) != 2 {
		t.Fatalf("first=%+v err=%v", first.ScopeDecisions, err)
	}
	second, err := Run(context.Background(), cfg, &fakeProvider{}, nil)
	if err != nil || len(second.ScopeDecisions) != 0 || len(second.Report.Succeeded) != 2 {
		t.Fatalf("second decisions=%+v report=%+v err=%v", second.ScopeDecisions, second.Report, err)
	}
}

func TestRunPersistsCancellationAndResumes(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeRunnerFixture(t, source)
	ctx, cancel := context.WithCancel(context.Background())
	provider := &fakeProvider{afterCall: func(call int) {
		if call == 1 {
			cancel()
		}
	}}
	cfg := runnerConfig(source, out)
	result, err := Run(ctx, cfg, provider, nil)
	if err == nil || !result.Report.Cancelled {
		t.Fatalf("cancelled run = result %#v, err %v", result, err)
	}
	if result.Report.APIRequests != 1 {
		t.Fatalf("cancelled request count = %d", result.Report.APIRequests)
	}
	if _, statErr := os.Stat(metadataPath(out, "state.json")); statErr != nil {
		t.Fatalf("cancelled state not persisted: %v", statErr)
	}
	if _, statErr := os.Stat(metadataPath(out, "report.json")); statErr != nil {
		t.Fatalf("cancelled report not persisted: %v", statErr)
	}

	resumer := &fakeProvider{}
	result, err = Run(context.Background(), cfg, resumer, nil)
	if err != nil || len(result.Report.Succeeded) != 2 {
		t.Fatalf("resume = result %#v, err %v", result, err)
	}
	if resumer.callCount() > 1 {
		t.Fatalf("resume ignored cached completed work: %d calls", resumer.callCount())
	}
}

func TestRunBoundsPageWorkerConcurrency(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	for index := 0; index < 4; index++ {
		writeTestFile(t, filepath.Join(source, fmt.Sprintf("page-%d.html", index)), fmt.Sprintf(
			`<!doctype html><html><body><main><p>Unique page number %d text.</p></main></body></html>`, index))
	}
	provider := &concurrencyProvider{}
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 2
	cfg.BatchSize = 10
	cfg.Selector = "main"
	if _, err := Run(context.Background(), cfg, provider, nil); err != nil {
		t.Fatal(err)
	}
	if provider.maximum() < 2 || provider.maximum() > cfg.Workers {
		t.Fatalf("maximum provider concurrency = %d, workers = %d", provider.maximum(), cfg.Workers)
	}
}

func TestRunReusesFirstConcurrentTranslationForSharedSource(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	page := `<!doctype html><html><body><main><p>Shared prose.</p></main></body></html>`
	writeTestFile(t, filepath.Join(source, "a.html"), page)
	writeTestFile(t, filepath.Join(source, "b.html"), page)

	provider := newDivergentConcurrentProvider()
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 2
	cfg.BatchSize = 1
	cfg.Selector = "main"
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 2 || len(result.Report.Failed) != 0 {
		t.Fatalf("unexpected result: %#v", result.Report)
	}
	left, err := os.ReadFile(filepath.Join(out, "a.html"))
	if err != nil {
		t.Fatal(err)
	}
	right, err := os.ReadFile(filepath.Join(out, "b.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(left) != string(right) {
		t.Fatalf("shared source produced inconsistent cached translations:\n%s\n%s", left, right)
	}
	if !strings.Contains(string(left), "共享译文一。") && !strings.Contains(string(left), "共享译文二。") {
		t.Fatalf("shared source was not translated: %s", left)
	}
}

func TestRunContinuesAfterPageLevelScopeFailure(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "bad.html"), `<html><body><nav>tiny</nav></body></html>`)
	writeTestFile(t, filepath.Join(source, "good.html"), `<html><body><main><p>Good source text.</p></main></body></html>`)
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 1
	cfg.Selector = "main"
	result, err := Run(context.Background(), cfg, &fakeProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 1 || len(result.Report.Failed) != 1 || result.Report.Failed[0] != "bad.html" {
		t.Fatalf("unexpected partial result: %#v", result.Report)
	}
	state, err := LoadRunState(out)
	if err != nil || state.Pages["bad.html"].Failure != FailureContentScope {
		t.Fatalf("failure state = %#v, err %v", state.Pages["bad.html"], err)
	}
}

func TestRunRetriesOnlyMarkerInvalidBatchSegmentsIndividually(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "page.html"),
		`<!doctype html><html><body><main><p>First prose.</p><p>Second prose.</p></main></body></html>`)
	provider := &markerRetryProvider{}
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 1
	cfg.BatchSize = 20
	cfg.Selector = "main"

	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 1 || len(result.Report.Failed) != 0 {
		t.Fatalf("unexpected result: %#v", result.Report)
	}
	if result.Report.APIRequests != 2 || provider.callCount() != 2 {
		t.Fatalf("API requests = %d, provider calls = %d, want one batch and one singleton retry",
			result.Report.APIRequests, provider.callCount())
	}
	data, err := os.ReadFile(filepath.Join(out, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "第一段。") || !strings.Contains(string(data), "第二段。") {
		t.Fatalf("singleton retry did not produce complete translation: %s", data)
	}
}

func TestRunSplitsMarkerInvalidSingletonIntoTextNodes(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "page.html"),
		`<!doctype html><html><body><main><p>How to use shell commands inside <strong>GDB</strong></p></main></body></html>`)
	provider := &markerSplitFallbackProvider{}
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 1
	cfg.BatchSize = 20
	cfg.Selector = "main"

	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 1 || len(result.Report.Failed) != 0 {
		t.Fatalf("unexpected result: %#v", result.Report)
	}
	if result.Report.APIRequests != 4 || provider.callCount() != 4 {
		t.Fatalf("API requests = %d, provider calls = %d, want batch, singleton, and two text-node calls",
			result.Report.APIRequests, provider.callCount())
	}
	data, err := os.ReadFile(filepath.Join(out, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "如何在 ") || !strings.Contains(string(data), "GDB 中使用 shell 命令") {
		t.Fatalf("text-node fallback did not produce a complete translation: %s", data)
	}
}

func TestRunSplitsMarkerInvalidSingletonAroundProtectedNodes(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "page.html"),
		`<!doctype html><html><body><main><p>The extension is <code>.cmake</code>, standard for files in <code>CMakeLists.txt</code></p></main></body></html>`)
	provider := &markerSplitFallbackProvider{}
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 1
	cfg.BatchSize = 20
	cfg.Selector = "main"

	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Succeeded) != 1 || len(result.Report.Failed) != 0 {
		t.Fatalf("unexpected result: %#v", result.Report)
	}
	if result.Report.APIRequests != 4 || provider.callCount() != 4 {
		t.Fatalf("API requests = %d, provider calls = %d, want batch, singleton, and two text-node calls",
			result.Report.APIRequests, provider.callCount())
	}
	data, err := os.ReadFile(filepath.Join(out, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	if !strings.Contains(page, "扩展名是 <code>.cmake</code>") ||
		!strings.Contains(page, "文件的标准扩展名 <code>CMakeLists.txt</code>") {
		t.Fatalf("protected-node fallback did not produce a complete translation: %s", page)
	}
}

func TestRunSplitsFormatInvalidBatchesUntilOnlyBadNodeFails(t *testing.T) {
	provider := &formatFailingProvider{failText: "BAD"}
	cfg := fixtureConfig(t, `<main><p>GOOD A</p><p>BAD</p><p>GOOD B</p></main>`)
	cfg.BatchSize = 4
	var progress []Event
	cfg.Progress = func(event Event) { progress = append(progress, event) }
	sink := &recordingSink{}
	cfg.FailureSink = sink
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Failed) != 1 {
		t.Fatalf("%+v", result.Report)
	}
	if !slices.Equal(provider.batchSizes, []int{3, 3, 3, 1, 2, 2, 2, 1, 1, 1, 1}) {
		t.Fatalf("batch sizes = %v", provider.batchSizes)
	}
	detail := result.Report.Failures[0].Detail
	if detail.Subcode != ResponseNotJSON || len(detail.Attempts) == 0 {
		t.Fatalf("detail = %+v", detail)
	}
	if len(sink.failures) != 1 || sink.failures[0].RelPath != "page.html" {
		t.Fatalf("sink failures = %+v", sink.failures)
	}
	if !containsProgressStage(progress, "batch_shrinking") {
		t.Fatalf("missing real split progress: %+v", progress)
	}
}

func TestRunRetriesDeepSeekShapedFormatErrorBeforeSplitting(t *testing.T) {
	cfg := fixtureConfig(t, `<main><p>ONE</p><p>TWO</p><p>THREE</p></main>`)
	cfg.BatchSize, cfg.Workers = 3, 1
	provider := &sameBatchRecoveryProvider{}
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil || len(result.Report.Failed) != 0 || result.Report.APIRequests != 2 {
		t.Fatalf("result=%+v err=%v", result.Report, err)
	}
	if got := provider.sizes(); !slices.Equal(got, []int{3, 3}) {
		t.Fatalf("same-batch recovery sizes=%v", got)
	}
	if err := os.Remove(metadataPath(cfg.OutDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	second, err := Run(context.Background(), cfg, provider, nil)
	if err != nil || second.Report.APIRequests != 0 || second.Report.CacheHits != 3 || len(provider.sizes()) != 2 {
		t.Fatalf("second=%+v calls=%v err=%v", second.Report, provider.sizes(), err)
	}
}

func TestRunSerializesConcurrentWorkerProgress(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.html", "b.html", "c.html"} {
		writeTestFile(t, filepath.Join(root, "source", name), `<html><body><main><p>FIRST worker prose has sufficient meaningful words to translate.</p><p>SECOND worker prose has sufficient meaningful words to translate.</p></main></body></html>`)
	}
	cfg := DefaultConfig(filepath.Join(root, "source"))
	cfg.OutDir, cfg.Workers, cfg.BatchSize = filepath.Join(root, "out"), 3, 2
	var callback sync.Mutex
	var concurrent atomic.Bool
	var shrinks atomic.Int32
	collector := func(event Event) {
		if !callback.TryLock() {
			concurrent.Store(true)
			return
		}
		defer callback.Unlock()
		if event.Stage == "batch_shrinking" {
			shrinks.Add(1)
		}
		time.Sleep(time.Millisecond)
	}
	cfg.Progress = collector
	result, err := Run(context.Background(), cfg, concurrentShrinkProvider{}, collector)
	if err != nil || len(result.Report.Failed) != 0 || concurrent.Load() || shrinks.Load() == 0 {
		t.Fatalf("result=%+v err=%v concurrent=%v shrinks=%d", result.Report, err, concurrent.Load(), shrinks.Load())
	}
}

func containsProgressStage(events []Event, want string) bool {
	for _, event := range events {
		if event.Stage == want {
			return true
		}
	}
	return false
}

func TestRunReportsProtectedMarkerMismatchAfterFallback(t *testing.T) {
	cfg := fixtureConfig(t, `<main><p>How to use <strong>GDB</strong></p></main>`)
	provider := &alwaysMarkerMismatchProvider{}
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Report.Failed) != 1 || len(result.Report.Failures) != 1 {
		t.Fatalf("result = %+v", result.Report)
	}
	if result.Report.Failures[0].Detail.Subcode != ResponseProtectedMarker {
		t.Fatalf("detail = %+v", result.Report.Failures[0].Detail)
	}
	if provider.callCount() < 3 {
		t.Fatalf("provider calls = %d, want singleton retry and text-node fallback", provider.callCount())
	}
}

func TestRunFallsBackAfterProtectedMarkerProviderErrorRetries(t *testing.T) {
	cfg := fixtureConfig(t, `<main><p>Use <code>cmake</code> carefully.</p></main>`)
	cfg.Workers = 1
	provider := &protectedMarkerProvider{}
	result, err := Run(context.Background(), cfg, provider, nil)
	if err != nil || len(result.Report.Failed) != 0 || provider.callCount() != 5 {
		t.Fatalf("result=%+v calls=%d err=%v", result.Report, provider.callCount(), err)
	}
	second, err := Run(context.Background(), cfg, provider, nil)
	if err != nil || len(second.Report.Failed) != 0 || second.Report.APIRequests != 0 || provider.callCount() != 5 {
		t.Fatalf("second=%+v calls=%d err=%v", second.Report, provider.callCount(), err)
	}
}

func TestRunRetainsPageOutcomeWhenFailureSinkCannotPersist(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	writeTestFile(t, filepath.Join(source, "bad.html"), `<html><body><main><p>BAD</p></main></body></html>`)
	writeTestFile(t, filepath.Join(source, "good.html"), `<html><body><main><p>GOOD</p></main></body></html>`)
	cfg := DefaultConfig(source)
	cfg.OutDir = filepath.Join(root, "out")
	cfg.Workers = 1
	cfg.Selector = "main"
	cfg.FailureSink = failingSink{}
	result, err := Run(context.Background(), cfg, &sinkFailureProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Report.Failed, []string{"bad.html"}) || !slices.Equal(result.Report.Succeeded, []string{"good.html"}) {
		t.Fatalf("outcomes = %+v", result.Report)
	}
	detail := result.Report.Failures[0].Detail
	if detail.Stage != diagnostics.StageValidate || detail.Code != "model_response_format_invalid" || detail.Subcode != ResponseNotJSON ||
		detail.Cause != "api_key=[REDACTED]; diagnostic_write_failed" {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Internal != nil || detail.DiagnosticPath != "" {
		t.Fatalf("report leaked internal diagnostic data: %+v", detail)
	}
	state, stateErr := LoadRunState(cfg.OutDir)
	if stateErr != nil || state.Pages["bad.html"].Status != StatusFailed {
		t.Fatalf("state = %+v, err %v", state, stateErr)
	}
}

func TestRunReportsPublicDiagnosticPathWithoutInternalData(t *testing.T) {
	cfg := fixtureConfig(t, `<main><p>BAD</p></main>`)
	cfg.FailureSink = diagnosticPathSink{}
	result, err := Run(context.Background(), cfg, &sinkFailureProvider{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	detail := result.Report.Failures[0].Detail
	if detail.PublicReportPath != "reports/errors/report.json" || detail.DiagnosticPath != "" || detail.Internal != nil {
		t.Fatalf("diagnostic paths = %+v", detail)
	}
	data, readErr := os.ReadFile(metadataPath(cfg.OutDir, "report.json"))
	if readErr != nil || strings.Contains(string(data), "internal/report.json") || strings.Contains(string(data), "internal payload") {
		t.Fatalf("serialized report = %q, err %v", data, readErr)
	}
}

type fakeProvider struct {
	mu        sync.Mutex
	calls     int
	afterCall func(int)
}

type recordingSink struct {
	failures []diagnostics.Failure
}

type failingSink struct{}

func (failingSink) Record(diagnostics.Failure) (diagnostics.Failure, error) {
	return diagnostics.Failure{}, fmt.Errorf("diagnostic persistence unavailable")
}

type diagnosticPathSink struct{}

func (diagnosticPathSink) Record(failure diagnostics.Failure) (diagnostics.Failure, error) {
	failure.PublicReportPath = "reports/errors/report.json"
	failure.DiagnosticPath = "internal/report.json"
	failure.Internal = &diagnostics.Internal{ResponseBody: "internal payload"}
	return failure, nil
}

type sinkFailureProvider struct{}

func (*sinkFailureProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	for _, segment := range segments {
		if strings.Contains(segment.Text, "BAD") {
			return BatchResult{APIRequests: 1}, &ProviderError{Kind: ProviderErrorResponseValidation, Failure: diagnostics.Failure{
				Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: ResponseNotJSON,
				Message: "model response format invalid", Cause: "api_key=sk-sensitive-sentinel", Internal: &diagnostics.Internal{ResponseBody: "internal payload"},
			}}
		}
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = segment.Text
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (sink *recordingSink) Record(failure diagnostics.Failure) (diagnostics.Failure, error) {
	sink.failures = append(sink.failures, failure)
	failure.PublicReportPath = "reports/errors/report.json"
	failure.DiagnosticPath = "internal/report.json"
	return failure, nil
}

type formatFailingProvider struct {
	failText   string
	batchSizes []int
}

type sameBatchRecoveryProvider struct {
	mu         sync.Mutex
	batchSizes []int
}

func (provider *sameBatchRecoveryProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.batchSizes = append(provider.batchSizes, len(segments))
	call := len(provider.batchSizes)
	provider.mu.Unlock()
	if call == 1 {
		return BatchResult{APIRequests: 1}, &ProviderError{Kind: ProviderErrorResponseValidation, Failure: diagnostics.Failure{Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: ResponseNotJSON}}
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = segment.Text
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *sameBatchRecoveryProvider) sizes() []int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return append([]int(nil), provider.batchSizes...)
}

type concurrentShrinkProvider struct{}

func (concurrentShrinkProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	if len(segments) > 1 {
		return BatchResult{APIRequests: 1}, &ProviderError{Kind: ProviderErrorResponseValidation, Failure: diagnostics.Failure{Subcode: ResponseNotJSON}}
	}
	return BatchResult{Translations: map[string]string{segments[0].ID: segments[0].Text}, APIRequests: 1}, nil
}

func (provider *formatFailingProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.batchSizes = append(provider.batchSizes, len(segments))
	for _, segment := range segments {
		if strings.Contains(segment.Text, provider.failText) {
			return BatchResult{APIRequests: 1}, &ProviderError{
				Kind: ProviderErrorResponseValidation,
				Failure: diagnostics.Failure{
					Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: ResponseNotJSON,
					Message: "model response format invalid", Attempts: []diagnostics.Attempt{{Action: "provider", Outcome: "not_json", Count: 1}},
				},
			}
		}
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = segment.Text
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

type alwaysMarkerMismatchProvider struct {
	calls int
}

func (provider *alwaysMarkerMismatchProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.calls++
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = segment.Text + "[[KAGE_T0]]"
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *alwaysMarkerMismatchProvider) callCount() int { return provider.calls }

type protectedMarkerProvider struct{ calls int }

func (provider *protectedMarkerProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.calls++
	if provider.calls <= maxFormatRecoverySameBatchTry {
		return BatchResult{APIRequests: 1}, &ProviderError{Kind: ProviderErrorResponseValidation, Failure: diagnostics.Failure{Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: ResponseProtectedMarker}}
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = segment.Text
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *protectedMarkerProvider) callCount() int { return provider.calls }

func (provider *fakeProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.calls++
	call := provider.calls
	afterCall := provider.afterCall
	provider.mu.Unlock()
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		if strings.Contains(segment.Text, "<main") || strings.Contains(segment.Text, "<html") {
			return BatchResult{APIRequests: 1}, fmt.Errorf("provider received HTML")
		}
		text := segment.Text
		for source, target := range map[string]string{
			"Shared title":       "共享标题",
			"Repeated prose.":    "重复内容。",
			"Unique A.":          "中文甲。",
			"Unique B.":          "中文乙。",
			"Brand new source.":  "全新中文。",
			"Use ":               "使用 ",
			" here.":             " 于此。",
			"Good source text.":  "良好中文。",
			"Unique page number": "中文页面编号",
			" text.":             " 内容。",
		} {
			text = strings.ReplaceAll(text, source, target)
		}
		translations[segment.ID] = text
	}
	if afterCall != nil {
		afterCall(call)
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *fakeProvider) callCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.calls
}

type concurrencyProvider struct {
	mu        sync.Mutex
	active    int
	maxActive int
}

type divergentConcurrentProvider struct {
	mu    sync.Mutex
	calls int
	ready chan struct{}
}

func newDivergentConcurrentProvider() *divergentConcurrentProvider {
	return &divergentConcurrentProvider{ready: make(chan struct{})}
}

func (provider *divergentConcurrentProvider) Translate(ctx context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.calls++
	call := provider.calls
	if call == 2 {
		close(provider.ready)
	}
	provider.mu.Unlock()
	select {
	case <-ctx.Done():
		return BatchResult{}, ctx.Err()
	case <-provider.ready:
	}
	translation := "共享译文一。"
	if call == 2 {
		translation = "共享译文二。"
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = strings.ReplaceAll(segment.Text, "Shared prose.", translation)
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

type markerRetryProvider struct {
	mu    sync.Mutex
	calls int
}

type markerSplitFallbackProvider struct {
	mu    sync.Mutex
	calls int
}

func (provider *markerSplitFallbackProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.calls++
	provider.mu.Unlock()
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		text := strings.ReplaceAll(segment.Text, "How to use shell commands inside ", "如何在 ")
		text = strings.ReplaceAll(text, "GDB", "GDB 中使用 shell 命令")
		text = strings.ReplaceAll(text, "The extension is ", "扩展名是 ")
		text = strings.ReplaceAll(text, ", standard for files in ", "，文件的标准扩展名 ")
		if strings.Contains(segment.Text, "[[KAGE_T") {
			text = strings.Replace(text, "[[/KAGE_T0]]", "", 1)
		}
		translations[segment.ID] = text
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *markerSplitFallbackProvider) callCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.calls
}

func (provider *markerRetryProvider) Translate(_ context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.calls++
	provider.mu.Unlock()
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		text := strings.ReplaceAll(segment.Text, "First prose.", "第一段。")
		text = strings.ReplaceAll(text, "Second prose.", "第二段。")
		translations[segment.ID] = text
	}
	if len(segments) > 1 {
		first := segments[0].ID
		translations[first] = strings.Replace(translations[first], "[[KAGE_T0]]", "", 1)
	}
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *markerRetryProvider) callCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.calls
}

func (provider *concurrencyProvider) Translate(ctx context.Context, segments []Segment, _ string, _ Glossary) (BatchResult, error) {
	provider.mu.Lock()
	provider.active++
	if provider.active > provider.maxActive {
		provider.maxActive = provider.active
	}
	provider.mu.Unlock()
	select {
	case <-ctx.Done():
		provider.mu.Lock()
		provider.active--
		provider.mu.Unlock()
		return BatchResult{}, ctx.Err()
	case <-time.After(40 * time.Millisecond):
	}
	translations := make(map[string]string, len(segments))
	for _, segment := range segments {
		translations[segment.ID] = strings.ReplaceAll(segment.Text, "Unique", "中文")
	}
	provider.mu.Lock()
	provider.active--
	provider.mu.Unlock()
	return BatchResult{Translations: translations, APIRequests: 1}, nil
}

func (provider *concurrencyProvider) maximum() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.maxActive
}

func runnerConfig(source, out string) Config {
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Include = []string{"selected/**"}
	cfg.BatchSize = 20
	cfg.Workers = 1
	cfg.Selector = "main"
	return cfg
}

func fixtureConfig(t *testing.T, body string) Config {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	writeTestFile(t, filepath.Join(source, "page.html"), "<!doctype html><html><body>"+body+"</body></html>")
	cfg := DefaultConfig(source)
	cfg.OutDir = filepath.Join(root, "out")
	cfg.Workers = 1
	cfg.Selector = "main"
	return cfg
}

func writeRunnerFixture(t *testing.T, source string) {
	t.Helper()
	page := func(unique string) string {
		return `<!doctype html><html><head><title>Shared title</title></head><body>` +
			`<main data-note="English attribute"><p>Repeated prose.</p><p>` + unique +
			`</p><p>Use <code>printf("hello")</code> here.</p></main></body></html>`
	}
	writeTestFile(t, filepath.Join(source, "selected", "a.html"), page("Unique A."))
	writeTestFile(t, filepath.Join(source, "selected", "b.html"), page("Unique B."))
	writeTestFile(t, filepath.Join(source, "other.html"), `<html><body>Unselected English.</body></html>`)
	writeTestFile(t, filepath.Join(source, "assets", "site.css"), `body { color: black; }`)
}

func fileHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	result := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		hash, err := hashRegularFile(path)
		if err != nil {
			return err
		}
		result[filepath.ToSlash(rel)] = hash
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func equalStringMaps(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	keys := make([]string, 0, len(left))
	for key := range left {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if left[key] != right[key] {
			return false
		}
	}
	return true
}
