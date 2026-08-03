package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tamnd/kage/diagnostics"
)

const (
	stateSchemaVersion     = 1
	reportSchemaVersion    = 2
	maxConfigSnapshotBytes = int64(1 << 20)
	maxRunStateBytes       = int64(16 << 20)
	maxReportBytes         = int64(4 << 20)
)

// PageStatus is the durable stage reached by one selected page.
type PageStatus string

const (
	StatusPending    PageStatus = "pending"
	StatusExtracted  PageStatus = "extracted"
	StatusTranslated PageStatus = "translated"
	StatusWritten    PageStatus = "written"
	StatusFailed     PageStatus = "failed"
)

// Sanitized failure classes are safe to persist and display.
const (
	FailureContentScope       = "content_scope"
	FailureProvider           = "provider"
	FailureResponseValidation = "response_validation"
	FailureWrite              = "write"
)

// PageState records progress without retaining document or provider content.
type PageState struct {
	RelPath           string     `json:"rel_path"`
	SourceHash        string     `json:"source_hash"`
	ConfigFingerprint string     `json:"config_fingerprint"`
	OutputHash        string     `json:"output_hash,omitempty"`
	Failure           string     `json:"failure,omitempty"`
	Status            PageStatus `json:"status"`
}

// RunState is the resumable state of all pages in one destination mirror.
type RunState struct {
	SchemaVersion int                  `json:"schema_version"`
	Pages         map[string]PageState `json:"pages"`
}

// Report contains actual run outcomes and counters only.
type Report struct {
	SchemaVersion int           `json:"schema_version"`
	RunID         string        `json:"run_id,omitempty"`
	Selected      []string      `json:"selected"`
	Succeeded     []string      `json:"succeeded"`
	Failed        []string      `json:"failed"`
	Failures      []PageFailure `json:"failures,omitempty"`
	CacheHits     int           `json:"cache_hits"`
	APIRequests   int           `json:"api_requests"`
	Cancelled     bool          `json:"cancelled"`
}

// PageFailure is the public diagnostic attached to one failed page.
type PageFailure struct {
	RelPath string              `json:"rel_path"`
	Detail  diagnostics.Failure `json:"detail"`
}

// ConfigSnapshot identifies all non-secret translation semantics of a mirror.
type ConfigSnapshot struct {
	SchemaVersion  int    `json:"schema_version"`
	TargetLanguage string `json:"target_language"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	PromptVersion  string `json:"prompt_version"`
	Scope          Scope  `json:"scope"`
	Selector       string `json:"selector,omitempty"`
	GlossaryDigest string `json:"glossary_digest"`
	Fingerprint    string `json:"fingerprint"`
}

// ConfigFingerprint returns a stable digest of settings that affect translated text.
func ConfigFingerprint(cfg Config, glossary Glossary) string {
	if !ruleSupported(cfg.ProfileRule) {
		return legacyConfigFingerprint(cfg, glossary)
	}
	semantic := struct {
		TargetLanguage string      `json:"target_language"`
		Model          string      `json:"model"`
		Scope          Scope       `json:"scope"`
		Selector       string      `json:"selector"`
		ProfileRule    ContentRule `json:"profile_rule"`
		GlossaryDigest string      `json:"glossary_digest"`
	}{
		TargetLanguage: strings.TrimSpace(cfg.TargetLanguage),
		Model:          strings.TrimSpace(cfg.Model),
		Scope:          cfg.Scope,
		Selector:       strings.TrimSpace(cfg.Selector),
		ProfileRule:    cfg.ProfileRule,
		GlossaryDigest: glossary.Digest,
	}
	encoded, _ := json.Marshal(semantic)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func legacyConfigFingerprint(cfg Config, glossary Glossary) string {
	semantic := struct {
		TargetLanguage string `json:"target_language"`
		Model          string `json:"model"`
		Scope          Scope  `json:"scope"`
		Selector       string `json:"selector"`
		GlossaryDigest string `json:"glossary_digest"`
	}{
		TargetLanguage: strings.TrimSpace(cfg.TargetLanguage),
		Model:          strings.TrimSpace(cfg.Model),
		Scope:          cfg.Scope,
		Selector:       strings.TrimSpace(cfg.Selector),
		GlossaryDigest: glossary.Digest,
	}
	encoded, _ := json.Marshal(semantic)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

// CompatibleWith reports whether two snapshots can safely share output state.
func (snapshot ConfigSnapshot) CompatibleWith(other ConfigSnapshot) bool {
	return snapshot.SchemaVersion == stateSchemaVersion &&
		other.SchemaVersion == stateSchemaVersion &&
		snapshot.TargetLanguage == other.TargetLanguage &&
		snapshot.Provider == other.Provider &&
		snapshot.Model == other.Model &&
		snapshot.PromptVersion == other.PromptVersion &&
		snapshot.Scope == other.Scope &&
		snapshot.Selector == other.Selector &&
		snapshot.GlossaryDigest == other.GlossaryDigest &&
		snapshot.Fingerprint == other.Fingerprint
}

// LoadConfigSnapshot reads a strict bounded snapshot, or reports a clean miss.
func LoadConfigSnapshot(root string) (ConfigSnapshot, bool, error) {
	var snapshot ConfigSnapshot
	exists, err := readMetadataJSON(root, "config.json", maxConfigSnapshotBytes, &snapshot)
	if err != nil || !exists {
		return ConfigSnapshot{}, exists, err
	}
	if err := validateConfigSnapshot(snapshot); err != nil {
		return ConfigSnapshot{}, false, err
	}
	return snapshot, true, nil
}

// SaveConfigSnapshot atomically stores a validated non-secret snapshot.
func SaveConfigSnapshot(root string, snapshot ConfigSnapshot) error {
	if err := validateConfigSnapshot(snapshot); err != nil {
		return err
	}
	return writeMetadataJSON(root, "config.json", maxConfigSnapshotBytes, snapshot)
}

// LoadRunState reads strict bounded state, returning empty schema-v1 state if absent.
func LoadRunState(root string) (RunState, error) {
	state := newRunState()
	exists, err := readMetadataJSON(root, "state.json", maxRunStateBytes, &state)
	if err != nil {
		return RunState{}, err
	}
	if !exists {
		return state, nil
	}
	if err := validateRunState(state); err != nil {
		return RunState{}, err
	}
	return state, nil
}

// SaveRunState atomically stores validated resumable state.
func SaveRunState(root string, state RunState) error {
	if err := validateRunState(state); err != nil {
		return err
	}
	return writeMetadataJSON(root, "state.json", maxRunStateBytes, state)
}

// Transition applies one documented state change for a page.
func (state *RunState) Transition(next PageState) error {
	if state == nil {
		return fmt.Errorf("translation state is unavailable")
	}
	if state.SchemaVersion != stateSchemaVersion {
		return fmt.Errorf("translation state schema is incompatible")
	}
	if err := validatePageState(next); err != nil {
		return err
	}
	if state.Pages == nil {
		state.Pages = make(map[string]PageState)
	}
	current, exists := state.Pages[next.RelPath]
	if !exists {
		if next.Status != StatusPending {
			return fmt.Errorf("translation page state transition is invalid")
		}
	} else if !allowedTransition(current.Status, next.Status) {
		return fmt.Errorf("translation page state transition is invalid")
	}
	state.Pages[next.RelPath] = next
	return nil
}

// SaveReport sorts paths and atomically stores bounded, non-sensitive results.
func SaveReport(root string, report Report) error {
	if report.SchemaVersion != 0 && report.SchemaVersion != reportSchemaVersion {
		return fmt.Errorf("translation report schema is incompatible")
	}
	report.SchemaVersion = reportSchemaVersion
	if err := normalizeReport(&report); err != nil {
		return err
	}
	return writeMetadataJSON(root, "report.json", maxReportBytes, report)
}

// LoadReport reads a strict bounded report, or reports a clean miss.
func LoadReport(root string) (Report, bool, error) {
	var report Report
	exists, err := readMetadataJSON(root, "report.json", maxReportBytes, &report)
	if err != nil || !exists {
		return Report{}, exists, err
	}
	if err := normalizeReport(&report); err != nil {
		return Report{}, false, err
	}
	return report, true, nil
}

func normalizeReport(report *Report) error {
	if report == nil || report.SchemaVersion != reportSchemaVersion || report.CacheHits < 0 || report.APIRequests < 0 {
		return fmt.Errorf("translation report is invalid")
	}
	report.Selected = sortedPaths(report.Selected)
	report.RunID = diagnostics.Redact(report.RunID)
	report.Succeeded = sortedPaths(report.Succeeded)
	failedSet := make(map[string]struct{}, len(report.Failed))
	for _, rel := range report.Failed {
		if !safeRelativePath(rel) {
			return fmt.Errorf("translation report path is invalid")
		}
		if _, exists := failedSet[rel]; exists {
			return fmt.Errorf("translation report failures are invalid")
		}
		failedSet[rel] = struct{}{}
	}
	report.Failed = sortedPaths(report.Failed)
	for _, rel := range append(append(append([]string{}, report.Selected...), report.Succeeded...), report.Failed...) {
		if !safeRelativePath(rel) {
			return fmt.Errorf("translation report path is invalid")
		}
	}
	for index := range report.Failures {
		failure := &report.Failures[index]
		if !safeRelativePath(failure.RelPath) || failure.Detail.RelPath != failure.RelPath ||
			failure.Detail.Stage == "" || strings.TrimSpace(failure.Detail.Code) == "" {
			return fmt.Errorf("translation report failure is invalid")
		}
		if _, exists := failedSet[failure.RelPath]; !exists {
			return fmt.Errorf("translation report failures are invalid")
		}
		delete(failedSet, failure.RelPath)
		failure.Detail = redactReportFailure(failure.Detail)
	}
	if len(failedSet) != 0 {
		return fmt.Errorf("translation report failures are invalid")
	}
	sort.Slice(report.Failures, func(i, j int) bool { return report.Failures[i].RelPath < report.Failures[j].RelPath })
	return nil
}

func redactReportFailure(failure diagnostics.Failure) diagnostics.Failure {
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
	failure.Internal = nil
	failure.DiagnosticPath = ""
	failure.PublicReportPath = diagnostics.PublicReportReference(failure.PublicReportPath)
	return failure
}

func newRunState() RunState {
	return RunState{SchemaVersion: stateSchemaVersion, Pages: make(map[string]PageState)}
}

func allowedTransition(current, next PageStatus) bool {
	switch current {
	case StatusPending:
		return next == StatusExtracted || next == StatusFailed
	case StatusExtracted:
		return next == StatusTranslated || next == StatusFailed
	case StatusTranslated:
		return next == StatusWritten || next == StatusFailed
	case StatusWritten, StatusFailed:
		return next == StatusPending
	default:
		return false
	}
}

func validateConfigSnapshot(snapshot ConfigSnapshot) error {
	if snapshot.SchemaVersion != stateSchemaVersion ||
		strings.TrimSpace(snapshot.TargetLanguage) == "" ||
		strings.TrimSpace(snapshot.Provider) == "" ||
		strings.TrimSpace(snapshot.Model) == "" ||
		strings.TrimSpace(snapshot.PromptVersion) == "" ||
		(snapshot.Scope != ScopeMain && snapshot.Scope != ScopeAll) ||
		!cacheKeyPattern.MatchString(snapshot.GlossaryDigest) ||
		!cacheKeyPattern.MatchString(snapshot.Fingerprint) {
		return fmt.Errorf("translation configuration snapshot is incompatible")
	}
	return nil
}

func validateRunState(state RunState) error {
	if state.SchemaVersion != stateSchemaVersion || state.Pages == nil {
		return fmt.Errorf("translation state is incompatible")
	}
	for rel, page := range state.Pages {
		if rel != page.RelPath {
			return fmt.Errorf("translation state is corrupt")
		}
		if err := validatePageState(page); err != nil {
			return err
		}
	}
	return nil
}

func validatePageState(state PageState) error {
	if !safeRelativePath(state.RelPath) ||
		!cacheKeyPattern.MatchString(state.SourceHash) ||
		!cacheKeyPattern.MatchString(state.ConfigFingerprint) {
		return fmt.Errorf("translation page state is invalid")
	}
	switch state.Status {
	case StatusPending, StatusExtracted, StatusTranslated:
		if state.OutputHash != "" || state.Failure != "" {
			return fmt.Errorf("translation page state is invalid")
		}
	case StatusWritten:
		if !cacheKeyPattern.MatchString(state.OutputHash) || state.Failure != "" {
			return fmt.Errorf("translation page state is invalid")
		}
	case StatusFailed:
		if state.OutputHash != "" || !validFailureClass(state.Failure) {
			return fmt.Errorf("translation page state failure is invalid")
		}
	default:
		return fmt.Errorf("translation page status is invalid")
	}
	return nil
}

func validFailureClass(class string) bool {
	switch class {
	case FailureContentScope, FailureProvider, FailureResponseValidation, FailureWrite:
		return true
	default:
		return false
	}
}

func pageStateCurrent(state PageState, page Page, configFingerprint string) bool {
	if state.Status != StatusWritten || state.RelPath != page.RelPath ||
		state.SourceHash != page.SourceHash || state.ConfigFingerprint != configFingerprint ||
		!cacheKeyPattern.MatchString(state.OutputHash) {
		return false
	}
	hash, err := hashRegularFile(page.DestPath)
	return err == nil && hash == state.OutputHash
}

func safeRelativePath(rel string) bool {
	if rel == "" || strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) ||
		filepath.IsAbs(filepath.FromSlash(rel)) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	return clean == rel && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

func sortedPaths(paths []string) []string {
	result := append([]string(nil), paths...)
	sort.Strings(result)
	return result
}

func metadataPath(root, name string) string {
	return filepath.Join(root, "_kage", "translate", name)
}

func readMetadataJSON(root, name string, limit int64, destination any) (bool, error) {
	directory, exists, err := metadataDirectory(root, false)
	if err != nil || !exists {
		return false, err
	}
	path := filepath.Join(directory, name)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("translation metadata file is unsafe")
	}
	if info.Size() > limit {
		return false, fmt.Errorf("translation metadata file exceeds the size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("translation metadata file could not be read")
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(io.LimitReader(file, limit+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return false, fmt.Errorf("translation metadata file is corrupt")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return false, fmt.Errorf("translation metadata file is corrupt")
	}
	return true, nil
}

func writeMetadataJSON(root, name string, limit int64, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("translation metadata could not be encoded")
	}
	encoded = append(encoded, '\n')
	if int64(len(encoded)) > limit {
		return fmt.Errorf("translation metadata exceeds the size limit")
	}
	directory, _, err := metadataDirectory(root, true)
	if err != nil {
		return err
	}
	target := filepath.Join(directory, name)
	if info, statErr := os.Lstat(target); statErr == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("translation metadata file is unsafe")
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("translation metadata file is unsafe")
	}
	temporary, err := os.CreateTemp(directory, ".metadata-*.tmp")
	if err != nil {
		return fmt.Errorf("translation metadata could not be staged")
	}
	tempPath := temporary.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation metadata could not be staged")
	}
	if _, err := io.Copy(temporary, bytes.NewReader(encoded)); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation metadata could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation metadata could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("translation metadata could not be staged")
	}
	if err := os.Rename(tempPath, target); err != nil {
		return fmt.Errorf("translation metadata could not be committed")
	}
	return nil
}

func metadataDirectory(root string, create bool) (string, bool, error) {
	root = filepath.Clean(root)
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("translation output directory is unsafe")
	}
	directory := root
	for _, component := range []string{"_kage", "translate"} {
		directory = filepath.Join(directory, component)
		info, err = os.Lstat(directory)
		if os.IsNotExist(err) {
			if !create {
				return "", false, nil
			}
			if err := os.Mkdir(directory, 0o700); err != nil && !os.IsExist(err) {
				return "", false, fmt.Errorf("translation metadata directory could not be created")
			}
			info, err = os.Lstat(directory)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("translation metadata directory is unsafe")
		}
	}
	return directory, true, nil
}
