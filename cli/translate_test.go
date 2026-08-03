package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tamnd/kage/diagnostics"
	core "github.com/tamnd/kage/translate"
)

func TestTranslateCommandFlagSurfaceAndDefaults(t *testing.T) {
	cmd := newTranslateCmd()
	wants := map[string]struct {
		defaultValue string
		flagType     string
	}{
		"out":        {defaultValue: "", flagType: "string"},
		"to":         {defaultValue: "zh-CN", flagType: "string"},
		"scope":      {defaultValue: "main", flagType: "string"},
		"selector":   {defaultValue: "", flagType: "string"},
		"max-pages":  {defaultValue: "0", flagType: "int"},
		"include":    {defaultValue: "[]", flagType: "stringSlice"},
		"exclude":    {defaultValue: "[]", flagType: "stringSlice"},
		"glossary":   {defaultValue: "", flagType: "string"},
		"model":      {defaultValue: "deepseek-chat", flagType: "string"},
		"batch-size": {defaultValue: "20", flagType: "int"},
		"workers":    {defaultValue: "3", flagType: "int"},
	}
	for name, want := range wants {
		flag := cmd.Flags().Lookup(name)
		if flag == nil {
			t.Errorf("missing --%s", name)
			continue
		}
		if flag.DefValue != want.defaultValue || flag.Value.Type() != want.flagType {
			t.Errorf("--%s default/type = %q/%q, want %q/%q", name, flag.DefValue, flag.Value.Type(), want.defaultValue, want.flagType)
		}
	}
	if !strings.Contains(cmd.Short, "翻译") || !strings.Contains(cmd.Long, "DeepSeek") {
		t.Fatalf("command help is not Chinese translation guidance: %q / %q", cmd.Short, cmd.Long)
	}
}

func TestTranslateCommandValidatesBeforeReadingAPIKey(t *testing.T) {
	source := t.TempDir()
	oldGetenv := translationGetenv
	defer func() { translationGetenv = oldGetenv }()
	keyReads := 0
	translationGetenv = func(string) string { keyReads++; return "" }
	cmd := newTranslateCmd()
	cmd.SetArgs([]string{source, "--workers", "0"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil || keyReads != 0 {
		t.Fatalf("invalid config err=%v, key reads=%d", err, keyReads)
	}
	if strings.Contains(err.Error(), "API Key") || strings.Contains(err.Error(), "DEEPSEEK_API_KEY") {
		t.Fatalf("credential check masked invalid config: %v", err)
	}
}

func TestTranslateCommandRejectsMissingAPIKey(t *testing.T) {
	source := t.TempDir()
	oldGetenv := translationGetenv
	defer func() { translationGetenv = oldGetenv }()
	translationGetenv = func(string) string { return "   " }
	cmd := newTranslateCmd()
	cmd.SetArgs([]string{source})
	err := cmd.Execute()
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "DEEPSEEK_API_KEY") {
		t.Fatalf("missing key error/code = %v/%d", err, exitCode(err))
	}
}

func TestTranslateCommandMapsResultsAndDoesNotLeakAPIKey(t *testing.T) {
	const sentinel = "sk-cli-secret-sentinel"
	tests := []struct {
		name   string
		result core.Result
		err    error
		code   int
	}{
		{name: "success", result: core.Result{OutDir: "translated", Report: core.Report{Succeeded: []string{"a.html"}, CacheHits: 2, APIRequests: 1}}, code: 0},
		{name: "partial", result: core.Result{OutDir: "translated", Report: core.Report{Succeeded: []string{"a.html"}, Failed: []string{"b.html"}}}, code: 2},
		{name: "fatal", err: &core.ProviderError{Kind: core.ProviderErrorAuthentication}, code: 1},
		{name: "cancelled", result: core.Result{OutDir: "translated", Report: core.Report{Cancelled: true}}, err: context.Canceled, code: 130},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := t.TempDir()
			oldGetenv := translationGetenv
			oldRun := runTranslation
			defer func() {
				translationGetenv = oldGetenv
				runTranslation = oldRun
			}()
			translationGetenv = func(string) string { return sentinel }
			runTranslation = func(context.Context, core.Config, core.Provider, core.EmitFunc) (core.Result, error) {
				return test.result, test.err
			}
			var stdout, stderr bytes.Buffer
			cmd := newTranslateCmd()
			cmd.SetArgs([]string{source})
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := cmd.Execute()
			if got := exitCode(err); got != test.code {
				t.Fatalf("exit code = %d, want %d (err %v)", got, test.code, err)
			}
			combined := stdout.String() + stderr.String()
			if err != nil {
				combined += err.Error()
			}
			if strings.Contains(combined, sentinel) {
				t.Fatalf("CLI leaked API key: %s", combined)
			}
			if test.result.OutDir != "" && !strings.Contains(stdout.String(), "输出目录") {
				t.Fatalf("summary missing output directory: %q", stdout.String())
			}
		})
	}
}

func TestTranslateCommandRendersStructuredFinalFailure(t *testing.T) {
	oldGetenv, oldRun := translationGetenv, runTranslation
	defer func() { translationGetenv, runTranslation = oldGetenv, oldRun }()
	translationGetenv = func(string) string { return "sk-do-not-print" }
	runTranslation = func(context.Context, core.Config, core.Provider, core.EmitFunc) (core.Result, error) {
		return core.Result{OutDir: "translated", Report: core.Report{Failed: []string{"a.html"}, Failures: []core.PageFailure{{RelPath: "a.html", Detail: diagnostics.Failure{Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", Subcode: "json_syntax_error"}}}}}, nil
	}
	var stderr bytes.Buffer
	cmd := newTranslateCmd()
	cmd.SetArgs([]string{t.TempDir()})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if exitCode(err) != 2 || !strings.Contains(stderr.String(), "大模型响应校验") || !strings.Contains(stderr.String(), "json_syntax_error") {
		t.Fatalf("final structured failure was not rendered: err=%v stderr=%q", err, stderr.String())
	}
}

func TestTranslateCommandPersistsDeepSeekFailureWithoutTerminalLeak(t *testing.T) {
	const body = `{"choices":["PRIVATE_PROVIDER_BODY"]}`
	source, out := t.TempDir(), filepath.Join(t.TempDir(), "translated")
	oldGetenv, oldRun := translationGetenv, runTranslation
	defer func() { translationGetenv, runTranslation = oldGetenv, oldRun }()
	translationGetenv = func(string) string { return "sk-do-not-print" }
	runTranslation = func(_ context.Context, cfg core.Config, _ core.Provider, _ core.EmitFunc) (core.Result, error) {
		recorded, err := cfg.FailureSink.Record(diagnostics.Failure{Stage: diagnostics.StageValidate, Code: "model_response_format_invalid", ResponseLength: len(body), Internal: &diagnostics.Internal{ResponseBody: body}})
		if err != nil {
			t.Fatal(err)
		}
		public, err := os.ReadFile(filepath.Join(cfg.OutDir, filepath.FromSlash(recorded.PublicReportPath)))
		if err != nil {
			t.Fatal(err)
		}
		internal, err := os.ReadFile(recorded.DiagnosticPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(public), "PRIVATE_PROVIDER_BODY") || !strings.Contains(string(internal), "PRIVATE_PROVIDER_BODY") {
			t.Fatalf("diagnostic pair public=%q internal=%q", public, internal)
		}
		return core.Result{OutDir: cfg.OutDir, Report: core.Report{Failed: []string{"a.html"}, Failures: []core.PageFailure{{RelPath: "a.html", Detail: recorded}}}}, nil
	}
	var stderr bytes.Buffer
	cmd := newTranslateCmd()
	cmd.SetArgs([]string{source, "--out", out})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if exitCode(err) != 2 || strings.Contains(stderr.String(), body) || strings.Contains(stderr.String(), ".kage") || strings.Contains(stderr.String(), "sk-do-not-print") {
		t.Fatalf("unsafe terminal: err=%v stderr=%q", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, ".kage", "diagnostics")); err != nil {
		t.Fatalf("expected .kage diagnostics: %v", err)
	}
}

func TestTranslateCommandSuppressesInjectedPathsAndFatalError(t *testing.T) {
	const private = `C:\private\_KAGE\state.json`
	source := t.TempDir()
	oldGetenv, oldRun := translationGetenv, runTranslation
	defer func() { translationGetenv, runTranslation = oldGetenv, oldRun }()
	translationGetenv = func(string) string { return "sk-do-not-print" }
	runTranslation = func(_ context.Context, _ core.Config, _ core.Provider, emit core.EmitFunc) (core.Result, error) {
		emit(core.Event{Stage: "written", RelPath: private})
		return core.Result{OutDir: private}, errors.New("PRIVATE_RUNNER_BODY")
	}
	var stdout, stderr bytes.Buffer
	cmd := newTranslateCmd()
	cmd.SetArgs([]string{source})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	combined := stdout.String() + stderr.String() + errorText(err)
	for _, forbidden := range []string{private, "PRIVATE_RUNNER_BODY", ".kage", "_kage"} {
		if strings.Contains(strings.ToLower(combined), strings.ToLower(forbidden)) {
			t.Fatalf("unsafe legacy output contains %q: %q", forbidden, combined)
		}
	}
	if exitCode(err) != 1 || !strings.Contains(stdout.String(), source+"-zh-CN") {
		t.Fatalf("err=%v stdout=%q", err, stdout.String())
	}
}

func TestTranslateCommandIsRegistered(t *testing.T) {
	command, _, err := newRoot().Find([]string{"translate"})
	if err != nil || command == nil || command.Name() != "translate" {
		t.Fatalf("translate command registration = %#v, err %v", command, err)
	}
}
