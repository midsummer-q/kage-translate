package diagnostics

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	if !strings.HasPrefix(saved.PublicReportPath, "reports/errors/") || filepath.IsAbs(saved.PublicReportPath) || strings.Contains(saved.PublicReportPath, root) {
		t.Fatalf("public reference = %q", saved.PublicReportPath)
	}
	public, err := os.ReadFile(filepath.Join(store.PublicRoot, filepath.Base(saved.PublicReportPath)))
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

func TestPublicReportReferenceAcceptsOnlySafePublicDescendants(t *testing.T) {
	for _, test := range []struct{ value, want string }{
		{"reports/errors/run-1.json", "reports/errors/run-1.json"},
		{"reports/errors/nested/run-1.json", "reports/errors/nested/run-1.json"},
		{"/reports/errors/x.json", ""}, {`C:\reports\errors\x.json`, ""}, {`\\server\share\x`, ""},
		{"reports/errors//x.json", ""}, {"reports/errors/../x.json", ""}, {"reports/errors/.kage/x.json", ""},
		{"reports/errors/%2e%2e/x.json", ""}, {"reports/errors/_KAGE/x.json", ""}, {"reports/errors/x:y.json", ""},
	} {
		if got := PublicReportReference(test.value); got != test.want {
			t.Errorf("PublicReportReference(%q)=%q want %q", test.value, got, test.want)
		}
	}
}

func TestStorePublicJSONOmitsPrivateDiagnosticPathAndInternalDetail(t *testing.T) {
	root := t.TempDir()
	store := Store{
		PublicRoot:   filepath.Join(root, "reports", "errors"),
		InternalRoot: filepath.Join(root, ".kage", "diagnostics"),
	}
	saved, err := store.Record(Failure{
		RunID: "run", Stage: StageValidate, Code: "invalid", Message: "invalid",
		Internal: &Internal{ResponseBody: `{"private":"detail"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile(filepath.Join(store.PublicRoot, filepath.Base(saved.PublicReportPath)))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{saved.DiagnosticPath, store.InternalRoot, ".kage", `"diagnostic_path"`, `"internal"`} {
		if bytes.Contains(bytes.ToLower(public), bytes.ToLower([]byte(private))) {
			t.Fatalf("public diagnostic leaked %q: %s", private, public)
		}
	}
	internal, err := os.ReadFile(saved.DiagnosticPath)
	if err != nil || !bytes.Contains(internal, []byte("detail")) {
		t.Fatalf("internal=%q err=%v", internal, err)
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
		InternalRoot: filepath.Join(root, ".kage", "diagnostics"),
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

func TestStoreRejectsResponseBodyOutsideKageDiagnostics(t *testing.T) {
	root := t.TempDir()
	publicRoot := filepath.Join(root, "reports", "errors")
	internalRoot := filepath.Join(root, "internal")
	store := Store{PublicRoot: publicRoot, InternalRoot: internalRoot}
	if _, err := store.Record(Failure{
		RunID: "run", Stage: StageValidate, Code: "invalid", Message: "invalid",
		Internal: &Internal{ResponseBody: `{"raw":"full response"}`},
	}); err == nil {
		t.Fatal("Record accepted a response body outside .kage/diagnostics")
	}
	for _, path := range []string{publicRoot, internalRoot} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("Record created a root after rejecting response-body storage")
		}
	}
}

func TestStoreRejectsEqualAndOverlappingRoots(t *testing.T) {
	root := t.TempDir()
	internalRoot := filepath.Join(root, ".kage", "diagnostics")
	for _, roots := range []struct {
		name   string
		public string
	}{
		{name: "equal", public: internalRoot},
		{name: "public ancestor", public: filepath.Dir(internalRoot)},
		{name: "public descendant", public: filepath.Join(internalRoot, "public")},
	} {
		t.Run(roots.name, func(t *testing.T) {
			store := Store{PublicRoot: roots.public, InternalRoot: internalRoot}
			if _, err := store.Record(Failure{RunID: "run", Stage: StageWrite, Code: "failed", Message: "failed"}); err == nil {
				t.Fatal("Record accepted equal or overlapping diagnostic roots")
			}
		})
	}
}

func TestStoreRejectsCaseVariantOverlappingRootsOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path comparison")
	}
	root := t.TempDir()
	internalRoot := filepath.Join(root, ".kage", "diagnostics")
	for _, roots := range []struct {
		name   string
		public string
	}{
		{name: "equal", public: filepath.Join(root, ".KAGE", "DIAGNOSTICS")},
		{name: "public ancestor", public: filepath.Join(root, ".KAGE")},
		{name: "public descendant", public: filepath.Join(root, ".KAGE", "DIAGNOSTICS", "PUBLIC")},
	} {
		t.Run(roots.name, func(t *testing.T) {
			store := Store{PublicRoot: roots.public, InternalRoot: internalRoot}
			if _, err := store.Record(Failure{RunID: "run", Stage: StageWrite, Code: "failed", Message: "failed"}); err == nil {
				t.Fatal("Record accepted case-variant overlapping diagnostic roots")
			}
		})
	}
}

func TestMarshalBoundedCountsTrailingNewline(t *testing.T) {
	exact := strings.Repeat("x", maxPublicRecord-3)
	encoded, err := marshalBounded(exact, maxPublicRecord)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) != maxPublicRecord {
		t.Fatal("exact-limit record has the wrong byte length")
	}
	if _, err := marshalBounded(exact+"x", maxPublicRecord); err == nil {
		t.Fatal("record larger than the byte limit was accepted")
	}
}
