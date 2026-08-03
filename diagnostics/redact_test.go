package diagnostics

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactRemovesCredentialsEverywhere(t *testing.T) {
	input := "Authorization: Bearer sk-secret Cookie: sid=abc " +
		"https://example.test/?api_key=sk-secret&x=1 proxy_password=hunter2"
	got := Redact(input)
	for _, forbidden := range []string{"sk-secret", "sid=abc", "hunter2"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("redaction leaked %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %q", got)
	}
}

func TestRedactRemovesURLCredentialsAndSecretLookingQueryValues(t *testing.T) {
	got := Redact("proxy=http://alice:pa55@example.test:8080/a?token=abc123&normal=ok")
	for _, forbidden := range []string{"alice", "pa55", "abc123"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("redaction leaked %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "normal=ok") {
		t.Fatalf("ordinary query value was removed: %q", got)
	}
}

func TestPreviewNormalizesControlsAndBoundsRunes(t *testing.T) {
	got := Preview("第一行\r\n第二行\x00第三行", 8)
	if utf8.RuneCountInString(got) > 9 || strings.ContainsRune(got, '\x00') {
		t.Fatalf("unsafe preview %q", got)
	}
}
