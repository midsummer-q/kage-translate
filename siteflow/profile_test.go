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
	if _, _, err := LoadProfile(path); err == nil {
		t.Fatal("unknown profile field was accepted")
	}
}

func TestProfileRejectsOversizedAndUnsafePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 1<<20|1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadProfile(path); err == nil {
		t.Fatal("oversized profile was accepted")
	}
	if err := SaveProfile(filepath.Dir(path), Profile{}); err == nil {
		t.Fatal("directory profile path was accepted")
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
