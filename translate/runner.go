package translate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/net/html"
)

const providerName = "deepseek"

// Event reports actual completed work without estimates.
type Event struct {
	Stage       string
	RelPath     string
	Completed   int
	Total       int
	CacheHits   int
	APIRequests int
	Failed      int
}

// Result identifies the translated mirror and its final run report.
type Result struct {
	OutDir string
	Report Report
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
}

type runCoordinator struct {
	cfg         Config
	provider    Provider
	glossary    Glossary
	fingerprint string
	cache       *Cache
	stateRoot   string
	state       RunState
	stateMu     sync.Mutex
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
	if _, statErr := os.Lstat(cfg.OutDir); statErr == nil {
		stored, exists, loadErr := LoadConfigSnapshot(cfg.OutDir)
		if loadErr != nil {
			return result, loadErr
		}
		if exists && !stored.CompatibleWith(snapshot) {
			return result, fmt.Errorf("translation output uses incompatible settings")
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
	if !snapshotExists {
		if err := SaveConfigSnapshot(cfg.OutDir, snapshot); err != nil {
			return result, err
		}
	}
	state, err := LoadRunState(cfg.OutDir)
	if err != nil {
		return result, err
	}
	coordinator := &runCoordinator{
		cfg: cfg, provider: provider, glossary: glossary, fingerprint: fingerprint,
		cache:     NewCache(filepath.Join(cfg.OutDir, cfg.Reserved, "translate", "cache")),
		stateRoot: cfg.OutDir, state: state,
	}

	report := Report{SchemaVersion: stateSchemaVersion, Selected: make([]string, 0, len(pages))}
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
		if emit != nil {
			emit(Event{
				Stage: stage, RelPath: outcome.relPath, Completed: completed, Total: len(pages),
				CacheHits: report.CacheHits, APIRequests: report.APIRequests, Failed: len(report.Failed),
			})
		}
	}
	if ctx.Err() != nil {
		report.Cancelled = true
	}
	report.Selected = sortedPaths(report.Selected)
	report.Succeeded = sortedPaths(report.Succeeded)
	report.Failed = sortedPaths(report.Failed)
	result.Report = report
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
		return runner.failPage(page, FailureContentScope, outcome)
	}
	roots, err := FindContentRoots(document, runner.cfg)
	if err != nil {
		return runner.failPage(page, FailureContentScope, outcome)
	}
	segmentDocument, segments, err := ExtractSegments(document, roots)
	if err != nil {
		return runner.failPage(page, FailureContentScope, outcome)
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
		batchItems := missing[start:end]
		batch := make([]Segment, len(batchItems))
		for index := range batchItems {
			batch[index] = batchItems[index].segment
		}
		batchResult, providerErr := runner.provider.Translate(ctx, batch, runner.cfg.TargetLanguage, runner.glossary)
		outcome.apiRequests += batchResult.APIRequests
		if providerErr != nil {
			if ctx.Err() != nil || errors.Is(providerErr, context.Canceled) || errors.Is(providerErr, context.DeadlineExceeded) {
				outcome.cancelled = true
				return outcome
			}
			failed := runner.failPage(page, classifyProviderFailure(providerErr), outcome)
			var typed *ProviderError
			if errors.As(providerErr, &typed) &&
				(typed.Kind == ProviderErrorAuthentication || typed.Kind == ProviderErrorRequestValidation) {
				failed.fatal = providerErr
			}
			return failed
		}
		if batchResult.APIRequests < 0 || !validBatchTranslations(batch, batchResult.Translations) {
			return runner.failPage(page, FailureResponseValidation, outcome)
		}
		invalidItems := make([]keyedSegment, 0)
		for _, item := range batchItems {
			translated := batchResult.Translations[item.segment.ID]
			if !validDocumentSegment(segmentDocument, item.segment.ID, translated) {
				invalidItems = append(invalidItems, item)
				continue
			}
			stored, err := runner.cache.PutIfAbsent(item.key, translated)
			if err != nil {
				outcome.fatal = err
				return outcome
			}
			translations[item.segment.ID] = stored
		}
		for _, item := range invalidItems {
			if err := ctx.Err(); err != nil {
				outcome.cancelled = true
				return outcome
			}
			singleton := []Segment{item.segment}
			retryResult, retryErr := runner.provider.Translate(ctx, singleton, runner.cfg.TargetLanguage, runner.glossary)
			outcome.apiRequests += retryResult.APIRequests
			if retryErr != nil {
				if ctx.Err() != nil || errors.Is(retryErr, context.Canceled) || errors.Is(retryErr, context.DeadlineExceeded) {
					outcome.cancelled = true
					return outcome
				}
				failed := runner.failPage(page, classifyProviderFailure(retryErr), outcome)
				var typed *ProviderError
				if errors.As(retryErr, &typed) &&
					(typed.Kind == ProviderErrorAuthentication || typed.Kind == ProviderErrorRequestValidation) {
					failed.fatal = retryErr
				}
				return failed
			}
			translated := retryResult.Translations[item.segment.ID]
			if retryResult.APIRequests < 0 || !validBatchTranslations(singleton, retryResult.Translations) {
				return runner.failPage(page, FailureResponseValidation, outcome)
			}
			if !validDocumentSegment(segmentDocument, item.segment.ID, translated) {
				var fallbackErr error
				var fallbackRequests int
				translated, fallbackRequests, fallbackErr = runner.translateTextNodes(ctx, item.segment)
				outcome.apiRequests += fallbackRequests
				if fallbackErr != nil {
					if ctx.Err() != nil || errors.Is(fallbackErr, context.Canceled) || errors.Is(fallbackErr, context.DeadlineExceeded) {
						outcome.cancelled = true
						return outcome
					}
					failed := runner.failPage(page, classifyProviderFailure(fallbackErr), outcome)
					var typed *ProviderError
					if errors.As(fallbackErr, &typed) &&
						(typed.Kind == ProviderErrorAuthentication || typed.Kind == ProviderErrorRequestValidation) {
						failed.fatal = fallbackErr
					}
					return failed
				}
				if !validDocumentSegment(segmentDocument, item.segment.ID, translated) {
					return runner.failPage(page, FailureResponseValidation, outcome)
				}
			}
			stored, err := runner.cache.PutIfAbsent(item.key, translated)
			if err != nil {
				outcome.fatal = err
				return outcome
			}
			translations[item.segment.ID] = stored
		}
	}
	if err := segmentDocument.Apply(translations); err != nil {
		return runner.failPage(page, FailureResponseValidation, outcome)
	}
	if status == StatusExtracted {
		if err := runner.advancePage(page, StatusTranslated, ""); err != nil {
			outcome.fatal = err
			return outcome
		}
	}
	rendered, err := segmentDocument.Render()
	if err != nil {
		return runner.failPage(page, FailureWrite, outcome)
	}
	if err := writeTranslatedPage(page.DestPath, rendered); err != nil {
		return runner.failPage(page, FailureWrite, outcome)
	}
	outputHash, err := hashRegularFile(page.DestPath)
	if err != nil {
		return runner.failPage(page, FailureWrite, outcome)
	}
	if err := runner.advancePage(page, StatusWritten, outputHash); err != nil {
		outcome.fatal = err
		return outcome
	}
	outcome.succeeded = true
	return outcome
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

func (runner *runCoordinator) failPage(page Page, failure string, outcome pageOutcome) pageOutcome {
	runner.stateMu.Lock()
	defer runner.stateMu.Unlock()
	next := PageState{
		RelPath: page.RelPath, SourceHash: page.SourceHash, ConfigFingerprint: runner.fingerprint,
		Failure: failure, Status: StatusFailed,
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
	return outcome
}

func classifyProviderFailure(err error) string {
	var typed *ProviderError
	if errors.As(err, &typed) && typed.Kind == ProviderErrorResponseValidation {
		return FailureResponseValidation
	}
	return FailureProvider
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
