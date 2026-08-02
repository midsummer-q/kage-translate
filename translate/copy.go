package translate

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type mirrorEntry struct {
	rel   string
	mode  os.FileMode
	isDir bool
}

// copyMirror safely copies a source mirror while optionally retaining existing translated pages.
func copyMirror(cfg Config, preserve map[string]bool) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	source, err := filepath.Abs(cfg.SourceDir)
	if err != nil {
		return fmt.Errorf("translation source directory could not be resolved")
	}
	entries, err := inspectMirror(source, cfg.Reserved)
	if err != nil {
		return err
	}
	out, err := filepath.Abs(cfg.OutDir)
	if err != nil {
		return fmt.Errorf("translation output directory could not be resolved")
	}
	if err := ensureMirrorDirectory(out, 0o755, true); err != nil {
		return err
	}
	for _, entry := range entries {
		destination := filepath.Join(out, filepath.FromSlash(entry.rel))
		if entry.isDir {
			if err := ensureMirrorDirectory(destination, entry.mode.Perm(), false); err != nil {
				return err
			}
			continue
		}
		if preserve[entry.rel] {
			info, statErr := os.Lstat(destination)
			if statErr == nil {
				if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("translation destination contained an unsafe file")
				}
				continue
			}
			if !os.IsNotExist(statErr) {
				return fmt.Errorf("translation destination could not be inspected")
			}
		}
		sourcePath := filepath.Join(source, filepath.FromSlash(entry.rel))
		if err := copyRegularFile(sourcePath, destination, entry.mode); err != nil {
			return err
		}
	}
	return nil
}

func inspectMirror(source, reserved string) ([]mirrorEntry, error) {
	entries := make([]mirrorEntry, 0, 128)
	skipPrefix := filepath.ToSlash(filepath.Join(reserved, "translate"))
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("translation source could not be inspected")
		}
		if path == source {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("translation source contained an unsafe entry")
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return fmt.Errorf("translation source contained an unsafe path")
		}
		rel = filepath.ToSlash(rel)
		if !safeRelativePath(rel) {
			return fmt.Errorf("translation source contained an unsafe path")
		}
		if rel == skipPrefix || strings.HasPrefix(rel, skipPrefix+"/") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			entries = append(entries, mirrorEntry{rel: rel, mode: info.Mode(), isDir: true})
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("translation source contained a special file")
		}
		entries = append(entries, mirrorEntry{rel: rel, mode: info.Mode()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func ensureMirrorDirectory(path string, mode os.FileMode, createParents bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if createParents {
			err = os.MkdirAll(path, mode|0o700)
		} else {
			err = os.Mkdir(path, mode|0o700)
		}
		if err != nil && !os.IsExist(err) {
			return fmt.Errorf("translation destination directory could not be created")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("translation destination directory is unsafe")
	}
	return nil
}

func copyRegularFile(source, destination string, mode os.FileMode) error {
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("translation source file is unsafe")
	}
	if targetInfo, statErr := os.Lstat(destination); statErr == nil {
		if !targetInfo.Mode().IsRegular() || targetInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("translation destination contained an unsafe file")
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("translation destination could not be inspected")
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("translation source file could not be read")
	}
	defer func() { _ = input.Close() }()
	directory := filepath.Dir(destination)
	temporary, err := os.CreateTemp(directory, ".copy-*.tmp")
	if err != nil {
		return fmt.Errorf("translation destination file could not be staged")
	}
	tempPath := temporary.Name()
	defer func() { _ = os.Remove(tempPath) }()
	buffer := make([]byte, 32*1024)
	if _, err := io.CopyBuffer(temporary, input, buffer); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation destination file could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation destination file could not be staged")
	}
	if err := temporary.Chmod(mode.Perm() | 0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("translation destination file could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("translation destination file could not be staged")
	}
	if err := os.Rename(tempPath, destination); err != nil {
		return fmt.Errorf("translation destination file could not be committed")
	}
	return nil
}
