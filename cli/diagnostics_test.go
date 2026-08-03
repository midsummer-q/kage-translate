package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tamnd/kage/diagnostics"
)

func TestRenderFailureShowsModelFormatDetails(t *testing.T) {
	var out bytes.Buffer
	renderFailure(&out, diagnostics.Failure{
		URL: "https://example.test/Invocation.html", RelPath: "Invocation.html/index.html",
		Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: "json_syntax_error",
		Cause: "unexpected end of JSON input at character 386", ResponseLength: 1247, ResponsePreview: `{"translations":[`,
		Attempts:       []diagnostics.Attempt{{Action: "批次从 20 缩小到 5", Outcome: "仍然失败"}},
		Advice:         []string{"检查 API 服务状态后使用 --retry-failed"},
		DiagnosticPath: `.kage/diagnostics/run-1.json`,
	})
	text := out.String()
	for _, want := range []string{"翻译失败", "大模型响应校验", "json_syntax_error", "1247", "响应预览", "--retry-failed", "run-1.json"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
}

func TestRenderFailureDoesNotExposePrivateDetails(t *testing.T) {
	const secret = "sk-do-not-print"
	var out bytes.Buffer
	renderFailure(&out, diagnostics.Failure{
		Cause: secret, ResponsePreview: secret, DiagnosticPath: `C:\private\.kage\diagnostics\run.json`,
		Internal: &diagnostics.Internal{ResponseBody: secret, Headers: map[string]string{"Authorization": "Bearer " + secret}},
	})
	if got := out.String(); strings.Contains(got, secret) || strings.Contains(got, ".kage") {
		t.Fatalf("unsafe diagnostic output: %q", got)
	}
}
