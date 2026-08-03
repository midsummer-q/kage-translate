package translate

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Page is one selected, regular HTML file confined to the source mirror.
type Page struct {
	RelPath    string
	SourcePath string
	DestPath   string
	SourceHash string
}

// DiscoverPages returns selected HTML pages in deterministic path order.
func DiscoverPages(cfg Config) ([]Page, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	exact := make(map[string]bool, len(cfg.ExactPaths))
	for _, rel := range cfg.ExactPaths {
		exact[filepath.ToSlash(strings.TrimSpace(rel))] = true
	}
	source, err := filepath.Abs(cfg.SourceDir)
	if err != nil {
		return nil, fmt.Errorf("translation source directory could not be resolved")
	}

	relPaths := make([]string, 0, 64)
	err = filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("translation source could not be inspected")
		}
		if path == source {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return fmt.Errorf("translation source could not be inspected")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("translation source contained a symlink")
		}
		rel, relErr := filepath.Rel(source, path)
		if relErr != nil || rel == "." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("translation source contained an unsafe path")
		}
		relSlash := filepath.ToSlash(rel)
		first := strings.SplitN(relSlash, "/", 2)[0]
		if entry.IsDir() {
			if first == cfg.Reserved {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("translation source contained a special file")
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".html") {
			return nil
		}
		if (len(exact) > 0 && !exact[relSlash]) ||
			(len(exact) == 0 && (!matchesSelection(relSlash, cfg.Include, true) || matchesSelection(relSlash, cfg.Exclude, false))) {
			return nil
		}
		relPaths = append(relPaths, relSlash)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Strings(relPaths)
	if cfg.MaxPages > 0 && len(relPaths) > cfg.MaxPages {
		relPaths = relPaths[:cfg.MaxPages]
	}
	pages := make([]Page, 0, len(relPaths))
	for _, rel := range relPaths {
		sourcePath := filepath.Join(source, filepath.FromSlash(rel))
		hash, hashErr := hashRegularFile(sourcePath)
		if hashErr != nil {
			return nil, hashErr
		}
		pages = append(pages, Page{
			RelPath:    rel,
			SourcePath: sourcePath,
			DestPath:   filepath.Join(cfg.OutDir, filepath.FromSlash(rel)),
			SourceHash: hash,
		})
	}
	return pages, nil
}

func matchesSelection(path string, patterns []string, emptyMatches bool) bool {
	if len(patterns) == 0 {
		return emptyMatches
	}
	for _, pattern := range patterns {
		matched, err := doublestar.Match(normalizePattern(pattern), path)
		if err == nil && matched {
			return true
		}
	}
	return false
}

func hashRegularFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("translation page was not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("translation page could not be read")
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("translation page could not be read")
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
