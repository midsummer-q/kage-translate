package siteflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tamnd/kage/clone"
	"github.com/tamnd/kage/translate"
	"golang.org/x/net/html"
)

func TestProfileRoundTripIsStrictAndAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	profile := Profile{SchemaVersion: 1, Host: "example.test", ScopePrefix: "/docs/", PreferredPageMode: clone.PageModeAuto, ContentRule: translate.ContentRule{Kind: "main"}, StructureFingerprint: strings.Repeat("a", 64)}
	if err := SaveProfile(path, profile); err != nil {
		t.Fatal(err)
	}
	got, exists, err := LoadProfile(path)
	if err != nil || !exists || got != profile {
		t.Fatalf("got=%+v exists=%v err=%v", got, exists, err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, exists, err := LoadProfile(path); err != nil || exists || got != (Profile{}) {
		t.Fatalf("unknown-field profile=%+v exists=%v err=%v", got, exists, err)
	}
}

func TestProfileTreatsOversizedArtifactAsCleanMissAndRejectsUnsafePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 1<<20|1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, exists, err := LoadProfile(path); err != nil || exists || got != (Profile{}) {
		t.Fatalf("oversized profile=%+v exists=%v err=%v", got, exists, err)
	}
	if err := SaveProfile(filepath.Dir(path), Profile{}); err == nil {
		t.Fatal("directory profile path was accepted")
	}
}

func TestProfileOptionalInvalidArtifactsAreCleanMissesAndFallbackToInference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	if got, exists, err := LoadProfile(path); err != nil || exists || got != (Profile{}) {
		t.Fatalf("missing profile=%+v exists=%v err=%v", got, exists, err)
	}
	valid := Profile{SchemaVersion: 1, Host: "example.test", ScopePrefix: "/", PreferredPageMode: clone.PageModeAuto, ContentRule: translate.ContentRule{Kind: "main"}, StructureFingerprint: strings.Repeat("a", 64)}
	cases := []struct {
		name string
		data []byte
	}{
		{name: "oversized", data: []byte(strings.Repeat("x", 1<<20|1))},
		{name: "malformed", data: []byte(`{"schema_version":`)},
		{name: "unknown field", data: []byte(`{"schema_version":1,"host":"example.test","scope_prefix":"/","preferred_page_mode":"auto","content_rule":{"kind":"main"},"structure_fingerprint":"` + strings.Repeat("a", 64) + `","unknown":true}`)},
		{name: "invalid semantic rule", data: []byte(`{"schema_version":1,"host":"example.test","scope_prefix":"/","preferred_page_mode":"auto","content_rule":{"kind":"xpath","value":"//main"},"structure_fingerprint":"` + strings.Repeat("a", 64) + `"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, exists, err := LoadProfile(path)
			if err != nil || exists || got != (Profile{}) {
				t.Fatalf("profile=%+v exists=%v err=%v", got, exists, err)
			}
			doc := parseHTML(t, `<body><main><p>`+strings.Repeat("Body prose for conservative profile inference. ", 3)+`</p></main></body>`)
			cfg := translate.Config{Scope: translate.ScopeMain}
			if roots, decision, findErr := translate.FindContentRootsDetailed(doc, cfg); findErr != nil || len(roots) != 1 || decision.Strategy != "semantic" {
				t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, findErr)
			}
		})
	}
	if err := SaveProfile(path, valid); err != nil {
		t.Fatal(err)
	}
	staleDoc := parseHTML(t, `<body><article><p>`+strings.Repeat("Body prose for conservative profile inference. ", 3)+`</p></article></body>`)
	loaded, exists, err := LoadProfile(path)
	if err != nil || !exists || ProfileCurrent(loaded, "example.test", staleDoc) {
		t.Fatalf("profile=%+v exists=%v current=%v err=%v", loaded, exists, ProfileCurrent(loaded, "example.test", staleDoc), err)
	}
	cfg := translate.Config{Scope: translate.ScopeMain}
	if roots, decision, findErr := translate.FindContentRootsDetailed(staleDoc, cfg); findErr != nil || len(roots) != 1 || decision.Rule.Kind != "article" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, findErr)
	}
}

func TestProfileStructureFingerprintIsDeterministic(t *testing.T) {
	before := parseHTML(t, `<body><main><h1>A</h1><p>Body</p></main></body>`)
	after := parseHTML(t, `<body><main><h1>Changed</h1><p>Different text</p></main></body>`)
	if StructureFingerprint(before) != StructureFingerprint(after) {
		t.Fatal("text changed structural fingerprint")
	}
}

func TestProfileCurrentRejectsChangedStructureAndHost(t *testing.T) {
	before := parseHTML(t, `<body><main><h1>A</h1><p>Body</p></main></body>`)
	after := parseHTML(t, `<body><div id="app"><article><h1>A</h1><p>Body</p></article></div></body>`)
	profile := BuildProfile("example.test", "/docs/", clone.PageModeAuto, before, []translate.ScopeDecision{{Strategy: "semantic", Rule: translate.ContentRule{Kind: "main"}}})
	if ProfileCurrent(profile, "example.test", after) {
		t.Fatal("stale profile accepted")
	}
	if ProfileCurrent(profile, "other.test", before) {
		t.Fatal("wrong-host profile accepted")
	}
}

func TestProfileBuildRequiresStrictMajoritySemanticRule(t *testing.T) {
	doc := parseHTML(t, `<body><main><p>Body</p></main></body>`)
	profile := BuildProfile("example.test", "/", clone.PageModeAuto, doc, []translate.ScopeDecision{
		{Strategy: "semantic", Rule: translate.ContentRule{Kind: "main"}},
		{Strategy: "semantic", Rule: translate.ContentRule{Kind: "main"}},
		{Strategy: "heuristic"},
	})
	if profile.ContentRule.Kind != "main" {
		t.Fatalf("profile=%+v", profile)
	}
	profile = BuildProfile("example.test", "/", clone.PageModeAuto, doc, []translate.ScopeDecision{
		{Strategy: "semantic", Rule: translate.ContentRule{Kind: "main"}},
		{Strategy: "semantic", Rule: translate.ContentRule{Kind: "article"}},
	})
	if profile.ContentRule.Kind != "" {
		t.Fatalf("unstable rule stored: %+v", profile)
	}
}

func parseHTML(t *testing.T, source string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
