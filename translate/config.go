// Package translate turns an existing Kage mirror into a translated mirror.
package translate

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/tamnd/kage/diagnostics"
)

// Scope controls which visible page text is eligible for translation.
type Scope string

const (
	ScopeMain Scope = "main"
	ScopeAll  Scope = "all"
)

// Config is the complete non-secret configuration for one translation run.
type Config struct {
	SourceDir        string
	OutDir           string
	TargetLanguage   string
	Selector         string
	ProfileRule      ContentRule
	AllowReconfigure bool
	Scope            Scope
	MaxPages         int
	Include          []string
	Exclude          []string
	ExactPaths       []string
	GlossaryPath     string
	Model            string
	BatchSize        int
	Workers          int
	Reserved         string
	FailureSink      diagnostics.Sink
	Progress         func(Event)
	RunID            string
}

// DefaultConfig returns conservative defaults for a Chinese translation.
func DefaultConfig(source string) Config {
	return Config{
		SourceDir:      source,
		OutDir:         source + "-zh-CN",
		TargetLanguage: "zh-CN",
		Scope:          ScopeMain,
		Model:          "deepseek-chat",
		BatchSize:      20,
		Workers:        3,
		Reserved:       "_kage",
	}
}

// Validate rejects malformed configuration and unsafe source/output layouts.
func (c Config) Validate() error {
	if strings.TrimSpace(c.SourceDir) == "" {
		return fmt.Errorf("translation source directory is required")
	}
	sourceInfo, err := os.Lstat(c.SourceDir)
	if err != nil {
		return fmt.Errorf("translation source directory is unavailable")
	}
	if sourceInfo.Mode()&os.ModeSymlink != 0 || !sourceInfo.IsDir() {
		return fmt.Errorf("translation source must be a real directory")
	}

	source, err := filepath.EvalSymlinks(c.SourceDir)
	if err != nil {
		return fmt.Errorf("translation source directory could not be resolved")
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("translation source directory could not be resolved")
	}
	out, err := resolveFuturePath(c.OutDir)
	if err != nil {
		return err
	}
	if pathWithin(source, out) || pathWithin(out, source) {
		return fmt.Errorf("translation source and output must not overlap")
	}

	if strings.TrimSpace(c.TargetLanguage) == "" {
		return fmt.Errorf("translation target language is required")
	}
	if c.Scope != ScopeMain && c.Scope != ScopeAll {
		return fmt.Errorf("translation scope must be main or all")
	}
	if c.MaxPages < 0 {
		return fmt.Errorf("translation max pages must be non-negative")
	}
	if c.BatchSize < 1 {
		return fmt.Errorf("translation batch size must be positive")
	}
	if c.Workers < 1 {
		return fmt.Errorf("translation workers must be positive")
	}
	if strings.TrimSpace(c.Model) == "" {
		return fmt.Errorf("translation model is required")
	}
	if !validReservedName(c.Reserved) {
		return fmt.Errorf("translation reserved directory is invalid")
	}
	for _, pattern := range append(append([]string{}, c.Include...), c.Exclude...) {
		if pattern == "" || !doublestar.ValidatePattern(normalizePattern(pattern)) {
			return fmt.Errorf("translation path pattern is invalid")
		}
	}
	for _, rel := range c.ExactPaths {
		if !safeRelativePath(filepath.ToSlash(strings.TrimSpace(rel))) {
			return fmt.Errorf("translation exact path is invalid")
		}
	}
	return nil
}

func validReservedName(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && value != "." && value != ".." &&
		filepath.Base(value) == value && !strings.ContainsAny(value, `/\\`)
}

func normalizePattern(pattern string) string {
	return strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "/")
}

func resolveFuturePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("translation output directory is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("translation output directory could not be resolved")
	}
	abs = filepath.Clean(abs)
	cursor := abs
	missing := make([]string, 0, 4)
	for {
		info, statErr := os.Lstat(cursor)
		if statErr == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", fmt.Errorf("translation output parent is unsafe")
			}
			resolved, evalErr := filepath.EvalSymlinks(cursor)
			if evalErr != nil {
				return "", fmt.Errorf("translation output directory could not be resolved")
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(statErr) {
			return "", fmt.Errorf("translation output directory could not be resolved")
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return "", fmt.Errorf("translation output directory could not be resolved")
		}
		missing = append(missing, filepath.Base(cursor))
		cursor = parent
	}
}

func pathWithin(child, parent string) bool {
	if runtime.GOOS == "windows" {
		child = strings.ToLower(child)
		parent = strings.ToLower(parent)
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel))
}
