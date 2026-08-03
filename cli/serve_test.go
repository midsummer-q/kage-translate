package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPublicMirrorHandlerServesPublicFilesAndRejectsPrivateKage(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"index.html":                          "public page",
		"_kage/example.test/style.css":        "body { color: black; }",
		"_kage/translate/cache/stale.json":    `{"secret":"stale"}`,
		".kage/diagnostics/example.json":      `{"raw":"private"}`,
		".KAGE/diagnostics/case-variant.json": `{"raw":"private"}`,
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	server := httptest.NewServer(publicMirrorHandler(http.Dir(root)))
	defer server.Close()
	for _, request := range []struct {
		path string
		want int
	}{
		{"/index.html", http.StatusOK},
		{"/_kage/example.test/style.css", http.StatusOK},
		{"/_kage/translate/cache/stale.json", http.StatusNotFound},
		{"/_KAGE/TRANSLATE/cache/stale.json", http.StatusNotFound},
		{"/.kage/diagnostics/example.json", http.StatusNotFound},
		{"/.KAGE/diagnostics/case-variant.json", http.StatusNotFound},
		{"/%2ekage/diagnostics/example.json", http.StatusNotFound},
		{`/_kage\translate\cache\stale.json`, http.StatusNotFound},
		{"/public/../.kage/diagnostics/example.json", http.StatusNotFound},
	} {
		response, err := http.Get(server.URL + request.path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != request.want {
			t.Errorf("GET %s = %d, want %d", request.path, response.StatusCode, request.want)
		}
	}
	if err := os.Symlink(filepath.Join(root, ".kage"), filepath.Join(root, "private-alias")); err == nil {
		response, err := http.Get(server.URL + "/private-alias/diagnostics/example.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("GET private symlink alias = %d, want 404", response.StatusCode)
		}
	} else {
		t.Logf("symlink alias check skipped: %v", err)
	}
}
