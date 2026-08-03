package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/siteflow"
	"github.com/tamnd/kage/translate"
	"github.com/tamnd/kage/urlx"
)

type translateSiteFlags struct {
	out, target, model, glossary, scopePrefix, selector string
	retryFailed                                         bool
	maxPages, workers, batchSize, browserPages          int
	crawlDelay                                          time.Duration
}

var runSiteFlow = siteflow.Run

func newTranslateSiteCmd() *cobra.Command {
	flags := &translateSiteFlags{}
	cmd := &cobra.Command{Use: "translate-site <网址>", Short: "采集网站并翻译为独立的中文静态站点", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runTranslateSiteCommand(cmd, args[0], flags) }}
	fs := cmd.Flags()
	fs.StringVarP(&flags.out, "out", "o", "", "公开输出目录（默认 <host>-zh-CN）")
	fs.StringVar(&flags.target, "to", "zh-CN", "目标语言")
	fs.StringVar(&flags.model, "model", "deepseek-chat", "DeepSeek 模型名称")
	fs.StringVar(&flags.glossary, "glossary", "", "JSON 或 YAML 术语表路径")
	fs.BoolVar(&flags.retryFailed, "retry-failed", false, "仅重试上次失败的页面")
	fs.StringVar(&flags.scopePrefix, "scope-prefix", "", "高级：采集路径前缀")
	fs.IntVar(&flags.maxPages, "max-pages", 0, "高级：最多页面数（0 表示不限制）")
	fs.StringVar(&flags.selector, "selector", "", "高级：正文 CSS 选择器")
	fs.IntVar(&flags.workers, "workers", 0, "高级：并发页面数")
	fs.IntVar(&flags.batchSize, "batch-size", 0, "高级：每批文本数")
	fs.IntVar(&flags.browserPages, "browser-pages", 0, "高级：浏览器页面池大小")
	fs.DurationVar(&flags.crawlDelay, "crawl-delay", 0, "高级：页面间延迟")
	return cmd
}

func runTranslateSiteCommand(cmd *cobra.Command, rawURL string, flags *translateSiteFlags) error {
	parsed, parseErr := url.ParseRequestURI(rawURL)
	if parseErr != nil || parsed == nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return siteExit(1, errors.New("网站地址无效：必须是带 http 或 https 的完整网址"))
	}
	seed, err := urlx.ParseSeed(rawURL)
	if err != nil {
		return siteExit(1, fmt.Errorf("网站地址无效：%w", err))
	}
	out := strings.TrimSpace(flags.out)
	if out == "" {
		out = defaultSiteOut(seed.String())
	}
	cfg := siteflow.DefaultConfig(seed.String(), out)
	cfg.TargetLanguage, cfg.Model, cfg.GlossaryPath, cfg.RetryFailed = flags.target, flags.model, flags.glossary, flags.retryFailed
	cfg.Overrides = siteOverrides(cmd, flags)
	if err := validateSiteConfig(cfg); err != nil {
		return siteExit(1, fmt.Errorf("翻译参数无效：%w", err))
	}
	apiKey := strings.TrimSpace(translationGetenv("DEEPSEEK_API_KEY"))
	if apiKey == "" {
		return siteExit(1, errors.New("未设置 DEEPSEEK_API_KEY 环境变量"))
	}
	provider, err := translate.NewDeepSeekProvider(translate.DeepSeekOptions{APIKey: apiKey, Model: cfg.Model, Endpoint: translate.DeepSeekEndpoint})
	if err != nil {
		return siteExit(1, err)
	}
	summary, runErr := runSiteFlow(cmd.Context(), cfg, provider, func(event siteflow.Event) { renderSiteEvent(cmd.ErrOrStderr(), event) })
	printSiteSummary(cmd, cfg.OutDir, summary)
	for _, failure := range summary.Failures {
		renderFailure(cmd.ErrOrStderr(), failure)
	}
	if errors.Is(runErr, context.Canceled) || summary.Cancelled {
		return siteExit(130, errors.New("翻译已中断，断点状态已经保存"))
	}
	if runErr != nil {
		return &ExitError{Code: 1, Err: errors.New("网站翻译失败；请查看公开报告了解详情")}
	}
	if len(summary.Failures) > 0 || len(summary.Translation.Failed) > 0 || summary.Clone.Failed > 0 {
		return siteExit(2, fmt.Errorf("有 %d 个页面未完成", siteFailedCount(summary)))
	}
	return nil
}

func siteOverrides(cmd *cobra.Command, flags *translateSiteFlags) siteflow.Overrides {
	changed := cmd.Flags().Changed
	return siteflow.Overrides{ScopePrefixSet: changed("scope-prefix"), ScopePrefix: flags.scopePrefix, MaxPagesSet: changed("max-pages"), MaxPages: flags.maxPages,
		SelectorSet: changed("selector"), Selector: flags.selector, WorkersSet: changed("workers"), Workers: flags.workers,
		BatchSizeSet: changed("batch-size"), BatchSize: flags.batchSize, BrowserPagesSet: changed("browser-pages"), BrowserPages: flags.browserPages,
		CrawlDelaySet: changed("crawl-delay"), CrawlDelay: flags.crawlDelay}
}

func validateSiteConfig(cfg siteflow.Config) error {
	if _, err := siteflow.ResolveLayout(cfg); err != nil {
		return err
	}
	if cfg.Overrides.MaxPagesSet && cfg.Overrides.MaxPages < 0 {
		return errors.New("--max-pages 必须 >= 0")
	}
	if cfg.Overrides.WorkersSet && cfg.Overrides.Workers <= 0 {
		return errors.New("--workers 必须 > 0")
	}
	if cfg.Overrides.BatchSizeSet && cfg.Overrides.BatchSize <= 0 {
		return errors.New("--batch-size 必须 > 0")
	}
	if cfg.Overrides.BrowserPagesSet && cfg.Overrides.BrowserPages <= 0 {
		return errors.New("--browser-pages 必须 > 0")
	}
	if cfg.Overrides.CrawlDelaySet && cfg.Overrides.CrawlDelay < 0 {
		return errors.New("--crawl-delay 必须 >= 0")
	}
	if err := translate.ValidateSelector(cfg.Overrides.Selector); err != nil {
		return fmt.Errorf("正文选择器无效：%w", err)
	}
	return nil
}

func defaultSiteOut(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return "-zh-CN"
	}
	return parsed.Hostname() + "-zh-CN"
}
func siteExit(code int, err error) error {
	message := diagnostics.Redact(err.Error())
	if hasPrivateComponent(message) {
		message = "命令执行失败；请查看公开报告了解详情"
	}
	return &ExitError{Code: code, Err: errors.New(message)}
}
func siteFailedCount(summary siteflow.Summary) int {
	unique := make(map[string]struct{}, len(summary.Translation.Failed))
	for _, relPath := range summary.Translation.Failed {
		unique[relPath] = struct{}{}
	}
	return summary.Clone.Failed + len(unique)
}
func printSiteSummary(cmd *cobra.Command, publicOut string, summary siteflow.Summary) {
	if output := safeConfiguredOutput(publicOut); output != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "输出目录：%s\n", output)
	} else if publicOut != "" {
		fmt.Fprintln(cmd.OutOrStdout(), "输出目录：已配置（已省略）")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "采集页面：%d  资源：%d  跳过：%d  失败：%d\n", summary.Clone.Pages, summary.Clone.Assets, summary.Clone.Skipped, summary.Clone.Failed)
	fmt.Fprintf(cmd.OutOrStdout(), "翻译页面：%d  成功：%d  失败：%d  缓存命中：%d  API 请求：%d\n", len(summary.Translation.Selected), len(summary.Translation.Succeeded), len(summary.Translation.Failed), summary.Translation.CacheHits, summary.Translation.APIRequests)
}
