package siteflow

import (
	"bytes"
	"crypto/sha256"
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
	SchemaVersion int           `json:"schema_version"`
	Files         []managedFile `json:"files"`
}

const maxPublishStateBytes = 64 << 20

type managedFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

type publishJournal struct {
	SchemaVersion int           `json:"schema_version"`
	Phase         string        `json:"phase"`
	Files         []managedFile `json:"files"`
	Stale         []managedFile `json:"stale"`
}

// publishFault is test-only fault injection at durable transaction boundaries.
var publishFault func(string) error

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
	if err := recoverPublish(publicRoot); err != nil {
		return err
	}
	previous, err := loadPublishManifest(publicRoot)
	if err != nil {
		return err
	}
	current := make(map[string]string)
	keys := make(map[string]string)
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
		key := canonicalPublishKey(relSlash)
		if prior, collision := keys[key]; collision && prior != relSlash {
			return fmt.Errorf("translated staging has case-colliding paths")
		}
		keys[key] = relSlash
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
	newFiles := make([]managedFile, 0, len(files))
	for _, rel := range files {
		hash, hashErr := fileHash(current[rel])
		if hashErr != nil {
			return hashErr
		}
		newFiles = append(newFiles, managedFile{Path: rel, Hash: hash})
	}
	if err := validateManagedDestinations(publicRoot, previous, newFiles); err != nil {
		return err
	}
	previousByKey := managedByKey(previous.Files)
	newByKey := managedByKey(newFiles)
	stale := make([]managedFile, 0)
	for key, old := range previousByKey {
		if _, ok := newByKey[key]; !ok {
			stale = append(stale, old)
		}
	}
	txRoot := publishTransactionRoot(publicRoot)
	if err := os.RemoveAll(txRoot); err != nil {
		return fmt.Errorf("publish transaction cleanup failed")
	}
	if err := ensureRealDir(filepath.Join(txRoot, "files"), 0o700); err != nil {
		return err
	}
	for _, item := range newFiles {
		if err := atomicCopy(current[item.Path], filepath.Join(txRoot, "files", filepath.FromSlash(item.Path))); err != nil {
			return err
		}
	}
	if publishFault != nil {
		if err := publishFault("prepare"); err != nil {
			return err
		}
	}
	journal := publishJournal{SchemaVersion: 1, Phase: "prepared", Files: newFiles, Stale: stale}
	if err := savePublishJournal(publicRoot, journal); err != nil {
		return err
	}
	return applyPublishJournal(publicRoot, journal)
}

func publishTransactionRoot(root string) string { return filepath.Join(root, ".kage", "publish-tx") }
func publishJournalPath(root string) string {
	return filepath.Join(root, ".kage", "publish-journal.json")
}

func recoverPublish(root string) error {
	journal, exists, err := loadPublishJournal(root)
	if err != nil || !exists {
		return err
	}
	return applyPublishJournal(root, journal)
}

func applyPublishJournal(root string, journal publishJournal) error {
	txRoot := publishTransactionRoot(root)
	if journal.Phase != "prepared" {
		return fmt.Errorf("published journal is invalid")
	}
	for _, item := range journal.Files {
		source := filepath.Join(txRoot, "files", filepath.FromSlash(item.Path))
		if hash, err := fileHash(source); err != nil || hash != item.Hash {
			return fmt.Errorf("publish transaction is invalid")
		}
		if err := privateAtomicReplace(source, filepath.Join(root, filepath.FromSlash(item.Path)), txRoot); err != nil {
			return err
		}
	}
	if publishFault != nil {
		if err := publishFault("apply"); err != nil {
			return err
		}
	}
	for _, item := range journal.Stale {
		if err := removeManagedPublishedFile(root, item.Path); err != nil {
			return err
		}
	}
	if publishFault != nil {
		if err := publishFault("delete"); err != nil {
			return err
		}
	}
	if err := savePublishManifest(root, publishManifest{SchemaVersion: 2, Files: journal.Files}); err != nil {
		return err
	}
	if publishFault != nil {
		if err := publishFault("manifest"); err != nil {
			return err
		}
	}
	if err := os.Remove(publishJournalPath(root)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("publish journal cleanup failed")
	}
	if err := os.RemoveAll(txRoot); err != nil {
		return fmt.Errorf("publish transaction cleanup failed")
	}
	return nil
}

// privateAtomicReplace never stages a temporary file under the public root.
// The prepared master remains intact, so an interrupted apply can be retried.
func privateAtomicReplace(source, destination, txRoot string) error {
	if err := ensureRealDir(filepath.Join(txRoot, "apply"), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Join(txRoot, "apply"), "replace-*.tmp")
	if err != nil {
		return fmt.Errorf("publish transaction could not be staged")
	}
	name := temp.Name()
	defer os.Remove(name)
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("publish transaction source is unsafe")
	}
	defer input.Close()
	if _, err := io.Copy(temp, input); err != nil || temp.Sync() != nil || temp.Close() != nil {
		_ = temp.Close()
		return fmt.Errorf("publish transaction could not be staged")
	}
	if err := ensureRealDir(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if err := os.Rename(name, destination); err != nil {
		return fmt.Errorf("publish transaction could not be applied")
	}
	return nil
}

func canonicalPublishKey(path string) string { return strings.ToLower(filepath.ToSlash(path)) }
func managedByKey(items []managedFile) map[string]managedFile {
	out := make(map[string]managedFile, len(items))
	for _, item := range items {
		out[canonicalPublishKey(item.Path)] = item
	}
	return out
}

func fileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("published file could not be hashed")
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:]), nil
}

func validateManagedDestinations(root string, previous publishManifest, current []managedFile) error {
	old := managedByKey(previous.Files)
	for _, item := range previous.Files {
		if hash, err := fileHash(filepath.Join(root, filepath.FromSlash(item.Path))); err != nil || hash != item.Hash {
			return fmt.Errorf("managed public file was modified")
		}
	}
	for _, item := range current {
		path := filepath.Join(root, filepath.FromSlash(item.Path))
		if _, err := os.Lstat(path); err == nil {
			if _, ok := old[canonicalPublishKey(item.Path)]; !ok {
				return fmt.Errorf("published destination is user-owned")
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("published destination could not be inspected")
		}
	}
	return nil
}

func publishManifestPath(root string) string {
	return filepath.Join(root, ".kage", "publish-manifest.json")
}

func loadPublishManifest(root string) (publishManifest, error) {
	data, err := readBoundedState(publishManifestPath(root), maxPublishStateBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return publishManifest{}, nil
	}
	if err != nil {
		return publishManifest{}, fmt.Errorf("published manifest could not be read")
	}
	var raw struct {
		SchemaVersion int             `json:"schema_version"`
		Files         json.RawMessage `json:"files"`
	}
	if decodeStrict(data, &raw) != nil || (raw.SchemaVersion != 1 && raw.SchemaVersion != 2) {
		return publishManifest{}, fmt.Errorf("published manifest is invalid")
	}
	manifest := publishManifest{SchemaVersion: 2}
	if raw.SchemaVersion == 1 {
		var paths []string
		if json.Unmarshal(raw.Files, &paths) != nil || len(paths) > 100000 {
			return publishManifest{}, fmt.Errorf("published manifest is invalid")
		}
		for _, path := range paths {
			hash, hashErr := fileHash(filepath.Join(root, filepath.FromSlash(path)))
			if hashErr != nil {
				return publishManifest{}, fmt.Errorf("published manifest is invalid")
			}
			manifest.Files = append(manifest.Files, managedFile{Path: path, Hash: hash})
		}
	} else if json.Unmarshal(raw.Files, &manifest.Files) != nil || len(manifest.Files) > 100000 {
		return publishManifest{}, fmt.Errorf("published manifest is invalid")
	}
	seen := map[string]bool{}
	for _, item := range manifest.Files {
		if !safePublishPath(filepath.FromSlash(item.Path)) || len(item.Path) > 4096 || len(item.Hash) != 64 || seen[canonicalPublishKey(item.Path)] {
			return publishManifest{}, fmt.Errorf("published manifest contains an unsafe path")
		}
		seen[canonicalPublishKey(item.Path)] = true
	}
	return manifest, nil
}

func savePublishManifest(root string, manifest publishManifest) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if len(data) > maxPublishStateBytes {
		return fmt.Errorf("published manifest is too large")
	}
	return atomicWrite(publishManifestPath(root), append(data, '\n'))
}

func loadPublishJournal(root string) (publishJournal, bool, error) {
	data, err := readBoundedState(publishJournalPath(root), maxPublishStateBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return publishJournal{}, false, nil
	}
	if err != nil {
		return publishJournal{}, false, fmt.Errorf("published journal could not be read")
	}
	var journal publishJournal
	if decodeStrict(data, &journal) != nil || journal.SchemaVersion != 1 || journal.Phase != "prepared" || len(journal.Files) > 100000 || len(journal.Stale) > 100000 {
		return publishJournal{}, false, fmt.Errorf("published journal is invalid")
	}
	seen := map[string]bool{}
	for _, group := range [][]managedFile{journal.Files, journal.Stale} {
		for _, item := range group {
			key := canonicalPublishKey(item.Path)
			if !safePublishPath(filepath.FromSlash(item.Path)) || len(item.Path) > 4096 || len(item.Hash) != 64 || seen[key] {
				return publishJournal{}, false, fmt.Errorf("published journal is invalid")
			}
			seen[key] = true
		}
	}
	return journal, true, nil
}

func savePublishJournal(root string, journal publishJournal) error {
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	if len(data) > maxPublishStateBytes {
		return fmt.Errorf("published journal is too large")
	}
	return atomicWrite(publishJournalPath(root), append(data, '\n'))
}

func readBoundedState(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, fmt.Errorf("state is invalid")
	}
	return data, nil
}
func decodeStrict(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("extra state")
	}
	return nil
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
