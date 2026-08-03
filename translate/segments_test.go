package translate

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestExtractSegmentsGroupsBlocksAndProtectsStructure(t *testing.T) {
	doc := parseSegmentHTML(t, `<html><head><title>Sample Manual</title></head><body><main><h1>Install Guide</h1><p id="lesson">Use <strong>the tool</strong>, run <code>kage --help</code>, visit https://example.com.</p><p hidden>secret text</p></main></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain, Selector: "main"})
	if err != nil {
		t.Fatal(err)
	}
	_, segments, err := ExtractSegments(doc, roots)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 3 {
		t.Fatalf("segment count = %d, want title, heading, paragraph", len(segments))
	}
	wantIDs := []string{"seg-000001", "seg-000002", "seg-000003"}
	for i, want := range wantIDs {
		if segments[i].ID != want {
			t.Fatalf("segment %d ID = %q, want %q", i, segments[i].ID, want)
		}
	}
	if segments[0].Text != `[[KAGE_T0]]Sample Manual[[/KAGE_T0]]` {
		t.Fatalf("title segment = %q", segments[0].Text)
	}
	paragraph := segments[2].Text
	for _, raw := range []string{"kage --help", "https://example.com", "secret text"} {
		if strings.Contains(paragraph, raw) {
			t.Fatalf("paragraph leaked protected or hidden text %q: %s", raw, paragraph)
		}
	}
	for _, marker := range []string{"[[KAGE_T0]]", "[[KAGE_T1]]", "[[KAGE_P0]]", "[[KAGE_P1]]"} {
		if !strings.Contains(paragraph, marker) {
			t.Fatalf("paragraph missing marker %q: %s", marker, paragraph)
		}
	}
}

func TestSegmentDocumentApplyPreservesHTMLAndProtectedContent(t *testing.T) {
	doc := parseSegmentHTML(t, `<html><head><title>Sample Manual</title></head><body><main><h1>Install Guide</h1><p id="lesson" class="lead">Use <strong>the tool</strong>, run <code>kage --help</code>, visit https://example.com.</p></main></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeMain, Selector: "main"})
	if err != nil {
		t.Fatal(err)
	}
	segmentDoc, _, err := ExtractSegments(doc, roots)
	if err != nil {
		t.Fatal(err)
	}

	translations := map[string]string{
		"seg-000001": `[[KAGE_T0]]示例手册[[/KAGE_T0]]`,
		"seg-000002": `[[KAGE_T0]]安装指南[[/KAGE_T0]]`,
		"seg-000003": `[[KAGE_T0]]使用[[/KAGE_T0]][[KAGE_T1]]该工具[[/KAGE_T1]][[KAGE_T2]]，运行[[/KAGE_T2]][[KAGE_P0]][[KAGE_T3]]，访问[[KAGE_P1]]。[[/KAGE_T3]]`,
	}
	if err := segmentDoc.Apply(translations); err != nil {
		t.Fatal(err)
	}
	out, err := segmentDoc.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<title>示例手册</title>",
		"<h1>安装指南</h1>",
		"<strong>该工具</strong>",
		"<code>kage --help</code>",
		"https://example.com",
		`id="lesson" class="lead"`,
	} {
		if !bytes.Contains(out, []byte(want)) {
			t.Fatalf("rendered HTML missing %q:\n%s", want, out)
		}
	}
}

func TestSegmentDocumentApplyRejectsInvalidTranslationBeforeMutation(t *testing.T) {
	valid := map[string]string{
		"seg-000001": `[[KAGE_T0]]示例手册[[/KAGE_T0]]`,
		"seg-000002": `[[KAGE_T0]]安装指南[[/KAGE_T0]]`,
		"seg-000003": `[[KAGE_T0]]使用[[/KAGE_T0]][[KAGE_T1]]该工具[[/KAGE_T1]][[KAGE_T2]]，运行[[/KAGE_T2]][[KAGE_P0]][[KAGE_T3]]，访问[[KAGE_P1]]。[[/KAGE_T3]]`,
	}
	tests := []struct {
		name   string
		mutate func(map[string]string)
	}{
		{"missing segment", func(values map[string]string) { delete(values, "seg-000002") }},
		{"unknown segment", func(values map[string]string) { values["seg-999999"] = `[[KAGE_T0]]额外[[/KAGE_T0]]` }},
		{"missing text marker", func(values map[string]string) { values["seg-000001"] = "示例手册" }},
		{"changed protected marker", func(values map[string]string) {
			values["seg-000003"] = strings.Replace(values["seg-000003"], "[[KAGE_P0]]", "[[KAGE_P9]]", 1)
		}},
		{"text outside marker", func(values map[string]string) { values["seg-000001"] = "outside" + values["seg-000001"] }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := parseSegmentHTML(t, `<html><head><title>Sample Manual</title></head><body><main><h1>Install Guide</h1><p>Use <strong>the tool</strong>, run <code>kage --help</code>, visit https://example.com.</p></main></body></html>`)
			roots, err := FindContentRoots(doc, Config{Scope: ScopeMain, Selector: "main"})
			if err != nil {
				t.Fatal(err)
			}
			segmentDoc, _, err := ExtractSegments(doc, roots)
			if err != nil {
				t.Fatal(err)
			}
			before, err := segmentDoc.Render()
			if err != nil {
				t.Fatal(err)
			}
			values := cloneTranslations(valid)
			tt.mutate(values)
			if err := segmentDoc.Apply(values); err == nil {
				t.Fatal("Apply() error = nil, want strict validation failure")
			}
			after, err := segmentDoc.Render()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("invalid translation mutated the document")
			}
		})
	}
}

func TestExtractSegmentsRejectsMissingDocumentOrRoots(t *testing.T) {
	if _, _, err := ExtractSegments(nil, nil); err == nil {
		t.Fatal("nil document error = nil")
	}
	doc := parseSegmentHTML(t, `<html><body><p>Text</p></body></html>`)
	if _, _, err := ExtractSegments(doc, nil); err == nil {
		t.Fatal("empty roots error = nil")
	}
}

func TestExtractSegmentsIncludesStandaloneVisibleControlsInAllScope(t *testing.T) {
	doc := parseSegmentHTML(t, `<html><body><nav><a href="/">Home</a><button type="button">Next</button></nav><footer><span>Copyright notice</span></footer></body></html>`)
	roots, err := FindContentRoots(doc, Config{Scope: ScopeAll})
	if err != nil {
		t.Fatal(err)
	}
	_, segments, err := ExtractSegments(doc, roots)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 3 {
		t.Fatalf("segment count = %d, want link, button, and footer span", len(segments))
	}
	want := []string{"Home", "Next", "Copyright notice"}
	for index, text := range want {
		if !strings.Contains(segments[index].Text, text) {
			t.Fatalf("segment %d = %q, want %q", index, segments[index].Text, text)
		}
	}
}

func parseSegmentHTML(t *testing.T, source string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func cloneTranslations(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
