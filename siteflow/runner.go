package siteflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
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
	OutDir        string                `json:"out_dir"`
	Clone         clone.Result          `json:"clone"`
	Translation   translate.Report      `json:"translation"`
	Failures      []diagnostics.Failure `json:"failures,omitempty"`
	Cancelled     bool                  `json:"cancelled"`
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
	summary := Summary{SchemaVersion: 1, RunID: diagnostics.Redact(cfg.RunID), URL: diagnostics.Redact(cfg.URL), OutDir: layout.PublicRoot}
	if err := EnsureLayout(layout); err != nil {
		return summary, err
	}
	store := &diagnostics.Store{PublicRoot: layout.ReportErrorsRoot, InternalRoot: layout.DiagnosticsRoot}
	seed, err := urlx.ParseSeed(cfg.URL)
	if err != nil {
		return summary, err
	}
	profile, profileExists, err := LoadProfile(layout.ProfilePath)
	if err != nil {
		return summary, err
	}
	if profileExists && !strings.EqualFold(profile.Host, seed.Hostname()) {
		profileExists = false
	}

	cloneCfg := clone.DefaultConfig()
	cloneCfg.OutDir = layout.SourceRoot
	cloneCfg.PageMode = clone.PageModeAuto
	cloneCfg.ScopePrefix = inferScopePrefix(seed.Path)
	cloneCfg.Resume = true
	cloneCfg.Persist = true
	cloneCfg.HTTPClient = cfg.HTTPClient
	cloneCfg.Renderer = cfg.Renderer
	cloneCfg.FailureSink = store
	cloneCfg.RunID = cfg.RunID
	if profileExists {
		cloneCfg.PageMode = profile.PreferredPageMode
	}
	applyCloneOverrides(&cloneCfg, cfg.Overrides)
	cloneCfg.Emit = func(event clone.Event) { emitCloneEvent(emit, event) }

	cloneResult, cloneErr := clone.New(seed, cloneCfg, nil).Run(ctx)
	summary.Clone = cloneResult
	if cloneErr == nil && hasRetryableCloneFailure(cloneResult) {
		retryCfg := cloneCfg
		retryCfg.Workers = 1
		retryCfg.BrowserPages = 1
		cloneResult, cloneErr = clone.New(seed, retryCfg, nil).Run(ctx)
		summary.Clone = cloneResult
	}
	summary.Failures = summaryFailures(summary.Clone, translate.Report{})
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
	summary.Failures = summaryFailures(summary.Clone, summary.Translation)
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
	if err := publishMirror(layout.TranslatedRoot, layout.PublicRoot, failed); err != nil {
		return summary, err
	}
	return finishRun(layout, summary, emit)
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
	emit(Event{Phase: "capture", Status: event.Stage, Message: event.Message, URL: event.URL, Wait: event.Wait, Failure: event.Failure})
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
	document, err := parseSourceDocument(sourceEntry)
	if err != nil {
		return nil
	}
	return SaveProfile(path, BuildProfile(host, cloneCfg.ScopePrefix, cloneCfg.PageMode, document, decisions))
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

func summaryFailures(cloneResult clone.Result, report translate.Report) []diagnostics.Failure {
	failures := make([]diagnostics.Failure, 0, len(cloneResult.Failures)+len(report.Failures))
	for _, failure := range cloneResult.Failures {
		failures = append(failures, publicSummaryFailure(failure.Detail))
	}
	for _, failure := range report.Failures {
		failures = append(failures, publicSummaryFailure(failure.Detail))
	}
	return failures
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
	failure.PublicReportPath = ""
	failure.DiagnosticPath = ""
	return failure
}

func saveSummary(path string, summary Summary) error {
	summary.SchemaVersion = 1
	summary.Failures = append([]diagnostics.Failure(nil), summary.Failures...)
	encoded, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, append(encoded, '\n'))
}
