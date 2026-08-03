package diagnostics

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreWritesPublicAndInternalDiagnosticsWithoutSecrets(t *testing.T) {
	root := t.TempDir()
	store := Store{
		PublicRoot:   filepath.Join(root, "reports", "errors"),
		InternalRoot: filepath.Join(root, ".kage", "diagnostics"),
		Now:          func() time.Time { return time.Date(2026, 8, 3, 14, 30, 22, 0, time.UTC) },
	}
	saved, err := store.Record(Failure{
		RunID: "run-1", Stage: StageValidate, Code: "model_response_format_invalid",
		Message: "invalid response sk-secret", ResponsePreview: "sk-secret",
		Internal: &Internal{ResponseBody: `{"key":"sk-secret","raw":"full"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile(saved.PublicReportPath)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := os.ReadFile(saved.DiagnosticPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(public, []byte("full")) {
		t.Fatal("public report contains full response")
	}
	if bytes.Contains(public, []byte("sk-secret")) || bytes.Contains(internal, []byte("sk-secret")) {
		t.Fatal("diagnostic file leaked credential")
	}
	if !bytes.Contains(internal, []byte(`"raw": "full"`)) {
		t.Fatal(string(internal))
	}
}

func TestStoreRejectsSymlinkedDiagnosticRoot(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	store := Store{PublicRoot: link, InternalRoot: filepath.Join(root, "internal")}
	if _, err := store.Record(Failure{RunID: "run", Stage: StageWrite, Code: "write_failed", Message: "failed"}); err == nil {
		t.Fatal("Record succeeded with symlinked root")
	}
}

func TestStoreDoesNotWriteInternalRecordWhenPublicRootIsRejected(t *testing.T) {
	root := t.TempDir()
	publicFile := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(publicFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	internalRoot := filepath.Join(root, "internal")
	store := Store{PublicRoot: publicFile, InternalRoot: internalRoot}
	if _, err := store.Record(Failure{RunID: "run", Stage: StageWrite, Code: "failed", Message: "failed"}); err == nil {
		t.Fatal("Record succeeded with a non-directory public root")
	}
	entries, err := os.ReadDir(internalRoot)
	if err == nil && len(entries) != 0 {
		t.Fatal("internal diagnostic was written after public-root validation failed")
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestStoreRejectsCredentialBearingRootsBeforeAnyWrite(t *testing.T) {
	root := t.TempDir()
	publicRoot := filepath.Join(root, "api_key=sk-root-secret")
	internalRoot := filepath.Join(root, "internal")
	store := Store{PublicRoot: publicRoot, InternalRoot: internalRoot}
	if _, err := store.Record(Failure{RunID: "run", Stage: StageWrite, Code: "failed", Message: "failed"}); err == nil {
		t.Fatal("Record accepted a credential-bearing root")
	}
	if _, err := os.Stat(publicRoot); !os.IsNotExist(err) {
		t.Fatal("credential-bearing root was written")
	}
	if _, err := os.Stat(internalRoot); !os.IsNotExist(err) {
		t.Fatal("internal root was written before credential-root rejection")
	}
}

func TestStoreRedactsStructuredResponseAndSensitiveHeaders(t *testing.T) {
	root := t.TempDir()
	store := Store{
		PublicRoot:   filepath.Join(root, "public"),
		InternalRoot: filepath.Join(root, "internal"),
	}
	saved, err := store.Record(Failure{
		RunID: "run", Stage: StageValidate, Code: "invalid", Message: "invalid",
		Internal: &Internal{
			Headers: map[string]string{
				"Authorization": "Bearer sk-header-secret",
				"Cookie":        "sid=cookie-secret",
				"X-Request-ID":  "safe-value",
			},
			ResponseBody: `{"apiKey":"sk-response-secret","nested":{"token":"token-secret"},"note":"safe"}`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	internal, err := os.ReadFile(saved.DiagnosticPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range [][]byte{
		[]byte("sk-header-secret"), []byte("cookie-secret"), []byte("sk-response-secret"), []byte("token-secret"),
	} {
		if bytes.Contains(internal, forbidden) {
			t.Fatal("internal diagnostic leaked a credential")
		}
	}
	if !bytes.Contains(internal, []byte("safe-value")) || !bytes.Contains(internal, []byte("safe")) {
		t.Fatal("internal diagnostic lost non-sensitive context")
	}
}
