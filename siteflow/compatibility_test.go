package siteflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tamnd/kage/pack"
	"github.com/tamnd/kage/zim"
)

func TestPublicWorkflowCompatibilityWithPack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><link rel="stylesheet" href="/assets/site.css"></head><body><main><h1>Hello</h1><p>This static page contains enough source prose to make the automatic workflow choose the HTTP capture.</p></main></body></html>`))
		case "/assets/site.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte("body { color: black; }"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := DefaultConfig(server.URL, filepath.Join(t.TempDir(), "public-zh"))
	cfg.HTTPClient = server.Client()
	if _, err := Run(context.Background(), cfg, &workflowProvider{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.OutDir, ".kage", "diagnostics", "provider-response.json"), []byte(`{"raw":"full provider response"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(cfg.OutDir, "_kage", "translate", "cache", "stale-secret.json")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte(`{"secret":"stale private state"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), cfg, &workflowProvider{}, nil); err == nil {
		t.Fatal("republish accepted stale public translator state")
	}
	if _, err := os.Lstat(stale); err != nil {
		t.Fatalf("fail-closed state changed unexpectedly: %v", err)
	}

	archive := filepath.Join(t.TempDir(), "public-zh.zim")
	if _, _, err := pack.BuildZIM(cfg.OutDir, pack.ZIMOptions{Out: archive, NoCompress: true, Date: "2026-08-03"}); err != nil {
		t.Fatal(err)
	}
	reader, err := zim.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	page, err := reader.Get(zim.NamespaceContent, "index.html")
	if err != nil || !strings.Contains(string(page.Data), "中文") {
		t.Fatalf("translated public page = %q, err=%v", page.Data, err)
	}
	seed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	assetPath := "_kage/" + seed.Hostname() + "/assets/site.css"
	if _, err := reader.Get(zim.NamespaceContent, assetPath); err != nil {
		t.Fatalf("public asset was not packed: %v", err)
	}
	for _, private := range []string{
		".kage/diagnostics/provider-response.json",
		".kage/source/",
		".kage/translated/_kage/translate/cache/",
		"_kage/translate/cache/stale-secret.json",
	} {
		if _, err := reader.Get(zim.NamespaceContent, private); err == nil {
			t.Fatalf("private workflow entry %q was packed", private)
		}
	}
}
