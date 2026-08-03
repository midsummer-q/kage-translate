package siteflow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tamnd/kage/clone"
	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/translate"
	"github.com/tamnd/kage/urlx"
	"golang.org/x/net/html"
)

// Event is a sanitized progress item for a complete site workflow.
type Event struct {
	Phase, Status, Message, URL, RelPath string
	Completed, Total                     int
	Wait                                 time.Duration
	Failure                              *diagnostics.Failure
}

// Summary records actual public workflow outcomes, never private state paths.
type Summary struct {
	SchemaVersion int                   `json:"schema_version"`
	RunID         string                `json:"run_id"`
	URL           string                `json:"url"`
	Overrides     []string              `json:"overrides,omitempty"`
	Clone         CloneSummary          `json:"clone"`
	Translation   translate.Report      `json:"translation"`
	Failures      []diagnostics.Failure `json:"failures,omitempty"`
	Cancelled     bool                  `json:"cancelled"`
}

// CloneSummary is the public, path-free accounting projection of clone.Result.
type CloneSummary struct {
	Pages   int `json:"pages"`
	Assets  int `json:"assets"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

type workflowMarker struct {
	SchemaVersion      int          `json:"schema_version"`
	Seed               string       `json:"seed"`
	CaptureFingerprint string       `json:"capture_fingerprint"`
	Clone              CloneSummary `json:"clone"`
	Complete           bool         `json:"complete"`
}

// Run captures a site in .kage, translates the private mirror, and publishes
// only current successful files to cfg.OutDir.
func Run(ctx context.Context, cfg Config, provider translate.Provider, emit func(Event)) (Summary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	layout, err := ResolveLayout(cfg)
	if err != nil {
		return Summary{}, err
	}
	if requested := strings.TrimSpace(cfg.RunID); requested != "" && (!validRunID(requested) || diagnostics.Redact(requested) != requested) {
		return Summary{}, errors.New("workflow run ID is invalid")
	}
	cfg.RunID = workflowRunID(cfg.RunID)
	summary := Summary{SchemaVersion: 2, RunID: cfg.RunID, URL: diagnostics.Redact(cfg.URL), Overrides: overrideNames(cfg.Overrides)}
	if err := EnsureLayout(layout); err != nil {
		return summary, err
	}
	seed, err := urlx.ParseSeed(cfg.URL)
	if err != nil {
		return summary, err
	}
	profile, profileExists, err := LoadProfile(layout.ProfilePath)
	if err != nil {
		return summary, err
	}
	if profileExists && !strings.EqualFold(profile.Host, seed.Hostname()) {
		return summary, errors.New("workflow output belongs to a different site")
	}

	cloneCfg := clone.DefaultConfig()
	cloneCfg.OutDir = layout.SourceRoot
	cloneCfg.PageMode = clone.PageModeAuto
	cloneCfg.ScopePrefix = inferScopePrefix(seed.Path)
	cloneCfg.Resume = true
	cloneCfg.Persist = true
	cloneCfg.HTTPClient = cfg.HTTPClient
	cloneCfg.Renderer = cfg.Renderer
	cloneCfg.RunID = cfg.RunID
	if profileExists {
		cloneCfg.PageMode = profile.PreferredPageMode
	}
	applyCloneOverrides(&cloneCfg, cfg.Overrides)
	cloneCfg.Emit = func(event clone.Event) { emitCloneEvent(emit, event) }
	fingerprint := captureFingerprint(cloneCfg)
	if err := ensureWorkspaceIdentity(layout.MarkerPath, seed.String(), fingerprint); err != nil {
		return summary, err
	}
	store := &diagnostics.Store{PublicRoot: layout.ReportErrorsRoot, InternalRoot: layout.DiagnosticsRoot}
	cloneCfg.FailureSink = store
	if cfg.RetryFailed {
		previous, exists, loadErr := translate.LoadReport(layout.TranslatedRoot)
		if loadErr != nil {
			return summary, fmt.Errorf("retry-failed requires a valid prior translation report: %w", loadErr)
		}
		if !exists {
			return summary, errors.New("retry-failed requires a prior translation report")
		}
		if len(previous.Failed) == 0 {
			previous.RunID = cfg.RunID
			if saveErr := translate.SaveReport(layout.TranslatedRoot, previous); saveErr != nil {
				return summary, saveErr
			}
			summary.Translation = previous
			return finishRun(layout, summary, emit)
		}
	}

	cloneResult := clone.Result{}
	cloneErr := error(nil)
	if marker, complete := loadWorkflowMarker(layout.MarkerPath, seed.String(), fingerprint); complete {
		summary.Clone = marker.Clone
	} else {
		cloneResult, cloneErr = clone.New(seed, cloneCfg, nil).Run(ctx)
		summary.Clone = publicCloneSummary(seed, cloneCfg, cloneResult)
	}
	if cloneErr == nil && hasRetryableCloneFailure(cloneResult) {
		retryCfg := cloneCfg
		retryCfg.Workers = 1
		retryCfg.BrowserPages = 1
		cloneResult, cloneErr = clone.New(seed, retryCfg, nil).Run(ctx)
		summary.Clone = publicCloneSummary(seed, cloneCfg, cloneResult)
	}
	summary.Failures = summaryFailures(seed, cloneCfg, cloneResult, translate.Report{})
	if cloneErr != nil {
		summary.Cancelled = errors.Is(cloneErr, context.Canceled) || ctx.Err() != nil
		if saveErr := saveSummary(layout.SummaryPath, summary); saveErr != nil {
			return summary, saveErr
		}
		return summary, cloneErr
	}

	sourceRoot := cloneCfg.HostDir(seed.Hostname())
	sourceEntry := filepath.Join(sourceRoot, filepath.FromSlash(urlx.LocalPath(seed.Hostname(), seed, urlx.Page, cloneCfg.Reserved)))
	translateCfg := translate.DefaultConfig(sourceRoot)
	translateCfg.OutDir = layout.TranslatedRoot
	translateCfg.TargetLanguage = cfg.TargetLanguage
	translateCfg.Model = cfg.Model
	translateCfg.GlossaryPath = cfg.GlossaryPath
	translateCfg.FailureSink = store
	translateCfg.Progress = func(event translate.Event) { emitTranslateEvent(emit, event) }
	translateCfg.RunID = cfg.RunID
	applyTranslateOverrides(&translateCfg, cfg.Overrides)
	_, snapshotExists, snapshotErr := translate.LoadConfigSnapshot(layout.TranslatedRoot)
	if snapshotErr != nil {
		return summary, snapshotErr
	}
	if !snapshotExists {
		if current, ok := currentProfile(profile, profileExists, seed.Hostname(), sourceEntry); ok {
			translateCfg.ProfileRule = current.ContentRule
		}
	}
	if cfg.RetryFailed {
		if previous, exists, loadErr := translate.LoadReport(layout.TranslatedRoot); loadErr != nil {
			return summary, loadErr
		} else if exists && len(previous.Failed) == 0 {
			summary.Translation = previous
			return finishRun(layout, summary, emit)
		} else if exists {
			translateCfg.ExactPaths = append([]string(nil), previous.Failed...)
		}
	}
	translationResult, translateErr := translate.Run(ctx, translateCfg, provider, func(event translate.Event) { emitTranslateEvent(emit, event) })
	summary.Translation = translationResult.Report
	summary.Failures = summaryFailures(seed, cloneCfg, cloneResult, summary.Translation)
	if translateErr != nil {
		summary.Cancelled = errors.Is(translateErr, context.Canceled) || ctx.Err() != nil || translationResult.Report.Cancelled
		if saveErr := saveSummary(layout.SummaryPath, summary); saveErr != nil {
			return summary, saveErr
		}
		return summary, translateErr
	}
	if err := refreshProfile(layout.ProfilePath, seed.Hostname(), cloneCfg, sourceEntry, translationResult.ScopeDecisions); err != nil {
		return summary, err
	}
	failed := make(map[string]bool, len(summary.Translation.Failed))
	for _, rel := range summary.Translation.Failed {
		failed[rel] = true
	}
	for _, rel := range cloneFailurePaths(seed, cloneCfg, cloneResult) {
		failed[rel] = true
	}
	if err := publishMirror(layout.TranslatedRoot, layout.PublicRoot, failed); err != nil {
		return summary, err
	}
	result, err := finishRun(layout, summary, emit)
	if err == nil && len(cloneResult.Failures) == 0 {
		if markerErr := saveWorkflowMarker(layout.MarkerPath, workflowMarker{SchemaVersion: 2, Seed: seed.String(), CaptureFingerprint: fingerprint, Clone: summary.Clone, Complete: true}); markerErr != nil {
			return result, markerErr
		}
	}
	return result, err
}

func finishRun(layout Layout, summary Summary, emit func(Event)) (Summary, error) {
	summary.Cancelled = summary.Cancelled || summary.Translation.Cancelled
	if err := saveSummary(layout.SummaryPath, summary); err != nil {
		return summary, err
	}
	if emit != nil {
		emit(Event{Phase: "complete", Status: "completed", Completed: len(summary.Translation.Succeeded), Total: len(summary.Translation.Selected)})
	}
	if summary.Cancelled {
		return summary, context.Canceled
	}
	return summary, nil
}

func applyCloneOverrides(cfg *clone.Config, overrides Overrides) {
	if overrides.ScopePrefixSet {
		cfg.ScopePrefix = overrides.ScopePrefix
	}
	if overrides.MaxPagesSet {
		cfg.MaxPages = overrides.MaxPages
	}
	if overrides.WorkersSet {
		cfg.Workers = overrides.Workers
	}
	if overrides.BrowserPagesSet {
		cfg.BrowserPages = overrides.BrowserPages
	}
	if overrides.CrawlDelaySet {
		cfg.CrawlDelay = overrides.CrawlDelay
	}
}

func applyTranslateOverrides(cfg *translate.Config, overrides Overrides) {
	if overrides.MaxPagesSet {
		cfg.MaxPages = overrides.MaxPages
	}
	if overrides.SelectorSet {
		cfg.Selector = overrides.Selector
	}
	if overrides.WorkersSet {
		cfg.Workers = overrides.Workers
	}
	if overrides.BatchSizeSet {
		cfg.BatchSize = overrides.BatchSize
	}
}

func inferScopePrefix(rawPath string) string {
	clean := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	if clean == "/" {
		return "/"
	}
	if strings.HasSuffix(rawPath, "/") {
		return clean + "/"
	}
	if path.Ext(path.Base(clean)) != "" {
		clean = path.Dir(clean)
	}
	if clean == "/" {
		return "/"
	}
	return strings.TrimSuffix(clean, "/") + "/"
}

func hasRetryableCloneFailure(result clone.Result) bool {
	for _, failure := range result.Failures {
		if failure.Kind == "page" && failure.Detail.Retryable {
			return true
		}
	}
	return false
}

func emitCloneEvent(emit func(Event), event clone.Event) {
	if emit == nil {
		return
	}
	status := event.Stage
	if event.Stage == "decision" && strings.Contains(strings.ToLower(event.Message), "browser fallback") {
		status = "browser_fallback"
	}
	emit(Event{Phase: "capture", Status: status, Message: event.Message, URL: event.URL, Wait: event.Wait, Failure: event.Failure})
}

func emitTranslateEvent(emit func(Event), event translate.Event) {
	if emit == nil {
		return
	}
	emit(Event{Phase: "translate", Status: event.Stage, RelPath: event.RelPath, Completed: event.Completed, Total: event.Total, Failure: event.Failure})
}

func currentProfile(profile Profile, exists bool, host, sourceEntry string) (Profile, bool) {
	if !exists {
		return Profile{}, false
	}
	document, err := parseSourceDocument(sourceEntry)
	if err != nil || !ProfileCurrent(profile, host, document) {
		return Profile{}, false
	}
	return profile, true
}

func refreshProfile(path, host string, cloneCfg clone.Config, sourceEntry string, decisions []translate.ScopeDecision) error {
	if len(decisions) == 0 {
		return nil
	}
	document, err := parseSourceDocument(sourceEntry)
	if err != nil {
		return nil
	}
	profile := BuildProfile(host, cloneCfg.ScopePrefix, cloneCfg.PageMode, document, decisions)
	if profile.ContentRule.Kind == "" {
		if _, exists, loadErr := LoadProfile(path); loadErr == nil && exists {
			return nil
		}
	}
	return SaveProfile(path, profile)
}

func parseSourceDocument(path string) (*html.Node, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("workflow profile source is unavailable")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return html.Parse(file)
}

func summaryFailures(seed *url.URL, cfg clone.Config, cloneResult clone.Result, report translate.Report) []diagnostics.Failure {
	failures := make([]diagnostics.Failure, 0, len(cloneResult.Failures)+len(report.Failures))
	for _, failure := range cloneResult.Failures {
		if rel, ok := cloneFailurePath(seed, cfg, failure); ok {
			detail := failure.Detail
			detail.RelPath = rel
			failures = append(failures, publicSummaryFailure(detail))
		}
	}
	for _, failure := range report.Failures {
		failures = append(failures, publicSummaryFailure(failure.Detail))
	}
	sort.Slice(failures, func(i, j int) bool { return failureKey(failures[i]) < failureKey(failures[j]) })
	return uniqueFailures(failures)
}

func publicCloneSummary(seed *url.URL, cfg clone.Config, result clone.Result) CloneSummary {
	failed := result.FailuresTotal
	if failed == 0 && len(result.Failures) > 0 {
		failed = int64(len(cloneFailurePaths(seed, cfg, result)))
	}
	return CloneSummary{Pages: counterInt(result.Pages), Assets: counterInt(result.Assets), Skipped: counterInt(result.Skipped), Failed: counterInt(failed)}
}

func counterInt(value int64) int {
	max := int64(^uint(0) >> 1)
	if value > max {
		return int(max)
	}
	if value < 0 {
		return 0
	}
	return int(value)
}
func failureKey(f diagnostics.Failure) string {
	// JSON is the public failure representation. It therefore provides one
	// deterministic total ordering and equality key for every emitted public
	// field, while diagnostics.Failure.Internal remains excluded by json:"-".
	encoded, err := json.Marshal(f)
	if err != nil {
		return ""
	}
	return string(encoded)
}
func uniqueFailures(in []diagnostics.Failure) []diagnostics.Failure {
	out := in[:0]
	last := ""
	for _, f := range in {
		key := failureKey(f)
		if key != last {
			out = append(out, f)
			last = key
		}
	}
	return out
}

func cloneFailurePaths(seed *url.URL, cfg clone.Config, result clone.Result) []string {
	paths := make([]string, 0, len(result.Failures))
	for _, failure := range result.Failures {
		if rel, ok := cloneFailurePath(seed, cfg, failure); ok {
			paths = append(paths, rel)
		}
	}
	sort.Strings(paths)
	return uniquePaths(paths)
}
func cloneFailurePath(seed *url.URL, cfg clone.Config, failure clone.Failure) (string, bool) {
	if failure.Kind != "page" {
		return "", false
	}
	value, err := urlx.Normalize(nil, failure.URL)
	if err != nil || !urlx.InScope(seed, value, urlx.ScopeConfig{IncludeSubdomains: cfg.IncludeSubdomains, ScopePrefix: cfg.ScopePrefix, ExcludePaths: cfg.ExcludePaths}) || !urlx.LikelyPage(value) {
		return "", false
	}
	rel := urlx.LocalPath(seed.Hostname(), value, urlx.Page, cfg.Reserved)
	return rel, safePublishPath(filepath.FromSlash(rel))
}
func uniquePaths(in []string) []string {
	out := in[:0]
	last := ""
	for _, item := range in {
		if item != last {
			out = append(out, item)
			last = item
		}
	}
	return out
}

func publicSummaryFailure(failure diagnostics.Failure) diagnostics.Failure {
	failure.RunID = diagnostics.Redact(failure.RunID)
	failure.URL = diagnostics.Redact(failure.URL)
	failure.RelPath = diagnostics.Redact(failure.RelPath)
	failure.Code = diagnostics.Redact(failure.Code)
	failure.Subcode = diagnostics.Redact(failure.Subcode)
	failure.Message = diagnostics.Redact(failure.Message)
	failure.Cause = diagnostics.Redact(failure.Cause)
	failure.ResponsePreview = diagnostics.Preview(failure.ResponsePreview, 1024)
	failure.Internal = nil
	failure.PublicReportPath = diagnostics.PublicReportReference(failure.PublicReportPath)
	failure.DiagnosticPath = ""
	return failure
}

func saveSummary(path string, summary Summary) error {
	summary.SchemaVersion = 2
	summary.Failures = append([]diagnostics.Failure(nil), summary.Failures...)
	encoded, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, append(encoded, '\n'))
}

func workflowRunID(value string) string {
	value = strings.TrimSpace(value)
	if validRunID(value) {
		return value
	}
	var bytes [12]byte
	if _, err := rand.Read(bytes[:]); err == nil {
		return fmt.Sprintf("run-%x", bytes)
	}
	return fmt.Sprintf("run-%x", time.Now().UnixNano())
}

func validRunID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_') {
			return false
		}
	}
	return true
}

func overrideNames(overrides Overrides) []string {
	names := make([]string, 0, 7)
	for _, item := range []struct {
		name string
		set  bool
	}{
		{"batch-size", overrides.BatchSizeSet}, {"browser-pages", overrides.BrowserPagesSet}, {"crawl-delay", overrides.CrawlDelaySet},
		{"max-pages", overrides.MaxPagesSet}, {"scope-prefix", overrides.ScopePrefixSet}, {"selector", overrides.SelectorSet}, {"workers", overrides.WorkersSet},
	} {
		if item.set {
			names = append(names, item.name)
		}
	}
	sort.Strings(names)
	return names
}

func ensureWorkspaceIdentity(path, seed, fingerprint string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return saveWorkflowMarker(path, workflowMarker{SchemaVersion: 2, Seed: seed, CaptureFingerprint: fingerprint})
	}
	if err != nil {
		return errors.New("workflow identity could not be read")
	}
	var marker workflowMarker
	if json.Unmarshal(data, &marker) != nil {
		return errors.New("workflow identity is invalid")
	}
	if marker.SchemaVersion == 1 {
		var legacy struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(data, &legacy) != nil || legacy.URL != seed {
			return errors.New("workflow output belongs to a different site")
		}
		return saveWorkflowMarker(path, workflowMarker{SchemaVersion: 2, Seed: seed, CaptureFingerprint: fingerprint})
	}
	if marker.SchemaVersion != 2 || marker.Seed != seed {
		return errors.New("workflow output belongs to a different site")
	}
	if marker.CaptureFingerprint != fingerprint {
		return errors.New("workflow capture settings differ from the existing output")
	}
	return nil
}

func loadWorkflowMarker(path, wantSeed, wantFingerprint string) (workflowMarker, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return workflowMarker{}, false
	}
	var marker workflowMarker
	if json.Unmarshal(data, &marker) != nil || marker.SchemaVersion != 2 || !marker.Complete || marker.Seed != wantSeed || marker.CaptureFingerprint != wantFingerprint {
		return workflowMarker{}, false
	}
	return marker, true
}
func saveWorkflowMarker(path string, marker workflowMarker) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return atomicWrite(path, append(data, '\n'))
}
