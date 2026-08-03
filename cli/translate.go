package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tamnd/kage/diagnostics"
	core "github.com/tamnd/kage/translate"
)

type translateFlags struct {
	out       string
	target    string
	scope     string
	selector  string
	maxPages  int
	include   []string
	exclude   []string
	glossary  string
	model     string
	batchSize int
	workers   int
}

var (
	translationGetenv = os.Getenv
	runTranslation    = core.Run
)

func newTranslateCmd() *cobra.Command {
	flags := &translateFlags{}
	cmd := &cobra.Command{
		Use:   "translate <镜像目录>",
		Short: "把离线网站镜像翻译成中文或其他语言",
		Long: "translate 读取已有的 Kage 离线镜像，使用 DeepSeek 翻译正文，并生成一个独立的新镜像。\n" +
			"默认译为简体中文，只处理正文；代码、链接、HTML 结构和资源文件保持不变。",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTranslateCommand(cmd, args[0], flags)
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&flags.out, "out", "o", "", "输出目录（默认在源目录名后添加 -zh-CN）")
	fs.StringVar(&flags.target, "to", "zh-CN", "目标语言，例如 zh-CN、ja-JP")
	fs.StringVar(&flags.scope, "scope", "main", "翻译范围：main 仅正文，all 为整个页面")
	fs.StringVar(&flags.selector, "selector", "", "正文区域的 CSS 选择器（高级选项）")
	fs.IntVar(&flags.maxPages, "max-pages", 0, "最多翻译多少页（0 表示不限制）")
	fs.StringSliceVar(&flags.include, "include", nil, "只翻译匹配的相对路径，可重复使用")
	fs.StringSliceVar(&flags.exclude, "exclude", nil, "排除匹配的相对路径，可重复使用")
	fs.StringVar(&flags.glossary, "glossary", "", "JSON 或 YAML 术语表路径")
	fs.StringVar(&flags.model, "model", "deepseek-chat", "DeepSeek 模型名称")
	fs.IntVar(&flags.batchSize, "batch-size", 20, "每次 API 请求最多包含多少个文本片段")
	fs.IntVar(&flags.workers, "workers", 3, "同时处理的页面数")
	return cmd
}

func runTranslateCommand(cmd *cobra.Command, source string, flags *translateFlags) error {
	cfg := core.DefaultConfig(source)
	if strings.TrimSpace(flags.out) != "" {
		cfg.OutDir = flags.out
	}
	cfg.TargetLanguage = flags.target
	cfg.Scope = core.Scope(flags.scope)
	cfg.Selector = flags.selector
	cfg.MaxPages = flags.maxPages
	cfg.Include = append([]string(nil), flags.include...)
	cfg.Exclude = append([]string(nil), flags.exclude...)
	cfg.GlossaryPath = flags.glossary
	cfg.Model = flags.model
	cfg.BatchSize = flags.batchSize
	cfg.Workers = flags.workers
	cfg.FailureSink = &diagnostics.Store{PublicRoot: filepath.Join(cfg.OutDir, "reports", "errors"), InternalRoot: filepath.Join(cfg.OutDir, ".kage", "diagnostics")}
	if err := cfg.Validate(); err != nil {
		return &ExitError{Code: 1, Err: fmt.Errorf("翻译参数无效：%w", err)}
	}
	if err := core.ValidateSelector(cfg.Selector); err != nil {
		return &ExitError{Code: 1, Err: fmt.Errorf("正文选择器无效：%w", err)}
	}
	apiKey := strings.TrimSpace(translationGetenv("DEEPSEEK_API_KEY"))
	if apiKey == "" {
		return &ExitError{Code: 1, Err: errors.New("未设置 DEEPSEEK_API_KEY 环境变量")}
	}
	provider, err := core.NewDeepSeekProvider(core.DeepSeekOptions{
		APIKey: apiKey, Model: cfg.Model, Endpoint: core.DeepSeekEndpoint,
	})
	if err != nil {
		return &ExitError{Code: 1, Err: err}
	}
	emit := func(event core.Event) {
		label := "处理中"
		switch event.Stage {
		case "written":
			label = "已完成"
		case "current":
			label = "已是最新"
		case "failed":
			label = "失败"
		case "cancelled":
			label = "已取消"
		}
		if relPath := safeRelativePath(event.RelPath); relPath != "" {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s %s（%d/%d） 缓存命中 %d  API 请求 %d  失败 %d\n", label, relPath, event.Completed, event.Total, event.CacheHits, event.APIRequests, event.Failed)
		} else {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s（%d/%d） 缓存命中 %d  API 请求 %d  失败 %d\n", label, event.Completed, event.Total, event.CacheHits, event.APIRequests, event.Failed)
		}
	}
	result, runErr := runTranslation(cmd.Context(), cfg, provider, emit)
	printTranslateSummary(cmd, cfg.OutDir, result.Report)
	if errors.Is(runErr, context.Canceled) {
		return &ExitError{Code: 130, Err: errors.New("翻译已中断，断点状态已经保存")}
	}
	if runErr != nil {
		return &ExitError{Code: 1, Err: errors.New("翻译失败；请查看公开报告了解详情")}
	}
	if len(result.Report.Failed) > 0 {
		for _, failure := range result.Report.Failures {
			renderFailure(cmd.ErrOrStderr(), failure.Detail)
		}
		return &ExitError{Code: 2, Err: fmt.Errorf("有 %d 个页面翻译失败", len(result.Report.Failed))}
	}
	return nil
}

func printTranslateSummary(cmd *cobra.Command, configuredOut string, report core.Report) {
	if output := safeConfiguredOutput(configuredOut); output != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "输出目录：%s\n", output)
	} else if configuredOut != "" {
		fmt.Fprintln(cmd.OutOrStdout(), "输出目录：已配置（已省略）")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "成功：%d  失败：%d  缓存命中：%d  API 请求：%d\n",
		len(report.Succeeded), len(report.Failed), report.CacheHits, report.APIRequests)
}
