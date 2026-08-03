package translate

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDiscoverPagesFiltersSortsHashesAndLimits(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	writeFixture(t, source, "index.html", "home")
	writeFixture(t, source, "guide/setup.HTML", "setup")
	writeFixture(t, source, "guide/index.html", "guide")
	writeFixture(t, source, "guide/skip.html", "skip")
	writeFixture(t, source, "styles/site.css", "body{}")
	writeFixture(t, source, "_kage/state.json", "{}")
	writeFixture(t, source, "_kage/hidden.html", "internal")

	cfg := DefaultConfig(source)
	cfg.Include = []string{"guide/**"}
	cfg.Exclude = []string{"**/skip.html"}
	cfg.MaxPages = 2

	pages, err := DiscoverPages(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(pages))
	for i, page := range pages {
		got[i] = page.RelPath
	}
	want := []string{"guide/index.html", "guide/setup.HTML"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}

	for _, page := range pages {
		body, err := os.ReadFile(page.SourcePath)
		if err != nil {
			t.Fatal(err)
		}
		wantHash := fmt.Sprintf("%x", sha256.Sum256(body))
		if page.SourceHash != wantHash {
			t.Fatalf("%s hash = %q, want %q", page.RelPath, page.SourceHash, wantHash)
		}
		wantDest := filepath.Join(cfg.OutDir, filepath.FromSlash(page.RelPath))
		if page.DestPath != wantDest {
			t.Fatalf("%s destination = %q, want %q", page.RelPath, page.DestPath, wantDest)
		}
	}
}

func TestDiscoverPagesAppliesLimitAfterDeterministicSort(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	writeFixture(t, source, "z.html", "z")
	writeFixture(t, source, "a.html", "a")
	writeFixture(t, source, "m.html", "m")

	cfg := DefaultConfig(source)
	cfg.MaxPages = 1
	pages, err := DiscoverPages(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || pages[0].RelPath != "a.html" {
		t.Fatalf("pages = %+v, want only a.html", pages)
	}
}

func TestDiscoverPagesSelectsExactNormalizedPathsWithoutGlobs(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	writeFixture(t, source, "a[1].html", "brackets")
	writeFixture(t, source, "a1.html", "plain")
	writeFixture(t, source, "guide/index.html", "guide")

	cfg := DefaultConfig(source)
	cfg.ExactPaths = []string{"guide/index.html", "a[1].html"}
	pages, err := DiscoverPages(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{pages[0].RelPath, pages[1].RelPath}
	want := []string{"a[1].html", "guide/index.html"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}

	cfg.ExactPaths = []string{"../outside.html"}
	if _, err := DiscoverPages(cfg); err == nil {
		t.Fatal("unsafe exact path was accepted")
	}
}

func TestDiscoverPagesRejectsSymlinkEntry(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	writeFixture(t, source, "index.html", "home")
	outside := filepath.Join(parent, "outside.html")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(source, "linked.html")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := DiscoverPages(DefaultConfig(source)); err == nil {
		t.Fatal("DiscoverPages() error = nil, want symlink rejection")
	}
}

func writeFixture(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
