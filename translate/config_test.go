package translate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfigUsesSafeTranslationDefaults(t *testing.T) {
	source := filepath.Join(t.TempDir(), "example.com")
	cfg := DefaultConfig(source)

	if cfg.SourceDir != source {
		t.Fatalf("SourceDir = %q, want %q", cfg.SourceDir, source)
	}
	if cfg.OutDir != source+"-zh-CN" {
		t.Fatalf("OutDir = %q, want %q", cfg.OutDir, source+"-zh-CN")
	}
	if cfg.TargetLanguage != "zh-CN" || cfg.Scope != ScopeMain {
		t.Fatalf("language/scope = %q/%q, want zh-CN/main", cfg.TargetLanguage, cfg.Scope)
	}
	if cfg.Model != "deepseek-chat" || cfg.BatchSize != 20 || cfg.Workers != 3 {
		t.Fatalf("provider defaults = model %q batch %d workers %d", cfg.Model, cfg.BatchSize, cfg.Workers)
	}
	if cfg.Reserved != "_kage" {
		t.Fatalf("Reserved = %q, want _kage", cfg.Reserved)
	}
}

func TestConfigValidateAcceptsDistinctSiblingDestination(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(source)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestConfigValidateRejectsInvalidInputs(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "example.com")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing source", func(c *Config) { c.SourceDir = filepath.Join(parent, "missing") }},
		{"same source and output", func(c *Config) { c.OutDir = source }},
		{"output inside source", func(c *Config) { c.OutDir = filepath.Join(source, "translated") }},
		{"output is source parent", func(c *Config) { c.OutDir = parent }},
		{"blank target", func(c *Config) { c.TargetLanguage = " " }},
		{"invalid scope", func(c *Config) { c.Scope = Scope("sidebar") }},
		{"negative max pages", func(c *Config) { c.MaxPages = -1 }},
		{"zero batch size", func(c *Config) { c.BatchSize = 0 }},
		{"zero workers", func(c *Config) { c.Workers = 0 }},
		{"blank model", func(c *Config) { c.Model = "" }},
		{"blank reserved directory", func(c *Config) { c.Reserved = "" }},
		{"invalid include glob", func(c *Config) { c.Include = []string{"["} }},
		{"invalid exclude glob", func(c *Config) { c.Exclude = []string{"guide/["} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig(source)
			tt.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("Validate() error = nil, want rejection")
			}
		})
	}
}

func TestConfigValidateRejectsSourceSymlink(t *testing.T) {
	parent := t.TempDir()
	realSource := filepath.Join(parent, "real")
	if err := os.Mkdir(realSource, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(realSource, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cfg := DefaultConfig(link)
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want source symlink rejection")
	}
}
