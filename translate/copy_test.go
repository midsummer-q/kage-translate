package translate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyMirrorCreatesIndependentMirrorAndSkipsTranslationMetadata(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	files := map[string]string{
		"index.html":                  "<html><body>home</body></html>",
		"guide/start.html":            "<html><body>guide</body></html>",
		"assets/site.css":             "body { color: black; }",
		"_kage/state.json":            `{"url":"https://example.test"}`,
		"_kage/translate/config.json": `{"old":true}`,
		"_kage/translate/cache/aa/x":  "old translation cache",
	}
	for rel, content := range files {
		writeTestFile(t, filepath.Join(source, filepath.FromSlash(rel)), content)
	}
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	if err := copyMirror(cfg, nil); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"index.html", "guide/start.html", "assets/site.css", "_kage/state.json"} {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil || string(got) != files[rel] {
			t.Fatalf("copied %s = %q, err %v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "_kage", "translate", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("source translation metadata was copied: %v", err)
	}

	outputPath := filepath.Join(out, "assets", "site.css")
	if err := os.WriteFile(outputPath, []byte("changed output"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceData, err := os.ReadFile(filepath.Join(source, "assets", "site.css"))
	if err != nil || string(sourceData) != files["assets/site.css"] {
		t.Fatalf("output mutation changed source: %q, err %v", sourceData, err)
	}
}

func TestCopyMirrorPreservesExistingSelectedPages(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "page.html"), "source page")
	writeTestFile(t, filepath.Join(source, "asset.txt"), "new asset")
	writeTestFile(t, filepath.Join(out, "page.html"), "translated page")
	writeTestFile(t, filepath.Join(out, "asset.txt"), "old asset")

	cfg := DefaultConfig(source)
	cfg.OutDir = out
	if err := copyMirror(cfg, map[string]bool{"page.html": true}); err != nil {
		t.Fatal(err)
	}
	page, _ := os.ReadFile(filepath.Join(out, "page.html"))
	asset, _ := os.ReadFile(filepath.Join(out, "asset.txt"))
	if string(page) != "translated page" || string(asset) != "new asset" {
		t.Fatalf("page=%q asset=%q", page, asset)
	}
}

func TestCopyMirrorRejectsSymlinkBeforeCreatingOutput(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "index.html"), "page")
	target := filepath.Join(root, "target.txt")
	writeTestFile(t, target, "private")
	if err := os.Symlink(target, filepath.Join(source, "escape.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg := DefaultConfig(source)
	cfg.OutDir = out
	if err := copyMirror(cfg, nil); err == nil {
		t.Fatal("source symlink was accepted")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("output was created before safety scan completed: %v", err)
	}
}

func TestCopyMirrorRejectsUnsafeExistingDestination(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "out")
	writeTestFile(t, filepath.Join(source, "index.html"), "source")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.html")
	writeTestFile(t, target, "private")
	if err := os.Symlink(target, filepath.Join(out, "index.html")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg := DefaultConfig(source)
	cfg.OutDir = out
	if err := copyMirror(cfg, nil); err == nil {
		t.Fatal("destination symlink was accepted")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "private" {
		t.Fatalf("symlink target was modified: %q, err %v", got, err)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
