package clone

import (
	"path/filepath"
	"testing"
)

func TestFrontierOfferDedups(t *testing.T) {
	f := newFrontier()
	if !f.offer("a", pendingPage{URL: "https://example.com/a"}) {
		t.Fatal("first offer of a should be new")
	}
	if f.offer("a", pendingPage{URL: "https://example.com/a"}) {
		t.Fatal("second offer of a should be a duplicate")
	}
	if !f.offer("b", pendingPage{URL: "https://example.com/b"}) {
		t.Fatal("first offer of b should be new")
	}
}

func TestFrontierVisited(t *testing.T) {
	f := newFrontier()
	if f.isVisited("x") {
		t.Fatal("x should not be visited yet")
	}
	f.markVisited("x")
	if !f.isVisited("x") {
		t.Fatal("x should be visited after markVisited")
	}
	if f.visitedCount() != 1 {
		t.Fatalf("visitedCount = %d, want 1", f.visitedCount())
	}
}

func TestFrontierSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "state.json")

	f := newFrontier()
	f.markVisited("https://example.com/")
	f.markVisited("https://example.com/about")
	if !f.offer("pending", pendingPage{URL: "https://example.com/pending", Depth: 2}) {
		t.Fatal("pending page should be new")
	}
	if err := f.save(path); err != nil {
		t.Fatalf("save: %v", err)
	}

	g := newFrontier()
	pending, err := g.load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if g.visitedCount() != 2 {
		t.Fatalf("loaded visitedCount = %d, want 2", g.visitedCount())
	}
	if !g.isVisited("https://example.com/about") {
		t.Fatal("about should be visited after load")
	}
	// A loaded visited URL is also seen, so it is not re-offered.
	if g.offer("https://example.com/about", pendingPage{URL: "https://example.com/about"}) {
		t.Fatal("a loaded URL should not be offered again")
	}
	if len(pending) != 1 || pending[0].URL != "https://example.com/pending" || pending[0].Depth != 2 {
		t.Fatalf("loaded pending = %#v, want pending page at depth 2", pending)
	}
}

func TestFrontierLoadMissingIsNotError(t *testing.T) {
	f := newFrontier()
	if _, err := f.load(filepath.Join(t.TempDir(), "nope.json")); err != nil {
		t.Fatalf("loading a missing file should be a no-op, got %v", err)
	}
}
