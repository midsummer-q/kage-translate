package translate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tamnd/kage/diagnostics"
)

func TestConfigFingerprintIsDeterministicAndSemantic(t *testing.T) {
	glossary := Glossary{Digest: strings.Repeat("a", 64)}
	cfg := DefaultConfig("mirror")
	cfg.Selector = "main .content"
	cfg.Include = []string{"guide/**"}
	cfg.Exclude = []string{"guide/drafts/**"}

	want := ConfigFingerprint(cfg, glossary)
	if len(want) != 64 || want != ConfigFingerprint(cfg, glossary) {
		t.Fatalf("fingerprint must be a deterministic SHA-256, got %q", want)
	}

	nonSemantic := cfg
	nonSemantic.SourceDir = "another-mirror"
	nonSemantic.OutDir = "another-output"
	nonSemantic.MaxPages = 1
	nonSemantic.BatchSize = 1
	nonSemantic.Workers = 1
	if got := ConfigFingerprint(nonSemantic, glossary); got != want {
		t.Fatalf("operational settings changed semantic fingerprint: %q != %q", got, want)
	}

	changes := []Config{cfg, cfg, cfg, cfg}
	changes[0].TargetLanguage = "ja-JP"
	changes[1].Model = "another-model"
	changes[2].Scope = ScopeAll
	changes[3].Selector = "article"
	for _, changed := range changes {
		if got := ConfigFingerprint(changed, glossary); got == want {
			t.Fatalf("semantic config change did not change fingerprint: %+v", changed)
		}
	}
	if got := ConfigFingerprint(cfg, Glossary{Digest: strings.Repeat("b", 64)}); got == want {
		t.Fatal("glossary change did not change fingerprint")
	}
}

func TestConfigSnapshotMissingRoundTripAndCompatibility(t *testing.T) {
	root := t.TempDir()
	if _, exists, err := LoadConfigSnapshot(root); err != nil || exists {
		t.Fatalf("missing snapshot = exists %v, err %v", exists, err)
	}

	snapshot := testConfigSnapshot()
	if err := SaveConfigSnapshot(root, snapshot); err != nil {
		t.Fatal(err)
	}
	got, exists, err := LoadConfigSnapshot(root)
	if err != nil || !exists {
		t.Fatalf("load snapshot = exists %v, err %v", exists, err)
	}
	if !reflect.DeepEqual(got, snapshot) {
		t.Fatalf("snapshot round trip mismatch:\n got %#v\nwant %#v", got, snapshot)
	}
	if !got.CompatibleWith(snapshot) {
		t.Fatal("identical snapshots must be compatible")
	}
	changed := snapshot
	changed.Selector = "article"
	if got.CompatibleWith(changed) {
		t.Fatal("changed semantic snapshot must be incompatible")
	}

	updated := snapshot
	updated.Fingerprint = strings.Repeat("f", 64)
	if err := SaveConfigSnapshot(root, updated); err != nil {
		t.Fatalf("atomic replacement failed: %v", err)
	}
	got, exists, err = LoadConfigSnapshot(root)
	if err != nil || !exists || got.Fingerprint != updated.Fingerprint {
		t.Fatalf("updated snapshot = %#v, exists %v, err %v", got, exists, err)
	}
}

func TestConfigFingerprintChangesForProfileRule(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	withoutProfile := ConfigFingerprint(cfg, Glossary{})
	cfg.ProfileRule = ContentRule{Kind: "main"}
	if got := ConfigFingerprint(cfg, Glossary{}); got == withoutProfile {
		t.Fatal("profile rule did not change fingerprint")
	}
}

func TestConfigFingerprintWithoutProfilePreservesLegacySchemaOneDigest(t *testing.T) {
	cfg := DefaultConfig("mirror")
	cfg.Selector = "main .content"
	glossary := Glossary{Digest: strings.Repeat("a", 64)}
	if got, want := ConfigFingerprint(cfg, glossary), expectedLegacyConfigFingerprint(cfg, glossary); got != want {
		t.Fatalf("zero-profile fingerprint=%q, want legacy digest %q", got, want)
	}
}

func expectedLegacyConfigFingerprint(cfg Config, glossary Glossary) string {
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

func TestConfigSnapshotRejectsUnknownAndOversizedJSON(t *testing.T) {
	root := t.TempDir()
	path := metadataPath(root, "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadConfigSnapshot(root); err == nil {
		t.Fatal("snapshot with unknown fields was accepted")
	}
	if err := os.Truncate(path, maxConfigSnapshotBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadConfigSnapshot(root); err == nil {
		t.Fatal("oversized snapshot was accepted")
	}
}

func TestRunStateMissingRoundTripAndTransitions(t *testing.T) {
	root := t.TempDir()
	state, err := LoadRunState(root)
	if err != nil {
		t.Fatal(err)
	}
	if state.SchemaVersion != stateSchemaVersion || state.Pages == nil || len(state.Pages) != 0 {
		t.Fatalf("unexpected missing state default: %#v", state)
	}

	base := PageState{
		RelPath:           "guide/start.html",
		SourceHash:        strings.Repeat("1", 64),
		ConfigFingerprint: strings.Repeat("2", 64),
	}
	for _, status := range []PageStatus{StatusPending, StatusExtracted, StatusTranslated} {
		next := base
		next.Status = status
		if err := state.Transition(next); err != nil {
			t.Fatalf("transition to %s: %v", status, err)
		}
	}
	written := base
	written.Status = StatusWritten
	written.OutputHash = strings.Repeat("3", 64)
	if err := state.Transition(written); err != nil {
		t.Fatal(err)
	}
	backward := base
	backward.Status = StatusExtracted
	if err := state.Transition(backward); err == nil {
		t.Fatal("backward state transition was accepted")
	}

	restart := base
	restart.Status = StatusPending
	if err := state.Transition(restart); err != nil {
		t.Fatalf("stale written page could not restart: %v", err)
	}
	failure := base
	failure.Status = StatusFailed
	failure.Failure = FailureProvider
	if err := state.Transition(failure); err != nil {
		t.Fatal(err)
	}
	if err := state.Transition(restart); err != nil {
		t.Fatalf("failed page could not restart: %v", err)
	}

	if err := SaveRunState(root, state); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRunState(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, state) {
		t.Fatalf("state round trip mismatch:\n got %#v\nwant %#v", loaded, state)
	}
}

func TestRunStateRejectsInvalidTransitionsAndUnsafeData(t *testing.T) {
	state := RunState{SchemaVersion: stateSchemaVersion, Pages: map[string]PageState{}}
	base := PageState{
		RelPath:           "page.html",
		SourceHash:        strings.Repeat("1", 64),
		ConfigFingerprint: strings.Repeat("2", 64),
		Status:            StatusPending,
	}
	if err := state.Transition(base); err != nil {
		t.Fatal(err)
	}

	skipped := base
	skipped.Status = StatusTranslated
	if err := state.Transition(skipped); err == nil {
		t.Fatal("skipped forward state was accepted")
	}
	rawFailure := base
	rawFailure.Status = StatusFailed
	rawFailure.Failure = "provider returned secret source prose"
	if err := state.Transition(rawFailure); err == nil {
		t.Fatal("unsanitized failure was accepted")
	}
	traversal := base
	traversal.RelPath = "../page.html"
	if err := state.Transition(traversal); err == nil {
		t.Fatal("unsafe page path was accepted")
	}

	root := t.TempDir()
	path := metadataPath(root, "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"pages":{},"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRunState(root); err == nil {
		t.Fatal("state with unknown fields was accepted")
	}
	if err := os.Truncate(path, maxRunStateBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRunState(root); err == nil {
		t.Fatal("oversized state was accepted")
	}
}

func TestRunStateRejectsSymlinkFile(t *testing.T) {
	root := t.TempDir()
	path := metadataPath(root, "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.json")
	if err := os.WriteFile(target, []byte(`{"schema_version":1,"pages":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := LoadRunState(root); err == nil {
		t.Fatal("symlink state file was accepted")
	}
}

func TestRunStateCurrentPageVerifiesDestinationHash(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, "page.html")
	if err := os.WriteFile(destination, []byte("translated"), 0o600); err != nil {
		t.Fatal(err)
	}
	outputHash, err := hashRegularFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	page := Page{RelPath: "page.html", DestPath: destination, SourceHash: strings.Repeat("1", 64)}
	state := PageState{
		RelPath:           page.RelPath,
		SourceHash:        page.SourceHash,
		ConfigFingerprint: strings.Repeat("2", 64),
		OutputHash:        outputHash,
		Status:            StatusWritten,
	}
	if !pageStateCurrent(state, page, state.ConfigFingerprint) {
		t.Fatal("matching written page was not current")
	}
	if pageStateCurrent(state, page, strings.Repeat("3", 64)) {
		t.Fatal("configuration mismatch was treated as current")
	}
	if err := os.WriteFile(destination, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pageStateCurrent(state, page, state.ConfigFingerprint) {
		t.Fatal("tampered destination was treated as current")
	}
}

func TestReportSortsPathsAndOmitsSensitiveContent(t *testing.T) {
	root := t.TempDir()
	sentinelKey := "sk-sensitive-sentinel"
	sourceText := "private source prose"
	translatedText := "private translated prose"
	report := Report{
		Selected:  []string{"z.html", "a.html"},
		Succeeded: []string{"z.html", "a.html"},
		Failed:    []string{"m.html"},
		Failures: []PageFailure{{RelPath: "m.html", Detail: diagnostics.Failure{
			RelPath: "m.html", Stage: diagnostics.StageValidate, Code: "model_response_format_invalid",
		}}},
		CacheHits:   2,
		APIRequests: 1,
	}
	if err := SaveReport(root, report); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(metadataPath(root, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{sentinelKey, sourceText, translatedText} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("report leaked forbidden content %q", forbidden)
		}
	}
	var saved Report
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.Selected, []string{"a.html", "z.html"}) ||
		!reflect.DeepEqual(saved.Succeeded, []string{"a.html", "z.html"}) {
		t.Fatalf("report paths were not sorted: %#v", saved)
	}

	tooLarge := Report{Selected: []string{strings.Repeat("x", int(maxReportBytes))}}
	if err := SaveReport(root, tooLarge); err == nil {
		t.Fatal("oversized report was accepted")
	}
}

func TestReportSchema2RoundTripAndCompatibility(t *testing.T) {
	root := t.TempDir()
	if _, exists, err := LoadReport(root); err != nil || exists {
		t.Fatalf("missing report = exists %v, err %v", exists, err)
	}
	report := Report{
		SchemaVersion: 2,
		Selected:      []string{"b/index.html", "a/index.html"},
		Failed:        []string{"b/index.html", "a/index.html"},
		Failures: []PageFailure{
			{RelPath: "b/index.html", Detail: diagnostics.Failure{
				RelPath: "b/index.html", Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Message: "api_key=sk-sensitive-sentinel", Internal: &diagnostics.Internal{ResponseBody: "private source prose"},
			}},
			{RelPath: "a/index.html", Detail: diagnostics.Failure{RelPath: "a/index.html", Stage: diagnostics.StageValidate, Code: "model_response_format_invalid"}},
		},
	}
	if err := SaveReport(root, report); err != nil {
		t.Fatal(err)
	}
	got, exists, err := LoadReport(root)
	if err != nil || !exists || got.Failures[0].Detail.Code != report.Failures[0].Detail.Code {
		t.Fatalf("got=%+v exists=%v err=%v", got, exists, err)
	}
	if !reflect.DeepEqual(got.Selected, []string{"a/index.html", "b/index.html"}) {
		t.Fatalf("selected = %v", got.Selected)
	}
	if got.Failures[0].RelPath != "a/index.html" {
		t.Fatalf("failures were not sorted: %+v", got.Failures)
	}
	data, err := os.ReadFile(metadataPath(root, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private source prose") || strings.Contains(string(data), "sk-sensitive-sentinel") {
		t.Fatal("report serialized internal diagnostics")
	}

	path := metadataPath(root, "report.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadReport(root); err == nil {
		t.Fatal("report with unknown fields was accepted")
	}
	if err := os.Truncate(path, maxReportBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadReport(root); err == nil {
		t.Fatal("oversized report was accepted")
	}
}

func TestLoadReportRejectsFailureMappingMismatches(t *testing.T) {
	root := t.TempDir()
	validFailure := func(rel string) PageFailure {
		return PageFailure{RelPath: rel, Detail: diagnostics.Failure{
			RelPath: rel, Stage: diagnostics.StageValidate, Code: "model_response_format_invalid",
		}}
	}
	cases := []struct {
		name   string
		report Report
	}{
		{name: "missing", report: Report{SchemaVersion: reportSchemaVersion, Failed: []string{"b.html"}}},
		{name: "extra", report: Report{SchemaVersion: reportSchemaVersion, Failed: []string{"b.html"}, Failures: []PageFailure{validFailure("a.html")}}},
		{name: "duplicate", report: Report{SchemaVersion: reportSchemaVersion, Failed: []string{"b.html"}, Failures: []PageFailure{validFailure("b.html"), validFailure("b.html")}}},
		{name: "nested mismatch", report: Report{SchemaVersion: reportSchemaVersion, Failed: []string{"b.html"}, Failures: []PageFailure{{
			RelPath: "b.html", Detail: diagnostics.Failure{RelPath: "a.html", Stage: diagnostics.StageValidate, Code: "model_response_format_invalid"},
		}}}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if err := writeMetadataJSON(root, "report.json", maxReportBytes, testCase.report); err != nil {
				t.Fatal(err)
			}
			if _, _, err := LoadReport(root); err == nil {
				t.Fatalf("LoadReport accepted %s failure mapping", testCase.name)
			}
		})
	}
}

func TestSaveReportOwnsZeroSchemaAndRejectsOtherVersions(t *testing.T) {
	root := t.TempDir()
	if err := SaveReport(root, Report{}); err != nil {
		t.Fatalf("SaveReport zero schema: %v", err)
	}
	loaded, exists, err := LoadReport(root)
	if err != nil || !exists || loaded.SchemaVersion != reportSchemaVersion {
		t.Fatalf("saved zero schema = %#v, exists %v, err %v", loaded, exists, err)
	}
	if err := SaveReport(root, Report{SchemaVersion: stateSchemaVersion}); err == nil {
		t.Fatal("SaveReport accepted a non-v2 schema")
	}
}

func testConfigSnapshot() ConfigSnapshot {
	return ConfigSnapshot{
		SchemaVersion:  stateSchemaVersion,
		TargetLanguage: "zh-CN",
		Provider:       "deepseek",
		Model:          "deepseek-chat",
		PromptVersion:  "v1",
		Scope:          ScopeMain,
		Selector:       "main",
		GlossaryDigest: strings.Repeat("a", 64),
		Fingerprint:    strings.Repeat("b", 64),
	}
}
