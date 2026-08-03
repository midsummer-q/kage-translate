package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/tamnd/kage/diagnostics"
	"github.com/tamnd/kage/siteflow"
	"github.com/tamnd/kage/translate"
)

func TestTranslateSiteCommandFlagSurfaceAndDefaults(t *testing.T) {
	cmd := newTranslateSiteCmd()
	wants := map[string]string{"out": "", "to": "zh-CN", "model": "deepseek-chat", "glossary": "", "retry-failed": "false", "scope-prefix": "", "max-pages": "0", "selector": "", "workers": "0", "batch-size": "0", "browser-pages": "0", "crawl-delay": "0s"}
	for name, def := range wants {
		flag := cmd.Flags().Lookup(name)
		if flag == nil || flag.DefValue != def {
			t.Fatalf("--%s = %#v, want default %q", name, flag, def)
		}
	}
	if cmd.Flags().Lookup("out").Shorthand != "o" {
		t.Fatal("--out shorthand missing")
	}
	if got := defaultSiteOut("https://docs.example.test/guide/"); got != "docs.example.test-zh-CN" {
		t.Fatalf("default output = %q", got)
	}
	if command, _, err := newRoot().Find([]string{"translate-site"}); err != nil || command == nil {
		t.Fatalf("registration: %v", err)
	}
}

func TestTranslateSiteCommandValidatesBeforeNetworkOrKey(t *testing.T) {
	oldGetenv, oldRun := translationGetenv, runSiteFlow
	defer func() { translationGetenv, runSiteFlow = oldGetenv, oldRun }()
	reads, runs := 0, 0
	translationGetenv = func(string) string { reads++; return "sk-do-not-print" }
	runSiteFlow = func(context.Context, siteflow.Config, translate.Provider, func(siteflow.Event)) (siteflow.Summary, error) {
		runs++
		return siteflow.Summary{}, nil
	}
	for _, args := range [][]string{{"not-a-url"}, {"https://example.test", "--out", ".kage"}, {"https://example.test", "--out", "_KAGE"}, {"https://example.test", "--out", `safe\_kage\nested`}, {"https://example.test", "--crawl-delay=-1s"}, {"https://example.test", "--workers", "-1"}} {
		cmd := newTranslateSiteCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("args %v unexpectedly succeeded", args)
		}
	}
	if reads != 0 || runs != 0 {
		t.Fatalf("validation read key=%d or ran=%d", reads, runs)
	}
}

func TestTranslateSiteCommandMapsResultsAndKeepsSecretPrivate(t *testing.T) {
	const secret = "sk-do-not-print"
	tests := []struct {
		name   string
		result siteflow.Summary
		err    error
		code   int
	}{
		{"success", siteflow.Summary{Translation: translate.Report{Selected: []string{"a"}, Succeeded: []string{"a"}}}, nil, 0},
		{"partial", siteflow.Summary{Translation: translate.Report{Selected: []string{"a"}, Failed: []string{"a"}}}, nil, 2},
		{"fatal", siteflow.Summary{}, errors.New(secret + ` C:\private\.kage\run.json PRIVATE_RUNNER_BODY`), 1},
		{"cancelled", siteflow.Summary{Cancelled: true}, context.Canceled, 130},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldGetenv, oldRun := translationGetenv, runSiteFlow
			defer func() { translationGetenv, runSiteFlow = oldGetenv, oldRun }()
			translationGetenv = func(string) string { return secret }
			runSiteFlow = func(context.Context, siteflow.Config, translate.Provider, func(siteflow.Event)) (siteflow.Summary, error) {
				return tt.result, tt.err
			}
			var stdout, stderr bytes.Buffer
			cmd := newTranslateSiteCmd()
			cmd.SetArgs([]string{"https://example.test"})
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.Execute()
			if got := exitCode(err); got != tt.code {
				t.Fatalf("code=%d err=%v", got, err)
			}
			if got := stdout.String() + stderr.String() + errorText(err); strings.Contains(got, secret) || strings.Contains(got, ".kage") || strings.Contains(got, "PRIVATE_RUNNER_BODY") {
				t.Fatalf("secret leaked: %q", got)
			}
		})
	}
}

func TestTranslateSiteMapsAllChangedOverrides(t *testing.T) {
	oldGetenv, oldRun := translationGetenv, runSiteFlow
	defer func() { translationGetenv, runSiteFlow = oldGetenv, oldRun }()
	translationGetenv = func(string) string { return "key" }
	var got siteflow.Config
	runSiteFlow = func(_ context.Context, cfg siteflow.Config, _ translate.Provider, _ func(siteflow.Event)) (siteflow.Summary, error) {
		got = cfg
		return siteflow.Summary{}, nil
	}
	cmd := newTranslateSiteCmd()
	cmd.SetArgs([]string{"https://example.test", "--scope-prefix=/private", "--max-pages=7", "--selector=#sentinel", "--workers=2", "--batch-size=3", "--browser-pages=4", "--crawl-delay=1s"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	o := got.Overrides
	if !o.ScopePrefixSet || !o.MaxPagesSet || !o.SelectorSet || !o.WorkersSet || !o.BatchSizeSet || !o.BrowserPagesSet || !o.CrawlDelaySet {
		t.Fatalf("overrides=%+v", o)
	}
}

func TestRenderSiteEventProgressSnapshots(t *testing.T) {
	cases := []struct {
		event siteflow.Event
		want  string
	}{
		{event: siteflow.Event{Phase: "capture", Status: "waiting", Wait: 2 * time.Second, Message: "robots.txt"}, want: "等待 2s"},
		{event: siteflow.Event{Phase: "capture", Status: "browser_fallback", URL: "https://example.test/a"}, want: "浏览器回退"},
		{event: siteflow.Event{Phase: "translate", Status: "batch_shrinking", RelPath: "a.html"}, want: "缩小翻译批次"},
		{event: siteflow.Event{Phase: "translate", Status: "current", RelPath: "a.html", Completed: 1, Total: 2}, want: "跳过已是最新页面"},
		{event: siteflow.Event{Phase: "complete", Status: "completed", Completed: 2, Total: 2}, want: "完成"},
		{event: siteflow.Event{Phase: "complete", Status: "cancelled"}, want: "已取消"},
	}
	for _, tt := range cases {
		var out bytes.Buffer
		renderSiteEvent(&out, tt.event)
		if !strings.Contains(out.String(), tt.want) {
			t.Fatalf("missing %q in %q", tt.want, out.String())
		}
	}
}

func TestSiteFailedCountUsesUncappedCloneAndUniqueTranslationFailures(t *testing.T) {
	summary := siteflow.Summary{Clone: siteflow.CloneSummary{Failed: 125}, Failures: make([]diagnostics.Failure, 100), Translation: translate.Report{Failed: []string{"a.html", "a.html", "b.html"}}}
	if got := siteFailedCount(summary); got != 127 {
		t.Fatalf("failure count = %d", got)
	}
}

func TestTranslateSitePartialReportsUncappedFailureCount(t *testing.T) {
	oldGetenv, oldRun := translationGetenv, runSiteFlow
	defer func() { translationGetenv, runSiteFlow = oldGetenv, oldRun }()
	translationGetenv = func(string) string { return "sk-do-not-print" }
	runSiteFlow = func(context.Context, siteflow.Config, translate.Provider, func(siteflow.Event)) (siteflow.Summary, error) {
		return siteflow.Summary{Clone: siteflow.CloneSummary{Failed: 125}, Failures: make([]diagnostics.Failure, 100)}, nil
	}
	cmd := newTranslateSiteCmd()
	cmd.SetArgs([]string{"https://example.test"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "125") {
		t.Fatalf("partial result=%v", err)
	}
}

func TestSiteSummarySuppressesPrivateOutputVariants(t *testing.T) {
	for _, output := range []string{`.kage`, `_KAGE`, `safe\_kage\nested`, `safe/.KAGE/end`, "public-output"} {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		printSiteSummary(cmd, output, siteflow.Summary{})
		if output == "public-output" {
			if !strings.Contains(out.String(), output) {
				t.Fatalf("safe output omitted: %q", out.String())
			}
		} else if strings.Contains(out.String(), output) {
			t.Fatalf("private output leaked: %q", out.String())
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
