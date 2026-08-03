package translate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/tamnd/kage/diagnostics"
	"golang.org/x/net/html"
)

const (
	providerName                  = "deepseek"
	maxFormatRecoverySameBatchTry = 3
)

// Event reports actual completed work without estimates.
type Event struct {
	Stage, RelPath, Action string
	Completed              int
	Total                  int
	CacheHits              int
	APIRequests            int
	Failed                 int
	Failure                *diagnostics.Failure
}

// Result identifies the translated mirror and its final run report.
// ScopeDecisions contains only pages whose content scope was evaluated during
// this invocation; already-current pages retain their state without reparsing.
type Result struct {
	OutDir         string
	Report         Report
	ScopeDecisions []ScopeDecision
}

// EmitFunc receives serialized progress events from a run.
type EmitFunc func(Event)

type pageOutcome struct {
	relPath     string
	succeeded   bool
	failed      bool
	skipped     bool
	cancelled   bool
	cacheHits   int
	apiRequests int
	fatal       error
	failure     *diagnostics.Failure
}

type runCoordinator struct {
	cfg            Config
	provider       Provider
	glossary       Glossary
	fingerprint    string
	cache          *Cache
	stateRoot      string
	state          RunState
	stateMu        sync.Mutex
	progressMu     sync.Mutex
	scopeDecisions []ScopeDecision
}

type keyedSegment struct {
	segment Segment
	key     string
}

// Run constructs or resumes an independent translated mirror.
func Run(ctx context.Context, cfg Config, provider Provider, emit EmitFunc) (Result, error) {
	result := Result{OutDir: cfg.OutDir}
	if ctx == nil {
		ctx = context.Background()
	}
	if provider == nil {
		return result, fmt.Errorf("translation provider is required")
	}
	// Workers can emit batch-recovery events while the coordinator emits page
	// outcomes. Preserve the public callback split, but serialize both routes.
	var progressMu sync.Mutex
	configuredProgress := cfg.Progress
	cfg.Progress = func(event Event) {
		progressMu.Lock()
		defer progressMu.Unlock()
		if configuredProgress != nil {
			configuredProgress(event)
		}
	}
	emitOutcome := func(event Event) {
		if emit == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		emit(event)
	}
	if err := cfg.Validate(); err != nil {
		return result, err
	}
	if err := ValidateSelector(cfg.Selector); err != nil {
		return result, err
	}
	glossary, err := LoadGlossary(cfg.GlossaryPath)
	if err != nil {
		return result, err
	}
	pages, err := DiscoverPages(cfg)
	if err != nil {
		return result, err
	}
	fingerprint := ConfigFingerprint(cfg, glossary)
	snapshot := ConfigSnapshot{
		SchemaVersion:  stateSchemaVersion,
		TargetLanguage: strings.TrimSpace(cfg.TargetLanguage),
		Provider:       providerName,
		Model:          strings.TrimSpace(cfg.Model),
		PromptVersion:  PromptVersion,
		Scope:          cfg.Scope,
		Selector:       strings.TrimSpace(cfg.Selector),
		GlossaryDigest: glossary.Digest,
		Fingerprint:    fingerprint,
	}
	snapshotExists := false
	reconfigure := false
	if _, statErr := os.Lstat(cfg.OutDir); statErr == nil {
		stored, exists, loadErr := LoadConfigSnapshot(cfg.OutDir)
		if loadErr != nil {
			return result, loadErr
		}
		if exists && !stored.CompatibleWith(snapshot) {
			if !cfg.AllowReconfigure {
				return result, fmt.Errorf("translation output uses incompatible settings")
			}
			reconfigure = true
		}
		snapshotExists = exists
	} else if !os.IsNotExist(statErr) {
		return result, fmt.Errorf("translation output directory could not be inspected")
	}

	preserve := make(map[string]bool, len(pages))
	for _, page := range pages {
		preserve[page.RelPath] = true
	}
	if err := copyMirror(cfg, preserve); err != nil {
		return result, err
	}
	if !snapshotExists || reconfigure {
		if err := SaveConfigSnapshot(cfg.OutDir, snapshot); err != nil {
			return result, err
		}
	}
	state, err := LoadRunState(cfg.OutDir)
	if err != nil {
		return result, err
	}
	if reconfigure {
		for rel, page := range state.Pages {
			page.ConfigFingerprint = fingerprint
			page.OutputHash = ""
			page.Failure = ""
			page.Status = StatusPending
			state.Pages[rel] = page
		}
		if err := SaveRunState(cfg.OutDir, state); err != nil {
			return result, err
		}
	}
	coordinator := &runCoordinator{
		cfg: cfg, provider: provider, glossary: glossary, fingerprint: fingerprint,
		cache:     NewCache(filepath.Join(cfg.OutDir, cfg.Reserved, "translate", "cache")),
		stateRoot: cfg.OutDir, state: state,
	}

	report := Report{SchemaVersion: reportSchemaVersion, Selected: make([]string, 0, len(pages))}
	for _, page := range pages {
		report.Selected = append(report.Selected, page.RelPath)
	}
	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	jobs := make(chan Page)
	outcomes := make(chan pageOutcome)
	workers := cfg.Workers
	if workers > len(pages) {
		workers = len(pages)
	}
	if workers < 1 {
		workers = 1
	}
	var workersDone sync.WaitGroup
	workersDone.Add(workers)
	for index := 0; index < workers; index++ {
		go func() {
			defer workersDone.Done()
			for page := range jobs {
				outcome := coordinator.processPage(workCtx, page)
				outcomes <- outcome
				if outcome.fatal != nil {
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, page := range pages {
			select {
			case <-workCtx.Done():
				return
			case jobs <- page:
			}
		}
	}()
	go func() {
		workersDone.Wait()
		close(outcomes)
	}()

	var fatalErr error
	completed := 0
	for outcome := range outcomes {
		report.CacheHits += outcome.cacheHits
		report.APIRequests += outcome.apiRequests
		stage := "cancelled"
		switch {
		case outcome.fatal != nil:
			if fatalErr == nil {
				fatalErr = outcome.fatal
				cancelWork()
			}
			stage = "fatal"
		case outcome.failed:
			report.Failed = append(report.Failed, outcome.relPath)
			if outcome.failure != nil {
				report.Failures = append(report.Failures, PageFailure{RelPath: outcome.relPath, Detail: *outcome.failure})
			}
			completed++
			stage = "failed"
		case outcome.succeeded:
			report.Succeeded = append(report.Succeeded, outcome.relPath)
			completed++
			if outcome.skipped {
				stage = "current"
			} else {
				stage = "written"
			}
		}
		emitOutcome(Event{
			Stage: stage, RelPath: outcome.relPath, Action: stage, Completed: completed, Total: len(pages),
			CacheHits: report.CacheHits, APIRequests: report.APIRequests, Failed: len(report.Failed),
			Failure: outcome.failure,
		})
	}
	if ctx.Err() != nil {
		report.Cancelled = true
	}
	report.Selected = sortedPaths(report.Selected)
	report.Succeeded = sortedPaths(report.Succeeded)
	report.Failed = sortedPaths(report.Failed)
	sort.Slice(report.Failures, func(i, j int) bool { return report.Failures[i].RelPath < report.Failures[j].RelPath })
	result.Report = report
	coordinator.stateMu.Lock()
	result.ScopeDecisions = append([]ScopeDecision(nil), coordinator.scopeDecisions...)
	coordinator.stateMu.Unlock()
	sort.Slice(result.ScopeDecisions, func(i, j int) bool { return result.ScopeDecisions[i].RelPath < result.ScopeDecisions[j].RelPath })
	if err := SaveReport(cfg.OutDir, report); err != nil && fatalErr == nil {
		fatalErr = err
	}
	if fatalErr != nil {
		return result, fatalErr
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, nil
}

func (runner *runCoordinator) processPage(ctx context.Context, page Page) pageOutcome {
	outcome := pageOutcome{relPath: page.RelPath}
	if err := ctx.Err(); err != nil {
		outcome.cancelled = true
		return outcome
	}
	status, current, err := runner.preparePage(page)
	if err != nil {
		outcome.fatal = err
		return outcome
	}
	if current {
		outcome.succeeded = true
		outcome.skipped = true
		return outcome
	}

	document, err := parsePageDocument(page.SourcePath)
	if err != nil {
		return runner.failPage(page, contentFailure(err), outcome)
	}
	roots, decision, err := FindContentRootsDetailed(document, runner.cfg)
	decision.RelPath = page.RelPath
	runner.recordScopeDecision(decision)
	if err != nil {
		return runner.failPage(page, contentFailure(err), outcome)
	}
	segmentDocument, segments, err := ExtractSegments(document, roots)
	if err != nil {
		return runner.failPage(page, contentFailure(err), outcome)
	}
	if status == StatusPending {
		if err := runner.advancePage(page, StatusExtracted, ""); err != nil {
			outcome.fatal = err
			return outcome
		}
		status = StatusExtracted
	}

	translations := make(map[string]string, len(segments))
	missing := make([]keyedSegment, 0, len(segments))
	for _, segment := range segments {
		key := CacheKey(CacheKeyInput{
			Source: segment.Text, TargetLanguage: runner.cfg.TargetLanguage, Provider: providerName,
			Model: runner.cfg.Model, PromptVersion: PromptVersion, GlossaryDigest: runner.glossary.Digest,
		})
		translated, hit, cacheErr := runner.cache.Get(key)
		if cacheErr != nil {
			outcome.fatal = cacheErr
			return outcome
		}
		if hit {
			translations[segment.ID] = translated
			outcome.cacheHits++
		} else {
			missing = append(missing, keyedSegment{segment: segment, key: key})
		}
	}
	for start := 0; start < len(missing); start += runner.cfg.BatchSize {
		if err := ctx.Err(); err != nil {
			outcome.cancelled = true
			return outcome
		}
		end := start + runner.cfg.BatchSize
		if end > len(missing) {
			end = len(missing)
		}
		batchTranslations, requests, failure, translateErr := runner.translateAdaptive(ctx, page.RelPath, segmentDocument, missing[start:end], &[]diagnostics.Attempt{})
		outcome.apiRequests += requests
		if translateErr != nil {
			if ctx.Err() != nil || errors.Is(translateErr, context.Canceled) || errors.Is(translateErr, context.DeadlineExceeded) {
				outcome.cancelled = true
				return outcome
			}
			outcome.fatal = translateErr
			return outcome
		}
		if failure != nil {
			return runner.failPage(page, *failure, outcome)
		}
		for id, translated := range batchTranslations {
			translations[id] = translated
		}
	}
	if err := segmentDocument.Apply(translations); err != nil {
		return runner.failPage(page, responseFailure(ResponseProtectedMarker, nil), outcome)
	}
	if status == StatusExtracted {
		if err := runner.advancePage(page, StatusTranslated, ""); err != nil {
			outcome.fatal = err
			return outcome
		}
	}
	rendered, err := segmentDocument.Render()
	if err != nil {
		return runner.failPage(page, writeFailure(err), outcome)
	}
	if err := writeTranslatedPage(page.DestPath, rendered); err != nil {
		return runner.failPage(page, writeFailure(err), outcome)
	}
	outputHash, err := hashRegularFile(page.DestPath)
	if err != nil {
		return runner.failPage(page, writeFailure(err), outcome)
	}
	if err := runner.advancePage(page, StatusWritten, outputHash); err != nil {
		outcome.fatal = err
		return outcome
	}
	outcome.succeeded = true
	return outcome
}

func (runner *runCoordinator) recordScopeDecision(decision ScopeDecision) {
	runner.stateMu.Lock()
	defer runner.stateMu.Unlock()
	runner.scopeDecisions = append(runner.scopeDecisions, decision)
}

func (runner *runCoordinator) preparePage(page Page) (PageStatus, bool, error) {
	runner.stateMu.Lock()
	defer runner.stateMu.Unlock()
	current, exists := runner.state.Pages[page.RelPath]
	if exists && pageStateCurrent(current, page, runner.fingerprint) {
		return StatusWritten, true, nil
	}
	pending := PageState{
		RelPath: page.RelPath, SourceHash: page.SourceHash,
		ConfigFingerprint: runner.fingerprint, Status: StatusPending,
	}
	changed := false
	if !exists {
		if err := runner.state.Transition(pending); err != nil {
			return "", false, err
		}
		changed = true
	} else if current.SourceHash != page.SourceHash || current.ConfigFingerprint != runner.fingerprint {
		if err := validatePageState(pending); err != nil {
			return "", false, err
		}
		runner.state.Pages[page.RelPath] = pending
		changed = true
	} else if current.Status == StatusWritten || current.Status == StatusFailed {
		if err := runner.state.Transition(pending); err != nil {
			return "", false, err
		}
		changed = true
	} else {
		pending = current
	}
	if changed {
		if err := SaveRunState(runner.stateRoot, runner.state); err != nil {
			return "", false, err
		}
	}
	return pending.Status, false, nil
}

func (runner *runCoordinator) advancePage(page Page, status PageStatus, outputHash string) error {
	runner.stateMu.Lock()
	defer runner.stateMu.Unlock()
	current, exists := runner.state.Pages[page.RelPath]
	if !exists {
		return fmt.Errorf("translation page state is unavailable")
	}
	if current.Status == status {
		return nil
	}
	next := PageState{
		RelPath: page.RelPath, SourceHash: page.SourceHash, ConfigFingerprint: runner.fingerprint,
		OutputHash: outputHash, Status: status,
	}
	if err := runner.state.Transition(next); err != nil {
		return err
	}
	return SaveRunState(runner.stateRoot, runner.state)
}

func (runner *runCoordinator) failPage(page Page, failure diagnostics.Failure, outcome pageOutcome) pageOutcome {
	failure = publicFailure(failure)
	failure.RunID = diagnostics.Redact(runner.cfg.RunID)
	failure.URL = page.RelPath
	failure.RelPath = page.RelPath
	if runner.cfg.FailureSink != nil {
		recorded, err := runner.cfg.FailureSink.Record(failure)
		if err != nil {
			if failure.Cause == "" {
				failure.Cause = "diagnostic_write_failed"
			} else {
				failure.Cause += "; diagnostic_write_failed"
			}
		} else {
			failure = publicFailure(recorded)
		}
	}
	failure.Internal = nil
	failure.DiagnosticPath = ""
	runner.stateMu.Lock()
	defer runner.stateMu.Unlock()
	next := PageState{
		RelPath: page.RelPath, SourceHash: page.SourceHash, ConfigFingerprint: runner.fingerprint,
		Failure: failureClass(failure), Status: StatusFailed,
	}
	if err := runner.state.Transition(next); err != nil {
		outcome.fatal = err
		return outcome
	}
	if err := SaveRunState(runner.stateRoot, runner.state); err != nil {
		outcome.fatal = err
		return outcome
	}
	outcome.failed = true
	outcome.failure = &failure
	return outcome
}

func failureClass(failure diagnostics.Failure) string {
	if failure.Stage == diagnostics.StageContent {
		return FailureContentScope
	}
	if failure.Stage == diagnostics.StageValidate {
		return FailureResponseValidation
	}
	if failure.Stage == diagnostics.StageWrite {
		return FailureWrite
	}
	return FailureProvider
}

func classifyProviderFailure(err error) diagnostics.Failure {
	var typed *ProviderError
	if errors.As(err, &typed) {
		failure := typed.Diagnostic()
		if failure.Stage == "" {
			failure.Stage = diagnostics.StageTranslate
		}
		if failure.Code == "" {
			failure.Code = "translation_provider_failed"
		}
		if failure.Message == "" {
			failure.Message = typed.Error()
		}
		return failure
	}
	return diagnostics.Failure{
		Stage: diagnostics.StageTranslate, Code: "translation_provider_failed",
		Message: "translation provider failed", Cause: diagnostics.Redact(err.Error()),
	}
}

func contentFailure(err error) diagnostics.Failure {
	return diagnostics.Failure{Stage: diagnostics.StageContent, Code: "content_scope_invalid", Message: "page content could not be selected", Cause: diagnostics.Redact(err.Error())}
}

func writeFailure(err error) diagnostics.Failure {
	return diagnostics.Failure{Stage: diagnostics.StageWrite, Code: "translation_write_failed", Message: "translated page could not be written", Cause: diagnostics.Redact(err.Error())}
}

func responseFailure(subcode string, attempts []diagnostics.Attempt) diagnostics.Failure {
	return diagnostics.Failure{
		Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: subcode,
		Message: "model response format invalid", Retryable: true, Attempts: append([]diagnostics.Attempt(nil), attempts...),
	}
}

func publicFailure(failure diagnostics.Failure) diagnostics.Failure {
	failure.RunID = diagnostics.Redact(failure.RunID)
	failure.URL = diagnostics.Redact(failure.URL)
	failure.RelPath = diagnostics.Redact(failure.RelPath)
	failure.Code = diagnostics.Redact(failure.Code)
	failure.Subcode = diagnostics.Redact(failure.Subcode)
	failure.Message = diagnostics.Redact(failure.Message)
	failure.Cause = diagnostics.Redact(failure.Cause)
	failure.ResponsePreview = diagnostics.Preview(failure.ResponsePreview, 1024)
	for index := range failure.Attempts {
		failure.Attempts[index].Action = diagnostics.Redact(failure.Attempts[index].Action)
		failure.Attempts[index].Outcome = diagnostics.Redact(failure.Attempts[index].Outcome)
	}
	for index := range failure.Advice {
		failure.Advice[index] = diagnostics.Redact(failure.Advice[index])
	}
	failure.PublicReportPath = publicReportPath(failure.PublicReportPath)
	failure.DiagnosticPath = ""
	failure.Internal = nil
	return failure
}

func publicReportPath(value string) string {
	value = filepath.ToSlash(strings.TrimSpace(value))
	if !strings.HasPrefix(value, "reports/errors/") || strings.Contains(value, "\\") || strings.Contains(value, "/../") || strings.Contains(value, ".kage") {
		return ""
	}
	parts := strings.Split(value, "/")
	if len(parts) < 3 || parts[len(parts)-1] == "" {
		return ""
	}
	return value
}

// translateAdaptive isolates malformed provider responses without discarding good work.
func (runner *runCoordinator) translateAdaptive(ctx context.Context, relPath string, document *SegmentDocument, items []keyedSegment, attempts *[]diagnostics.Attempt) (map[string]string, int, *diagnostics.Failure, error) {
	return runner.translateAdaptiveItems(ctx, relPath, document, items, attempts, false, 0)
}

func (runner *runCoordinator) translateAdaptiveItems(ctx context.Context, relPath string, document *SegmentDocument, items []keyedSegment, attempts *[]diagnostics.Attempt, singletonRetry bool, formatRetries int) (map[string]string, int, *diagnostics.Failure, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	batch := make([]Segment, len(items))
	for index := range items {
		batch[index] = items[index].segment
	}
	result, providerErr := runner.provider.Translate(ctx, batch, runner.cfg.TargetLanguage, runner.glossary)
	requests := result.APIRequests
	if providerErr != nil {
		*attempts = append(*attempts, diagnostics.Attempt{Action: "translate_batch", Outcome: "failed", Count: len(batch)})
		if ctx.Err() != nil || errors.Is(providerErr, context.Canceled) || errors.Is(providerErr, context.DeadlineExceeded) {
			return nil, requests, nil, providerErr
		}
		var typed *ProviderError
		if errors.As(providerErr, &typed) && (typed.Kind == ProviderErrorAuthentication || typed.Kind == ProviderErrorRequestValidation) {
			return nil, requests, nil, providerErr
		}
		if errors.As(providerErr, &typed) && typed.Kind == ProviderErrorResponseValidation && formatRetries+1 < maxFormatRecoverySameBatchTry {
			*attempts = append(*attempts, diagnostics.Attempt{Action: "retry_same_batch", Outcome: "response_validation", Count: len(batch)})
			retried, retryRequests, retryFailure, retryErr := runner.translateAdaptiveItems(ctx, relPath, document, items, attempts, singletonRetry, formatRetries+1)
			return retried, requests + retryRequests, retryFailure, retryErr
		}
		failure := classifyProviderFailure(providerErr)
		failure.Attempts = append(failure.Attempts, (*attempts)...)
		if errors.As(providerErr, &typed) && typed.Kind == ProviderErrorResponseValidation && len(items) == 1 && typed.Failure.Subcode == ResponseProtectedMarker {
			translated, fallbackRequests, fallbackErr := runner.translateTextNodes(ctx, items[0].segment)
			requests += fallbackRequests
			if fallbackErr != nil {
				return nil, requests, nil, fallbackErr
			}
			if !validDocumentSegment(document, items[0].segment.ID, translated) {
				fallbackFailure := responseFailure(ResponseProtectedMarker, *attempts)
				return nil, requests, &fallbackFailure, nil
			}
			stored, cacheErr := runner.cache.PutIfAbsent(items[0].key, translated)
			if cacheErr != nil {
				return nil, requests, nil, cacheErr
			}
			return map[string]string{items[0].segment.ID: stored}, requests, nil, nil
		}
		if errors.As(providerErr, &typed) && typed.Kind == ProviderErrorResponseValidation && len(items) > 1 {
			runner.emitProgress(Event{Stage: "batch_shrinking", Action: "batch_shrinking", RelPath: relPath})
			middle := len(items) / 2
			left, leftRequests, leftFailure, leftErr := runner.translateAdaptiveItems(ctx, relPath, document, items[:middle], attempts, false, 0)
			requests += leftRequests
			if leftErr != nil {
				return left, requests, leftFailure, leftErr
			}
			right, rightRequests, rightFailure, rightErr := runner.translateAdaptiveItems(ctx, relPath, document, items[middle:], attempts, false, 0)
			requests += rightRequests
			if rightErr != nil {
				return right, requests, rightFailure, rightErr
			}
			if left == nil {
				left = make(map[string]string)
			}
			for id, translated := range right {
				left[id] = translated
			}
			if leftFailure != nil {
				return left, requests, leftFailure, nil
			}
			if rightFailure != nil {
				return right, requests, rightFailure, nil
			}
			return left, requests, nil, nil
		}
		return nil, requests, &failure, nil
	}
	*attempts = append(*attempts, diagnostics.Attempt{Action: "translate_batch", Outcome: "succeeded", Count: len(batch)})
	if result.APIRequests < 0 || !validBatchTranslations(batch, result.Translations) {
		failure := responseFailure(ResponseItemCountMismatch, *attempts)
		return nil, requests, &failure, nil
	}
	translations := make(map[string]string, len(items))
	invalid := make([]keyedSegment, 0, len(items))
	for _, item := range items {
		translated := result.Translations[item.segment.ID]
		if !validDocumentSegment(document, item.segment.ID, translated) {
			invalid = append(invalid, item)
			continue
		}
		stored, err := runner.cache.PutIfAbsent(item.key, translated)
		if err != nil {
			return nil, requests, nil, err
		}
		translations[item.segment.ID] = stored
	}
	for _, item := range invalid {
		if len(items) == 1 && singletonRetry {
			translated, fallbackRequests, fallbackErr := runner.translateTextNodes(ctx, item.segment)
			requests += fallbackRequests
			if fallbackErr != nil {
				if ctx.Err() != nil || errors.Is(fallbackErr, context.Canceled) || errors.Is(fallbackErr, context.DeadlineExceeded) {
					return nil, requests, nil, fallbackErr
				}
				failure := classifyProviderFailure(fallbackErr)
				failure.Attempts = append(failure.Attempts, (*attempts)...)
				return nil, requests, &failure, nil
			}
			if !validDocumentSegment(document, item.segment.ID, translated) {
				failure := responseFailure(ResponseProtectedMarker, *attempts)
				return nil, requests, &failure, nil
			}
			stored, err := runner.cache.PutIfAbsent(item.key, translated)
			if err != nil {
				return nil, requests, nil, err
			}
			translations[item.segment.ID] = stored
			continue
		}
		single, singletonRequests, singletonFailure, singletonErr := runner.translateAdaptiveItems(ctx, relPath, document, []keyedSegment{item}, attempts, true, 0)
		requests += singletonRequests
		if singletonErr != nil || singletonFailure != nil {
			return nil, requests, singletonFailure, singletonErr
		}
		for id, translated := range single {
			translations[id] = translated
		}
	}
	return translations, requests, nil, nil
}

func (runner *runCoordinator) emitProgress(event Event) {
	runner.progressMu.Lock()
	defer runner.progressMu.Unlock()
	if runner.cfg.Progress != nil {
		runner.cfg.Progress(event)
	}
}

func validBatchTranslations(segments []Segment, translations map[string]string) bool {
	if len(segments) != len(translations) {
		return false
	}
	expected := make(map[string]bool, len(segments))
	for _, segment := range segments {
		expected[segment.ID] = true
	}
	for id, translation := range translations {
		if !expected[id] || strings.TrimSpace(translation) == "" {
			return false
		}
	}
	return true
}

func validDocumentSegment(document *SegmentDocument, id, translated string) bool {
	if document == nil {
		return false
	}
	for _, binding := range document.bindings {
		if binding.id == id {
			_, err := validateTranslatedSegment(binding, translated)
			return err == nil
		}
	}
	return false
}

func (runner *runCoordinator) translateTextNodes(ctx context.Context, segment Segment) (string, int, error) {
	parts := splitSegmentTextNodes(segment)
	if len(parts) == 0 {
		return "", 0, &ProviderError{Kind: ProviderErrorResponseValidation}
	}
	requests := 0
	var combined strings.Builder
	for _, part := range parts {
		request := []Segment{part.request}
		result, err := runner.provider.Translate(ctx, request, runner.cfg.TargetLanguage, runner.glossary)
		requests += result.APIRequests
		if err != nil {
			return "", requests, err
		}
		if result.APIRequests < 0 || !validBatchTranslations(request, result.Translations) {
			return "", requests, &ProviderError{Kind: ProviderErrorResponseValidation}
		}
		combined.WriteString(part.open)
		combined.WriteString(result.Translations[part.request.ID])
		combined.WriteString(part.close)
	}
	return combined.String(), requests, nil
}

func parsePageDocument(path string) (*html.Node, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("translation page is unsafe")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("translation page could not be read")
	}
	defer func() { _ = file.Close() }()
	document, err := html.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("translation page could not be parsed")
	}
	return document, nil
}

func writeTranslatedPage(path string, content []byte) error {
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("translation page destination is unsafe")
	}
	if targetInfo, statErr := os.Lstat(path); statErr == nil {
		if !targetInfo.Mode().IsRegular() || targetInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("translation page destination is unsafe")
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("translation page destination could not be inspected")
	}
	temporary, err := os.CreateTemp(directory, ".translate-*.tmp")
	if err != nil {
		return fmt.Errorf("translation page could not be staged")
	}
	tempPath := temporary.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if _, err := io.Copy(temporary, bytes.NewReader(content)); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation page could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation page could not be staged")
	}
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation page could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("translation page could not be staged")
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("translation page could not be committed")
	}
	return nil
}
