package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/siteflow"
)

// renderFailure displays the safe, actionable portion of a structured failure.
// It deliberately never dereferences Failure.Internal or prints a private path.
func renderFailure(w io.Writer, failure diagnostics.Failure) {
	stage := failureStageLabel(failure.Stage)
	if stage == "" {
		stage = "处理"
	}
	fmt.Fprintf(w, "翻译失败：%s", stage)
	if value := safeDetail(failure.URL); value != "" {
		fmt.Fprintf(w, "\n  页面：%s", value)
	}
	if value := safeDetail(failure.RelPath); value != "" {
		fmt.Fprintf(w, "\n  本地路径：%s", value)
	}
	if failure.Code != "" {
		fmt.Fprintf(w, "\n  代码：%s", safeDetail(failure.Code))
	}
	if failure.Subcode != "" {
		fmt.Fprintf(w, " / %s", safeDetail(failure.Subcode))
	}
	if value := safeDetail(failure.Message); value != "" {
		fmt.Fprintf(w, "\n  说明：%s", value)
	}
	if value := safeDetail(failure.Cause); value != "" {
		fmt.Fprintf(w, "\n  原因：%s", value)
	}
	if failure.HTTPStatus != 0 {
		fmt.Fprintf(w, "\n  HTTP 状态：%d", failure.HTTPStatus)
	}
	if failure.ResponseLength != 0 {
		fmt.Fprintf(w, "\n  响应长度：%d", failure.ResponseLength)
	}
	if value := safeDetail(diagnostics.Preview(failure.ResponsePreview, 500)); value != "" {
		fmt.Fprintf(w, "\n  响应预览：%s", value)
	}
	for _, attempt := range failure.Attempts {
		fmt.Fprintf(w, "\n  尝试：%s", safeDetail(attempt.Action))
		if value := safeDetail(attempt.Outcome); value != "" {
			fmt.Fprintf(w, "（%s）", value)
		}
		if attempt.Count != 0 {
			fmt.Fprintf(w, " [%d]", attempt.Count)
		}
	}
	for _, advice := range failure.Advice {
		if value := safeDetail(advice); value != "" {
			fmt.Fprintf(w, "\n  建议：%s", value)
		}
	}
	if value := safePublicPath(failure.PublicReportPath); value != "" {
		fmt.Fprintf(w, "\n  公开报告：%s", value)
	}
	if value := safeDiagnosticName(failure.DiagnosticPath); value != "" {
		fmt.Fprintf(w, "\n  诊断文件：%s", value)
	}
	fprintln(w)
}

func renderSiteEvent(w io.Writer, event siteflow.Event) {
	label := siteEventLabel(event.Phase, event.Status)
	if event.Wait > 0 {
		fmt.Fprintf(w, "%s：等待 %s", label, event.Wait.Round(1e9))
	} else {
		fmt.Fprint(w, label)
	}
	if value := safeDetail(event.Message); value != "" {
		fmt.Fprintf(w, "：%s", value)
	}
	if value := safeDetail(event.URL); value != "" {
		fmt.Fprintf(w, "：%s", value)
	}
	if value := safeDetail(event.RelPath); value != "" {
		fmt.Fprintf(w, "：%s", value)
	}
	if event.Total > 0 {
		fmt.Fprintf(w, "（%d/%d）", event.Completed, event.Total)
	}
	fprintln(w)
	if event.Failure != nil {
		renderFailure(w, *event.Failure)
	}
}

func failureStageLabel(stage diagnostics.Stage) string {
	switch stage {
	case diagnostics.StageValidate:
		return "大模型响应校验"
	case diagnostics.StageTranslate:
		return "翻译服务"
	case diagnostics.StageContent:
		return "正文范围"
	case diagnostics.StageProbe, diagnostics.StageDownload, diagnostics.StageRender, diagnostics.StageParse:
		return "网站采集"
	case diagnostics.StageWrite, diagnostics.StageVerify:
		return "输出写入"
	default:
		return ""
	}
}

func siteEventLabel(phase, status string) string {
	switch status {
	case "waiting":
		return "等待采集"
	case "browser_fallback":
		return "浏览器回退"
	case "batch_shrinking":
		return "缩小翻译批次"
	case "current":
		return "跳过已是最新页面"
	case "completed":
		return "完成"
	case "cancelled":
		return "已取消"
	case "failed":
		return "页面失败"
	case "written":
		return "已翻译"
	}
	switch phase {
	case "capture":
		return "采集网站"
	case "translate":
		return "翻译页面"
	case "complete":
		return "完成"
	}
	return "处理中"
}

func safeDetail(value string) string {
	value = diagnostics.Redact(value)
	if strings.Contains(strings.ToLower(strings.ReplaceAll(value, "\\", "/")), "/.kage/") {
		return ""
	}
	return value
}

func safePublicPath(value string) string { return safeDetail(value) }

func safeDiagnosticName(value string) string {
	if value == "" {
		return ""
	}
	return diagnostics.Redact(filepath.Base(value))
}

func fprintln(w io.Writer) { fmt.Fprintln(w) }
