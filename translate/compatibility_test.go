package translate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tamnd/kage/pack"
	"github.com/tamnd/kage/zim"
)

func TestTranslatedMirrorCompatibilityWithServeAndPack(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	out := filepath.Join(root, "translated")
	writeTestFile(t, filepath.Join(source, "index.html"),
		`<!doctype html><html><head><title>Shared title</title></head><body><main><p>Repeated prose.</p><pre>code();</pre></main></body></html>`)
	writeTestFile(t, filepath.Join(source, "assets", "site.css"), `body { color: black; }`)
	cfg := DefaultConfig(source)
	cfg.OutDir = out
	cfg.Workers = 1
	cfg.Selector = "main"
	if _, err := Run(context.Background(), cfg, &fakeProvider{}, nil); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.FileServer(http.Dir(out)))
	defer server.Close()
	servedPage := fetchCompatibilityFile(t, server.URL+"/index.html")
	servedAsset := fetchCompatibilityFile(t, server.URL+"/assets/site.css")
	if !strings.Contains(servedPage, "重复内容") || !strings.Contains(servedPage, "code();") {
		t.Fatalf("served translated page is invalid: %s", servedPage)
	}
	if servedAsset != `body { color: black; }` {
		t.Fatalf("served asset changed: %q", servedAsset)
	}

	archivePath := filepath.Join(root, "translated.zim")
	if _, _, err := pack.BuildZIM(out, pack.ZIMOptions{
		Out: archivePath, NoCompress: true, Title: "Translated", Language: "zho", Date: "2026-08-03", Version: "test",
	}); err != nil {
		t.Fatal(err)
	}
	reader, err := zim.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	packedPage, err := reader.Get(zim.NamespaceContent, "index.html")
	if err != nil || !strings.Contains(string(packedPage.Data), "重复内容") || !strings.Contains(string(packedPage.Data), "code();") {
		t.Fatalf("packed translated page = %q, err %v", packedPage.Data, err)
	}
	packedAsset, err := reader.Get(zim.NamespaceContent, "assets/site.css")
	if err != nil || string(packedAsset.Data) != servedAsset {
		t.Fatalf("packed asset = %q, err %v", packedAsset.Data, err)
	}
	if sourceAsset, err := os.ReadFile(filepath.Join(source, "assets", "site.css")); err != nil || string(sourceAsset) != servedAsset {
		t.Fatalf("source asset changed: %q, err %v", sourceAsset, err)
	}
}

func fetchCompatibilityFile(t *testing.T, url string) string {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s returned %s: %s", url, response.Status, data)
	}
	return string(data)
}
