package siteflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type publishManifest struct {
	SchemaVersion int      `json:"schema_version"`
	Files         []string `json:"files"`
}

// publishMirror atomically copies translated public files without exposing
// workflow metadata. Failed HTML pages are removed only as verified files.
func publishMirror(staging, publicRoot string, failed map[string]bool) error {
	if err := ensureExistingRealDir(staging); err != nil {
		return err
	}
	if err := ensureExistingRealDir(publicRoot); err != nil {
		return err
	}
	if err := rejectLegacyPublicTranslationState(publicRoot); err != nil {
		return err
	}
	previous, err := loadPublishManifest(publicRoot)
	if err != nil {
		return err
	}
	current := make(map[string]string)
	err = filepath.WalkDir(staging, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("translated staging could not be inspected")
		}
		if path == staging {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("translated staging contained a symlink")
		}
		rel, err := filepath.Rel(staging, path)
		if err != nil || !safePublishPath(rel) {
			return fmt.Errorf("translated staging contained an unsafe path")
		}
		relSlash := filepath.ToSlash(rel)
		if entry.IsDir() {
			if excludedPublicDirectory(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("translated staging contained a non-regular file")
		}
		if excludedPublicPath(relSlash) || failed[relSlash] {
			return nil
		}
		current[relSlash] = path
		return nil
	})
	if err != nil {
		return err
	}
	files := make([]string, 0, len(current))
	for rel := range current {
		files = append(files, rel)
	}
	sort.Strings(files)
	for _, rel := range files {
		if err := atomicCopy(current[rel], filepath.Join(publicRoot, filepath.FromSlash(rel))); err != nil {
			return err
		}
	}
	for _, rel := range previous.Files {
		if _, stillCurrent := current[rel]; stillCurrent {
			continue
		}
		if err := removeManagedPublishedFile(publicRoot, rel); err != nil {
			return err
		}
	}
	if err := savePublishManifest(publicRoot, publishManifest{SchemaVersion: 1, Files: files}); err != nil {
		return err
	}
	return nil
}

func publishManifestPath(root string) string {
	return filepath.Join(root, ".kage", "publish-manifest.json")
}

func loadPublishManifest(root string) (publishManifest, error) {
	data, err := os.ReadFile(publishManifestPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return publishManifest{}, nil
	}
	if err != nil {
		return publishManifest{}, fmt.Errorf("published manifest could not be read")
	}
	var manifest publishManifest
	if json.Unmarshal(data, &manifest) != nil || manifest.SchemaVersion != 1 {
		return publishManifest{}, fmt.Errorf("published manifest is invalid")
	}
	for _, rel := range manifest.Files {
		if !safePublishPath(filepath.FromSlash(rel)) {
			return publishManifest{}, fmt.Errorf("published manifest contains an unsafe path")
		}
	}
	return manifest, nil
}

func savePublishManifest(root string, manifest publishManifest) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return atomicWrite(publishManifestPath(root), append(data, '\n'))
}

func removeManagedPublishedFile(root, rel string) error {
	if !safePublishPath(filepath.FromSlash(rel)) {
		return fmt.Errorf("published manifest contains an unsafe path")
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("stale managed published file is unsafe")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale published page: %w", err)
	}
	return nil
}

// rejectLegacyPublicTranslationState fails closed if an older public output
// contains the translator's private staging subtree. It validates the exact
// reserved path with Lstat and never follows or deletes a user-owned path.
func rejectLegacyPublicTranslationState(publicRoot string) error {
	root, err := filepath.Abs(publicRoot)
	if err != nil {
		return fmt.Errorf("published private state could not be resolved")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("published private state could not be inspected")
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), "_kage") {
			continue
		}
		assetRoot := filepath.Join(root, entry.Name())
		info, statErr := os.Lstat(assetRoot)
		if statErr != nil {
			return fmt.Errorf("published asset root is unsafe")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("published asset root is unsafe")
		}
		if !info.IsDir() {
			continue
		}
		children, readErr := os.ReadDir(assetRoot)
		if readErr != nil {
			return fmt.Errorf("published asset root is unsafe")
		}
		for _, child := range children {
			if !strings.EqualFold(child.Name(), "translate") {
				continue
			}
			privateRoot := filepath.Join(assetRoot, child.Name())
			privateInfo, privateErr := os.Lstat(privateRoot)
			if privateErr != nil || privateInfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("published private state is unsafe")
			}
			return fmt.Errorf("published private translator state must be removed before publishing")
		}
	}
	return nil
}

func excludedPublicPath(rel string) bool {
	if excludedPublicDirectory(rel) {
		return true
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	// Clone assets have a host directory below _kage. A loose file immediately
	// below that reserved root is not a valid localized asset and stays private.
	return len(parts) < 3 && len(parts) > 0 && strings.EqualFold(parts[0], "_kage")
}

func excludedPublicDirectory(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 0 {
		return true
	}
	if strings.EqualFold(parts[0], ".kage") || strings.EqualFold(parts[0], "reports") {
		return true
	}
	// A normal cloned mirror has public localized assets at
	// _kage/<host>/..., while the translator's private state lives at
	// _kage/translate/. Keep the former and remove the latter. A loose file at
	// _kage's root is not a clone asset and remains private.
	return strings.EqualFold(parts[0], "_kage") && len(parts) > 1 && strings.EqualFold(parts[1], "translate")
}

func ensureExistingRealDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("workflow directory is unsafe")
	}
	return nil
}

func safePublishPath(rel string) bool {
	if rel == "" || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) {
		return false
	}
	clean := filepath.Clean(rel)
	return clean == rel && clean != "." && clean != ".." && !strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

func atomicCopy(source, destination string) error {
	inputInfo, err := os.Lstat(source)
	if err != nil || !inputInfo.Mode().IsRegular() || inputInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("published source is unsafe")
	}
	if info, err := os.Lstat(destination); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("published destination is unsafe")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("published destination could not be inspected")
	}
	if err := ensureRealDir(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("published source could not be read")
	}
	defer input.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".publish-*.tmp")
	if err != nil {
		return fmt.Errorf("published destination could not be staged")
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("published destination could not be staged")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("published destination could not be staged")
	}
	if err := temporary.Chmod(0o644); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("published destination could not be staged")
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("published destination could not be staged")
	}
	if err := os.Rename(name, destination); err != nil {
		return fmt.Errorf("published destination could not be committed")
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	if err := ensureRealDir(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("workflow output file is unsafe")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("workflow output file could not be inspected")
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".summary-*.tmp")
	if err != nil {
		return fmt.Errorf("workflow output file could not be staged")
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := io.Copy(temporary, bytes.NewReader(data)); err != nil || temporary.Sync() != nil || temporary.Close() != nil {
		_ = temporary.Close()
		return fmt.Errorf("workflow output file could not be staged")
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("workflow output file could not be committed")
	}
	return nil
}
