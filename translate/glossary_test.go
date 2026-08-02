package translate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadGlossaryEmptyPathHasStableDigest(t *testing.T) {
	glossary, err := LoadGlossary("")
	if err != nil {
		t.Fatal(err)
	}
	if len(glossary.Terms) != 0 {
		t.Fatalf("terms = %v, want empty", glossary.Terms)
	}
	const emptyMapSHA256 = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	if glossary.Digest != emptyMapSHA256 {
		t.Fatalf("digest = %q, want %q", glossary.Digest, emptyMapSHA256)
	}
}

func TestLoadGlossaryYAMLAndJSONCanonicalizeIdentically(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "terms.yaml")
	jsonPath := filepath.Join(dir, "terms.json")
	if err := os.WriteFile(yamlPath, []byte("\" GDB \" : ' 调试器 '\nbreakpoint: 断点\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonPath, []byte(`{"breakpoint":"断点","GDB":"调试器"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	yamlGlossary, err := LoadGlossary(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	jsonGlossary, err := LoadGlossary(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if yamlGlossary.Digest != jsonGlossary.Digest {
		t.Fatalf("digests differ: YAML %q JSON %q", yamlGlossary.Digest, jsonGlossary.Digest)
	}
	if yamlGlossary.Terms["GDB"] != "调试器" || yamlGlossary.Terms["breakpoint"] != "断点" {
		t.Fatalf("normalized terms = %v", yamlGlossary.Terms)
	}
}

func TestLoadGlossaryRejectsInvalidContentWithoutEchoingIt(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		ext  string
		body string
	}{
		{"blank key", ".json", `{" ":"value"}`},
		{"blank value", ".yaml", "term: '   '\n"},
		{"duplicate after trim", ".json", `{"GDB":"one"," GDB ":"two"}`},
		{"malformed secret", ".json", `{"TOP-SECRET-GLOSSARY"`},
		{"unsupported extension", ".txt", "term=value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tt.name, " ", "-")+tt.ext)
			if err := os.WriteFile(path, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadGlossary(path)
			if err == nil {
				t.Fatal("LoadGlossary() error = nil, want rejection")
			}
			if strings.Contains(err.Error(), "TOP-SECRET-GLOSSARY") {
				t.Fatalf("error exposed glossary content: %v", err)
			}
		})
	}
}

func TestLoadGlossaryRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.json")
	if err := os.WriteFile(path, bytesOfSize(maxGlossaryBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGlossary(path); err == nil {
		t.Fatal("LoadGlossary() error = nil, want size rejection")
	}
}

func bytesOfSize(size int64) []byte {
	return []byte(strings.Repeat("x", int(size)))
}
