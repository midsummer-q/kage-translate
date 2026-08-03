package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/siteflow"
)

func TestRenderFailureShowsModelFormatDetails(t *testing.T) {
	var out bytes.Buffer
	renderFailure(&out, diagnostics.Failure{
		URL: "https://example.test/Invocation.html", RelPath: "Invocation.html/index.html",
		Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: "json_syntax_error",
		Cause: "unexpected end of JSON input at character 386", ResponseLength: 1247, ResponsePreview: `{"translations":[`,
		Attempts: []diagnostics.Attempt{{Action: "批次从 20 缩小到 5", Outcome: "仍然失败"}},
		Advice:   []string{"检查 API 服务状态后使用 --retry-failed"}, PublicReportPath: `reports/errors/run-1.json`,
	})
	text := out.String()
	for _, want := range []string{"翻译失败", "大模型响应校验", "json_syntax_error", "1247", "响应预览", "--retry-failed", "reports/errors/run-1.json"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
}

func TestRenderFailureStrictTerminalBoundary(t *testing.T) {
	const secret = "sk-do-not-print"
	private := `C:\private\.kage\diagnostics\body.json`
	var out bytes.Buffer
	renderFailure(&out, diagnostics.Failure{
		URL:     `https://user:` + secret + `@example.test/private?_kage=` + secret + `#` + secret,
		RelPath: private, Code: private, Subcode: private, Message: private, Cause: private,
		ResponsePreview: `RAW BODY ` + secret, DiagnosticPath: private, PublicReportPath: `C:\reports\errors\escape.json`,
		Attempts: []diagnostics.Attempt{{Action: private, Outcome: secret}}, Advice: []string{private, secret},
		Internal: &diagnostics.Internal{ResponseBody: `RAW BODY ` + secret, Headers: map[string]string{"Authorization": "Bearer " + secret}},
	})
	var event bytes.Buffer
	renderSiteEvent(&event, siteflow.Event{Message: private, URL: `https://example.test/a?token=` + secret, RelPath: private, Failure: &diagnostics.Failure{Cause: `RAW BODY ` + secret, DiagnosticPath: `x/_KAGE`}})
	got := out.String() + event.String()
	for _, forbidden := range []string{secret, "RAW BODY", ".kage", "_kage", `C:\private`, `C:\reports`} {
		if strings.Contains(strings.ToLower(got), strings.ToLower(forbidden)) {
			t.Fatalf("unsafe diagnostic output contains %q: %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "https://example.test/a") || strings.Contains(got, "?token") || strings.Contains(got, "#") {
		t.Fatalf("unsafe diagnostic output: %q", got)
	}
}

func TestRenderFailureAcceptsOnlyPublicReportPath(t *testing.T) {
	for _, path := range []string{"/reports/errors/x.json", `C:\reports\errors\x.json`, "reports/errors/../x.json", "reports/other/x.json", "reports/errors/ok.json"} {
		var out bytes.Buffer
		renderFailure(&out, diagnostics.Failure{PublicReportPath: path})
		got := out.String()
		if path == "reports/errors/ok.json" {
			if !strings.Contains(got, path) {
				t.Fatalf("safe report missing: %q", got)
			}
		} else if strings.Contains(got, path) {
			t.Fatalf("unsafe report rendered: %q", got)
		}
	}
}

func TestTerminalDiagnosticsRejectPathBypassesAndBoundOutput(t *testing.T) {
	for _, value := range []string{`C:/private/file`, `x C:\\private\\file`, `prefix \\server\\share`, `prefix /home/user/file`, `a/../b`, "line\x00control", strings.Repeat("a", 80)} {
		var out bytes.Buffer
		renderFailure(&out, diagnostics.Failure{Message: value, Cause: value, Advice: []string{value}})
		if strings.Contains(out.String(), value) {
			t.Fatalf("leaked %q in %q", value, out.String())
		}
	}
	var out bytes.Buffer
	attempts, advice := make([]diagnostics.Attempt, 100), make([]string, 100)
	for i := range attempts {
		attempts[i] = diagnostics.Attempt{Action: "retry", Outcome: "failed", Count: i + 1}
		advice[i] = "retry safely"
	}
	renderFailure(&out, diagnostics.Failure{Message: "useful message", Attempts: attempts, Advice: advice})
	if len([]rune(out.String())) > maxTerminalRunes || !strings.Contains(out.String(), "useful message") || !strings.Contains(out.String(), "retry=failed(1)") {
		t.Fatalf("bounded output=%q", out.String())
	}
}

func TestTerminalDiagnosticsSuppressesLongSecretLikeCodesAndAttempts(t *testing.T) {
	sentinel := strings.Repeat("a", 80)
	var out bytes.Buffer
	renderFailure(&out, diagnostics.Failure{Code: sentinel, Subcode: sentinel, Attempts: []diagnostics.Attempt{{Action: sentinel, Outcome: sentinel}}, Message: "useful message"})
	if strings.Contains(out.String(), sentinel) || !strings.Contains(out.String(), "useful message") {
		t.Fatalf("terminal=%q", out.String())
	}
}
