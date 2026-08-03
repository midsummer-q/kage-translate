package translate

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestValidateSelectorAcceptsDocumentedSubset(t *testing.T) {
	for _, selector := range []string{"", "main", "#content", ".manual article", "main > article", "div.manual#content > p.note"} {
		t.Run(selector, func(t *testing.T) {
			if err := ValidateSelector(selector); err != nil {
				t.Fatalf("ValidateSelector(%q) error = %v", selector, err)
			}
		})
	}
}

func TestValidateSelectorRejectsUnsupportedOrMalformedSyntax(t *testing.T) {
	for _, selector := range []string{
		"[role=main]",
		"main:first-child",
		"main, article",
		"main + article",
		"main ~ article",
		"> main",
		"main >",
		"main >> article",
		"div#",
		".",
	} {
		t.Run(selector, func(t *testing.T) {
			if err := ValidateSelector(selector); err == nil {
				t.Fatalf("ValidateSelector(%q) error = nil, want rejection", selector)
			}
		})
	}
}

func TestFindContentRootsUsesExplicitSelector(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><nav>`+repeatedLinks()+`</nav><div id="content"><p>`+scopeLongText()+`</p></div></body></html>`)
	cfg := Config{Scope: ScopeMain, Selector: "#content"}
	roots, err := FindContentRoots(doc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || attrValue(roots[0], "id") != "content" {
		t.Fatalf("roots = %v, want #content", roots)
	}
}

func TestFindContentRootsDoesNotBroadenMissingExplicitSelector(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><main><p>`+scopeLongText()+`</p></main></body></html>`)
	cfg := Config{Scope: ScopeMain, Selector: "#missing"}
	_, err := FindContentRoots(doc, cfg)
	if !errors.Is(err, ErrContentScope) {
		t.Fatalf("error = %v, want ErrContentScope", err)
	}
}

func TestFindContentRootsPrefersVisibleSemanticMain(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><main><article><p>`+scopeLongText()+`</p></article></main></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0].Data != "main" {
		t.Fatalf("root = %v, want main", roots)
	}
}

func TestFindContentRootsUsesVisibleRoleMain(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><div role="main"><p>`+scopeLongText()+`</p></div></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || attrValue(roots[0], "role") != "main" {
		t.Fatalf("root = %v, want role=main", roots)
	}
}

func TestFindContentRootsRejectsLinkDominatedSemanticRootForProseFallback(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><main>`+strings.Repeat(`<a href="/next">Navigation item </a>`, 12)+`</main><section id="prose"><h1>Guide</h1><p>`+scopeLongText()+scopeLongText()+`</p></section></body></html>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain})
	if err != nil || len(roots) != 1 || attrValue(roots[0], "id") != "prose" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if len(decision.Candidates) == 0 || decision.Candidates[0].Rule.Kind != "main" || decision.Candidates[0].Accepted || decision.Candidates[0].Reason != "link-dominated visible content" {
		t.Fatalf("main candidate evidence=%+v", decision.Candidates)
	}
}

func TestFindContentRootsRejectsEmptyProfileRuleForProseFallback(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><article></article><section id="prose"><h1>Guide</h1><p>`+scopeLongText()+scopeLongText()+`</p></section></body></html>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if err != nil || len(roots) != 1 || attrValue(roots[0], "id") != "prose" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if len(decision.Candidates) == 0 || decision.Candidates[0].Rule.Kind != "article" || decision.Candidates[0].Accepted || decision.Candidates[0].Reason != "too little visible content" {
		t.Fatalf("profile candidate evidence=%+v", decision.Candidates)
	}
}

func TestFindContentRootsRejectsShortSemanticAndProfileCandidates(t *testing.T) {
	for _, test := range []struct{ name, root, profile string }{
		{"main", "<main><p>short</p></main>", ""}, {"article", "<article><p>short</p></article>", ""},
		{"role-main", `<div role="main"><p>short</p></div>`, ""}, {"profile", "<article><p>short</p></article>", "article"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := parseScopeHTML(t, `<body>`+test.root+`<section id="prose"><h1>Guide</h1><p>`+scopeLongText()+scopeLongText()+`</p></section></body>`)
			cfg := Config{Scope: ScopeMain}
			if test.profile != "" {
				cfg.ProfileRule = ContentRule{Kind: test.profile}
			}
			roots, decision, err := FindContentRootsDetailed(doc, cfg)
			if err != nil || len(roots) != 1 || attrValue(roots[0], "id") != "prose" || len(decision.Candidates) == 0 || decision.Candidates[0].Accepted || decision.Candidates[0].Reason != "too little visible content" {
				t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
			}
		})
	}
}

func TestFindContentRootsRecordsOneRejectedUniqueProfileCandidate(t *testing.T) {
	doc := parseScopeHTML(t, `<body><article><p>short</p></article><section id="prose"><h1>Guide</h1><p>`+scopeLongText()+scopeLongText()+`</p></section></body>`)
	_, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if err != nil || len(decision.Candidates) == 0 || decision.Candidates[0].Rule.Kind != "article" || decision.Candidates[0].Reason != "too little visible content" {
		t.Fatalf("decision=%+v err=%v", decision, err)
	}
	articleCandidates := 0
	for _, candidate := range decision.Candidates {
		if candidate.Rule.Kind == "article" {
			articleCandidates++
		}
	}
	if articleCandidates != 1 {
		t.Fatalf("duplicate profile/semantic evidence=%+v", decision.Candidates)
	}
}

func TestFindContentRootsIgnoresHiddenSemanticCandidate(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><main hidden><p>`+scopeLongText()+`</p></main><section><p>`+scopeLongText()+scopeLongText()+`</p></section></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0].Data != "section" {
		t.Fatalf("root = %v, want visible section", roots)
	}
}

func TestFindContentRootsIgnoresImportantInlineHiddenCandidate(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><main style="DISPLAY: none !important"><p>`+scopeLongText()+`</p></main><section id="visible"><p>`+scopeLongText()+scopeLongText()+`</p></section></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || attrValue(roots[0], "id") != "visible" {
		t.Fatalf("root = %v, want #visible", roots)
	}
}

func TestFindContentRootsScopeAllUsesBody(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><nav>Menu</nav><p>Text</p></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeAll})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0].Data != "body" {
		t.Fatalf("root = %v, want body", roots)
	}
}

func TestFindContentRootsHeuristicBeatsLinkHeavyNavigation(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><div class="nav">`+repeatedLinks()+`</div><section id="lesson"><h1>Lesson</h1><p>`+scopeLongText()+scopeLongText()+`</p><p>`+scopeLongText()+`</p></section></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || attrValue(roots[0], "id") != "lesson" {
		t.Fatalf("root = %v, want #lesson", roots)
	}
}

func TestFindContentRootsHeuristicPrefersSpecificNestedCandidate(t *testing.T) {
	text := scopeLongText() + scopeLongText()
	doc := parseScopeHTML(t, `<html><body><div id="wrapper"><section id="lesson"><p>`+text+`</p></section></div></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || attrValue(roots[0], "id") != "lesson" {
		t.Fatalf("root = %v, want nested #lesson", roots)
	}
}

func TestFindContentRootsUsesBodyForTexinfoStyleTopLevelProse(t *testing.T) {
	longCode := strings.Repeat("command output and debugger symbols ", 20)
	doc := parseScopeHTML(t, `<html><body>`+
		`<div class="header"><p>Next: <a href="/next">Next</a>, Up: <a href="/top">Top</a></p></div>`+
		`<h2>A Sample Session</h2>`+
		`<p>`+scopeLongText()+`</p>`+
		`<div class="smallexample"><pre>`+longCode+`</pre></div>`+
		`<p>`+scopeLongText()+`</p>`+
		`</body></html>`)

	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0].Data != "body" {
		t.Fatalf("root = %s.%s, want body", roots[0].Data, attrValue(roots[0], "class"))
	}
}

func TestFindContentRootsRejectsAmbiguousCandidates(t *testing.T) {
	text := scopeLongText() + scopeLongText()
	doc := parseScopeHTML(t, `<html><body><section id="one"><p>`+text+`</p></section><section id="two"><p>`+text+`</p></section></body></html>`)
	_, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if !errors.Is(err, ErrContentScope) {
		t.Fatalf("error = %v, want ErrContentScope", err)
	}
}

func TestFindContentRootsRejectsShortCandidate(t *testing.T) {
	doc := parseScopeHTML(t, `<html><body><section><p>Too short.</p></section></body></html>`)
	_, err := FindContentRoots(doc, Config{Scope: ScopeMain})
	if !errors.Is(err, ErrContentScope) {
		t.Fatalf("error = %v, want ErrContentScope", err)
	}
}

func TestFindContentRootsDetailedExplainsRejectedCandidates(t *testing.T) {
	doc := parseScopeHTML(t, `<body><nav>`+strings.Repeat("link ", 30)+`</nav><main><h1>Title</h1><p>`+strings.Repeat("text ", 40)+`</p></main></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, DefaultConfig(t.TempDir()))
	if err != nil || len(roots) != 1 {
		t.Fatalf("roots=%d decision=%+v err=%v", len(roots), decision, err)
	}
	if decision.Strategy != "semantic" || decision.Rule.Kind != "main" {
		t.Fatalf("decision=%+v", decision)
	}
	if len(decision.Candidates) == 0 {
		t.Fatal("missing candidate evidence")
	}
}

func TestFindContentRootsDetailedRecordsExplicitSelector(t *testing.T) {
	doc := parseScopeHTML(t, `<body><main><p>`+scopeLongText()+`</p></main><div id="content"><p>`+scopeLongText()+`</p></div></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, Selector: "#content"})
	if err != nil || len(roots) != 1 || attrValue(roots[0], "id") != "content" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if decision.Strategy != "selector" || decision.Rule != (ContentRule{Kind: "selector", Value: "#content"}) {
		t.Fatalf("decision=%+v", decision)
	}
}

func TestFindContentRootsDetailedUsesValidProfileRule(t *testing.T) {
	doc := parseScopeHTML(t, `<body><article><p>`+scopeLongText()+`</p></article></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if err != nil || len(roots) != 1 || roots[0].Data != "article" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if decision.Strategy != "profile" || decision.Rule.Kind != "article" {
		t.Fatalf("decision=%+v", decision)
	}
}

func TestFindContentRootsDetailedFallsBackFromStaleProfileRule(t *testing.T) {
	doc := parseScopeHTML(t, `<body><main><p>`+scopeLongText()+`</p></main></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if err != nil || len(roots) != 1 || roots[0].Data != "main" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if decision.Strategy != "semantic" || decision.Rule.Kind != "main" {
		t.Fatalf("decision=%+v", decision)
	}
	if len(decision.Candidates) == 0 || decision.Candidates[0].Rule.Kind != "article" || decision.Candidates[0].Reason != "profile rule has no visible match" || decision.Candidates[0].VisibleChars != 0 || decision.Candidates[0].LinkChars != 0 {
		t.Fatalf("missing stale-profile rejection: %+v", decision.Candidates)
	}
}

func TestFindContentRootsDetailedRecordsAmbiguousProfileCandidates(t *testing.T) {
	doc := parseScopeHTML(t, `<body><main><p>`+scopeLongText()+`</p></main><article><p>`+scopeLongText()+`</p></article><article><p>`+scopeLongText()+`</p></article></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if err != nil || len(roots) != 1 || roots[0].Data != "main" || decision.Strategy != "semantic" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if len(decision.Candidates) < 2 {
		t.Fatalf("candidates=%+v", decision.Candidates)
	}
	for _, candidate := range decision.Candidates[:2] {
		if candidate.Rule.Kind != "article" || candidate.Accepted || candidate.Reason != "profile rule has multiple visible matches" || candidate.VisibleChars == 0 {
			t.Fatalf("candidate=%+v", candidate)
		}
	}
}

func TestFindContentRootsDetailedSelectorPrecedesProfile(t *testing.T) {
	doc := parseScopeHTML(t, `<body><main><p>`+scopeLongText()+`</p></main><div id="content"><p>`+scopeLongText()+`</p></div></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, Selector: "#content", ProfileRule: ContentRule{Kind: "main"}})
	if err != nil || len(roots) != 1 || attrValue(roots[0], "id") != "content" || decision.Strategy != "selector" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
}

func TestFindContentRootsDetailedCandidateOrderIsDeterministic(t *testing.T) {
	doc := parseScopeHTML(t, `<body><article><p>`+scopeLongText()+`</p></article><article><p>`+scopeLongText()+`</p></article><section><p>`+scopeLongText()+scopeLongText()+`</p></section></body>`)
	_, first, firstErr := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	_, second, secondErr := FindContentRootsDetailed(doc, Config{Scope: ScopeMain, ProfileRule: ContentRule{Kind: "article"}})
	if firstErr != nil || secondErr != nil || !reflect.DeepEqual(first.Candidates, second.Candidates) {
		t.Fatalf("first=%+v firstErr=%v second=%+v secondErr=%v", first, firstErr, second, secondErr)
	}
}

func TestFindContentRootsDetailedExplainsAmbiguousCandidates(t *testing.T) {
	text := scopeLongText() + scopeLongText()
	doc := parseScopeHTML(t, `<body><section id="one"><p>`+text+`</p></section><section id="two"><p>`+text+`</p></section></body>`)
	_, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain})
	if !errors.Is(err, ErrContentScope) || len(decision.Candidates) < 2 {
		t.Fatalf("decision=%+v err=%v", decision, err)
	}
	for _, candidate := range decision.Candidates {
		if candidate.Accepted || candidate.Reason == "" {
			t.Fatalf("candidate=%+v", candidate)
		}
	}
}

func TestFindContentRootsDetailedExplainsTexinfoBodyFallback(t *testing.T) {
	doc := parseScopeHTML(t, `<body><h2>Chapter</h2><p>`+scopeLongText()+`</p><p>`+scopeLongText()+`</p></body>`)
	roots, decision, err := FindContentRootsDetailed(doc, Config{Scope: ScopeMain})
	if err != nil || len(roots) != 1 || roots[0].Data != "body" {
		t.Fatalf("roots=%v decision=%+v err=%v", roots, decision, err)
	}
	if decision.Strategy != "body" || decision.Rule.Kind != "body" {
		t.Fatalf("decision=%+v", decision)
	}
}

func parseScopeHTML(t *testing.T, source string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func scopeLongText() string {
	return "This documentation paragraph contains enough meaningful explanatory prose for conservative main content detection to accept it. "
}

func repeatedLinks() string {
	return `<a href="/a">Alpha</a><a href="/b">Beta</a><a href="/c">Gamma</a><a href="/d">Delta</a>`
}
