package siteflow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tamnd/kage/urlx"
)

// Layout separates private capture data from the public translated mirror.
type Layout struct {
	PublicRoot       string
	SourceRoot       string
	TranslatedRoot   string
	DiagnosticsRoot  string
	ReportErrorsRoot string
	ProfilePath      string
	SummaryPath      string
	MarkerPath       string
}

// ResolveLayout validates the output root before deriving every workflow path.
func ResolveLayout(cfg Config) (Layout, error) {
	if _, err := urlx.ParseSeed(cfg.URL); err != nil {
		return Layout{}, err
	}
	root, err := safeOutputRoot(cfg.OutDir)
	if err != nil {
		return Layout{}, err
	}
	internal := filepath.Join(root, ".kage")
	return Layout{
		PublicRoot:       root,
		SourceRoot:       filepath.Join(internal, "source"),
		TranslatedRoot:   filepath.Join(internal, "translated"),
		DiagnosticsRoot:  filepath.Join(internal, "diagnostics"),
		ReportErrorsRoot: filepath.Join(root, "reports", "errors"),
		ProfilePath:      filepath.Join(internal, "site-profile.json"),
		SummaryPath:      filepath.Join(root, "reports", "summary.json"),
		MarkerPath:       filepath.Join(internal, "workflow.json"),
	}, nil
}

// EnsureLayout creates safe private and public directories and ignores only the
// private workflow subtree in the chosen output root.
func EnsureLayout(layout Layout) error {
	if err := ensureRealDir(layout.PublicRoot, 0o755); err != nil {
		return err
	}
	for _, path := range []string{layout.SourceRoot, layout.TranslatedRoot, layout.DiagnosticsRoot} {
		if err := ensureRealDir(path, 0o700); err != nil {
			return err
		}
	}
	if err := ensureRealDir(layout.ReportErrorsRoot, 0o755); err != nil {
		return err
	}
	return updateGitignore(layout.PublicRoot)
}

func safeOutputRoot(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("workflow output directory is required")
	}
	root, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("workflow output directory could not be resolved")
	}
	root = filepath.Clean(root)
	if filepath.Dir(root) == root || containsKageComponent(root) {
		return "", fmt.Errorf("workflow output directory is unsafe")
	}
	if err := inspectExistingPath(root, false); err != nil {
		return "", err
	}
	return root, nil
}

func containsKageComponent(path string) bool {
	for _, part := range strings.FieldsFunc(filepath.Clean(path), func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.EqualFold(part, ".kage") || strings.EqualFold(part, "_kage") {
			return true
		}
	}
	return false
}

func inspectExistingPath(path string, allowFile bool) error {
	for cursor := path; ; cursor = filepath.Dir(cursor) {
		info, err := os.Lstat(cursor)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && (!allowFile || cursor != path)) {
				return fmt.Errorf("workflow output directory is unsafe")
			}
			if cursor == path && !info.IsDir() && !allowFile {
				return fmt.Errorf("workflow output directory is unsafe")
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("workflow output directory could not be inspected")
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return fmt.Errorf("workflow output directory could not be resolved")
		}
	}
	return nil
}

func ensureRealDir(path string, mode fs.FileMode) error {
	if err := inspectExistingPath(path, false); err != nil {
		return err
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create workflow directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("workflow directory is unsafe")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("set workflow directory permissions: %w", err)
		}
	}
	return nil
}

func updateGitignore(root string) error {
	path := filepath.Join(root, ".gitignore")
	if err := inspectExistingPath(path, true); err != nil {
		return err
	}
	var data []byte
	if existing, err := os.ReadFile(path); err == nil {
		data = existing
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("workflow gitignore could not be read")
	}
	const start = "# >>> kage private workflow >>>"
	const end = "# <<< kage private workflow <<<"
	managed := start + "\n/.kage/\n" + end + "\n"
	normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	starts, ends := []int{}, []int{}
	for index, line := range lines {
		if line == start {
			starts = append(starts, index)
		}
		if line == end {
			ends = append(ends, index)
		}
	}
	if len(starts) != 0 || len(ends) != 0 {
		if len(starts) == 1 && len(ends) == 1 && ends[0] == starts[0]+2 && lines[starts[0]+1] == "/.kage/" {
			return nil
		}
		return fmt.Errorf("workflow gitignore has malformed private block")
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, []byte("\n"+managed)...)
	temporary, err := os.CreateTemp(root, ".gitignore-*.tmp")
	if err != nil {
		return fmt.Errorf("workflow gitignore could not be staged")
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(data); err != nil || temporary.Sync() != nil || temporary.Close() != nil {
		_ = temporary.Close()
		return fmt.Errorf("workflow gitignore could not be staged")
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("workflow gitignore could not be committed")
	}
	return nil
}
