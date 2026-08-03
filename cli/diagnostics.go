package cli

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"

	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/siteflow"
)

const (
	maxTerminalValue = 240
	maxTerminalItems = 8
	maxTerminalRunes = 1200
)

func renderFailure(w io.Writer, failure diagnostics.Failure) {
	var rendered strings.Builder
	renderFailureText(&rendered, failure)
	value := []rune(rendered.String())
	if len(value) > maxTerminalRunes {
		value = append(value[:maxTerminalRunes-1], '…')
	}
	_, _ = io.WriteString(w, string(value))
}

func renderFailureText(w io.Writer, failure diagnostics.Failure) {
	stage := failureStageLabel(failure.Stage)
	if stage == "" {
		stage = "处理"
	}
	fmt.Fprintf(w, "翻译失败：%s", stage)
	if value := safeURL(failure.URL); value != "" {
		fmt.Fprintf(w, "\n  页面：%s", value)
	}
	if value := safeRelativePath(failure.RelPath); value != "" {
		fmt.Fprintf(w, "\n  本地路径：%s", value)
	}
	if code := safeCode(failure.Code); code != "" {
		fmt.Fprintf(w, "\n  代码：%s", code)
		if subcode := safeCode(failure.Subcode); subcode != "" {
			fmt.Fprintf(w, " / %s", subcode)
		}
	}
	if failure.Cause != "" || failure.Message != "" {
		if value := safeTerminalDetail(failure.Message); value != "" {
			fmt.Fprintf(w, "\n  信息：%s", value)
		}
		if value := safeTerminalDetail(failure.Cause); value != "" {
			fmt.Fprintf(w, "\n  原因：%s", value)
		}
	}
	if failure.HTTPStatus > 0 {
		fmt.Fprintf(w, "\n  HTTP 状态：%d", failure.HTTPStatus)
	}
	if failure.ResponseLength > 0 {
		fmt.Fprintf(w, "\n  响应长度：%d", failure.ResponseLength)
	}
	if failure.ResponsePreview != "" {
		fmt.Fprintf(w, "\n  响应预览：%s（%d 字符）", structuralPreview(failure.ResponsePreview), len([]rune(diagnostics.Redact(failure.ResponsePreview))))
	}
	if len(failure.Attempts) > 0 {
		fmt.Fprint(w, "\n  尝试：")
		for _, attempt := range failure.Attempts[:min(len(failure.Attempts), maxTerminalItems)] {
			action, outcome := safeCode(attempt.Action), safeCode(attempt.Outcome)
			if action == "" || outcome == "" {
				continue
			}
			fmt.Fprintf(w, " %s=%s(%d)", action, outcome, attempt.Count)
		}
	}
	fmt.Fprint(w, "\n  影响：该页面未发布；其他成功页面保持可用")
	if advice := safeAdvice(failure.Advice); len(advice) > 0 {
		fmt.Fprintf(w, "\n  建议：%s", strings.Join(advice, "；"))
	}
	if value := safePublicReportPath(failure.PublicReportPath); value != "" {
		fmt.Fprintf(w, "\n  公开报告：%s", value)
	}
	fmt.Fprintln(w)
}

func safeTerminalDetail(value string) string {
	value = diagnostics.Redact(value)
	if value == "" || unsafeTerminalText(value) {
		return ""
	}
	return boundedTerminalText(value)
}

func safeAdvice(values []string) []string {
	result := make([]string, 0, min(len(values), maxTerminalItems))
	for _, value := range values[:min(len(values), maxTerminalItems)] {
		if safe := safeTerminalDetail(value); safe != "" {
			result = append(result, safe)
		}
	}
	return result
}

func structuralPreview(value string) string {
	value = strings.TrimSpace(diagnostics.Redact(value))
	if unsafeTerminalText(value) {
		return "已省略"
	}
	if strings.HasPrefix(value, "{") || strings.HasPrefix(value, "[") {
		return "JSON 结构"
	}
	return "文本结构"
}

func unsafeTerminalText(value string) bool {
	lower := strings.ToLower(value)
	if hasPrivateComponent(value) || strings.Contains(value, `:/`) || strings.Contains(value, `:\`) || strings.Contains(value, `\\`) || strings.HasPrefix(value, "/") || strings.Contains(lower, "/home/") || strings.Contains(lower, "/users/") || strings.Contains(lower, "/tmp/") || strings.Contains(lower, "/var/") || strings.Contains(lower, "raw body") {
		return true
	}
	for _, component := range strings.FieldsFunc(value, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return true
		}
	}
	for index, character := range value {
		if character == '/' && (index == 0 || strings.ContainsRune(" \t\r\n\"'(<[=", rune(value[index-1]))) {
			return true
		}
	}
	run := 0
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return true
		}
		if unicode.IsLetter(character) || unicode.IsDigit(character) || character == '_' || character == '-' {
			run++
			if run > 48 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

func renderSiteEvent(w io.Writer, event siteflow.Event) {
	label := siteEventLabel(event.Phase, event.Status)
	if event.Wait > 0 {
		fmt.Fprintf(w, "%s：等待 %s", label, event.Wait.Round(1e9))
	} else {
		fmt.Fprint(w, label)
	}
	if value := safeURL(event.URL); value != "" {
		fmt.Fprintf(w, "：%s", value)
	}
	if value := safeRelativePath(event.RelPath); value != "" {
		fmt.Fprintf(w, "：%s", value)
	}
	if event.Total > 0 {
		fmt.Fprintf(w, "（%d/%d）", event.Completed, event.Total)
	}
	fmt.Fprintln(w)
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

func safeURL(value string) string {
	parsed, err := url.Parse(diagnostics.Redact(value))
	if err != nil || parsed == nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	return boundedTerminalText(parsed.Scheme + "://" + parsed.Host + parsed.EscapedPath())
}

func safeRelativePath(value string) string {
	value = strings.ReplaceAll(diagnostics.Redact(value), "\\", "/")
	if value == "" || strings.HasPrefix(value, "/") || strings.Contains(value, ":") || strings.Contains(value, "//") || hasPrivateComponent(value) {
		return ""
	}
	for _, component := range strings.Split(value, "/") {
		if component == "" || component == "." || component == ".." {
			return ""
		}
	}
	return boundedTerminalText(value)
}

func safeCode(value string) string {
	value = diagnostics.Redact(value)
	if value == "" || len(value) > maxTerminalValue || unsafeTerminalText(value) {
		return ""
	}
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return ""
		}
	}
	return value
}

func safePublicReportPath(value string) string {
	return diagnostics.PublicReportReference(value)
}

func hasPrivateComponent(value string) bool {
	for _, component := range strings.FieldsFunc(strings.ReplaceAll(value, "\\", "/"), func(r rune) bool { return r == '/' }) {
		if strings.EqualFold(component, ".kage") || strings.EqualFold(component, "_kage") {
			return true
		}
	}
	return false
}

func boundedTerminalText(value string) string {
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, value)
	if len([]rune(value)) > maxTerminalValue {
		return string([]rune(value)[:maxTerminalValue]) + "…"
	}
	return value
}

func hasRetryFailedAdvice(advice []string) bool {
	for _, value := range advice {
		if strings.Contains(diagnostics.Redact(value), "--retry-failed") {
			return true
		}
	}
	return false
}

func safeConfiguredOutput(value string) string {
	if value == "" || unsafeTerminalText(value) {
		return ""
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	parts := strings.FieldsFunc(strings.ReplaceAll(value, "\\", "/"), func(r rune) bool { return r == '/' })
	for _, part := range parts {
		if part == "." || part == ".." {
			return ""
		}
	}
	return boundedTerminalText(diagnostics.Redact(value))
}
