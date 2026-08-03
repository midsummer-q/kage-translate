package siteflow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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
const maxManagedPublishFileBytes = 64 << 20

type managedFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

type expectedPublishedState struct {
	Missing bool   `json:"missing"`
	Hash    string `json:"hash,omitempty"`
}

type publishJournalFile struct {
	Path        string                 `json:"path"`
	ExpectedOld expectedPublishedState `json:"expected_old"`
	NewHash     string                 `json:"new_hash"`
}

type publishJournal struct {
	SchemaVersion int                  `json:"schema_version"`
	Phase         string               `json:"phase"`
	Files         []publishJournalFile `json:"files"`
	Stale         []managedFile        `json:"stale"`
}

// publishFault is test-only fault injection at durable transaction boundaries.
var publishFault func(string) error

// publishMutationHook is test-only injection after an item's public state has
// been inspected and immediately before its mutation primitive is attempted.
var publishMutationHook func(operation, path string) error

// publishLink is replaceable only by tests that exercise no-replace link
// capability and recovery failures.
var publishLink = os.Link

// publishMirror atomically copies translated public files without exposing
// workflow metadata. Failed HTML pages are removed only as verified files.
func publishMirror(staging, publicRoot string, failed map[string]bool) error {
	if err := ensureExistingRealDir(staging); err != nil {
		return err
	}
	if err := ensureExistingRealDir(publicRoot); err != nil {
		return err
	}
	caseInsensitive, err := detectFilesystemCaseMode(publicRoot)
	if err != nil {
		return err
	}
	if err := rejectLegacyPublicTranslationState(publicRoot); err != nil {
		return err
	}
	if err := recoverPublishWithMode(publicRoot, caseInsensitive); err != nil {
		return err
	}
	previous, err := loadPublishManifest(publicRoot, caseInsensitive)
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
		key := publishPathKey(relSlash, caseInsensitive)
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
	if err := validateManagedDestinations(publicRoot, previous, newFiles, caseInsensitive); err != nil {
		return err
	}
	previousByKey := managedByKey(previous.Files, caseInsensitive)
	newByKey := managedByKey(newFiles, caseInsensitive)
	stale := make([]managedFile, 0)
	for key, old := range previousByKey {
		if _, ok := newByKey[key]; !ok {
			stale = append(stale, old)
		}
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].Path < stale[j].Path })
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
	journalFiles := make([]publishJournalFile, 0, len(newFiles))
	for _, item := range newFiles {
		change := publishJournalFile{
			Path:        item.Path,
			ExpectedOld: expectedPublishedState{Missing: true},
			NewHash:     item.Hash,
		}
		if old, ok := previousByKey[publishPathKey(item.Path, caseInsensitive)]; ok {
			change.ExpectedOld = expectedPublishedState{Hash: old.Hash}
		}
		journalFiles = append(journalFiles, change)
	}
	journal := publishJournal{SchemaVersion: 2, Phase: "prepared", Files: journalFiles, Stale: stale}
	if err := savePublishJournal(publicRoot, journal, caseInsensitive); err != nil {
		return err
	}
	if publishFault != nil {
		if err := publishFault("journal"); err != nil {
			return err
		}
	}
	return applyPublishJournal(publicRoot, journal, caseInsensitive)
}

func publishTransactionRoot(root string) string { return filepath.Join(root, ".kage", "publish-tx") }
func publishJournalPath(root string) string {
	return filepath.Join(root, ".kage", "publish-journal.json")
}

func recoverPublish(root string) error {
	caseInsensitive, err := detectFilesystemCaseMode(root)
	if err != nil {
		return err
	}
	return recoverPublishWithMode(root, caseInsensitive)
}

func recoverPublishWithMode(root string, caseInsensitive bool) error {
	journal, exists, err := loadPublishJournal(root, caseInsensitive)
	if err != nil || !exists {
		return err
	}
	return applyPublishJournal(root, journal, caseInsensitive)
}

func applyPublishJournal(root string, journal publishJournal, caseInsensitive bool) error {
	txRoot := publishTransactionRoot(root)
	if err := validatePublishJournal(journal, caseInsensitive); err != nil {
		return fmt.Errorf("published journal is invalid")
	}
	preparedRoot := filepath.Join(txRoot, "files")
	for _, item := range journal.Files {
		if err := inspectManagedPublishParents(preparedRoot, item.Path, false); err != nil {
			return fmt.Errorf("publish transaction is invalid")
		}
		source := filepath.Join(preparedRoot, filepath.FromSlash(item.Path))
		if hash, err := fileHash(source); err != nil || hash != item.NewHash {
			return fmt.Errorf("publish transaction is invalid")
		}
		quarantined := publishQuarantineFile(txRoot, "current", item.Path)
		if exists, err := regularFileExists(quarantined); err != nil {
			return fmt.Errorf("publish quarantine is invalid")
		} else if exists {
			continue
		}
		destination := filepath.Join(root, filepath.FromSlash(item.Path))
		if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
			return err
		}
		destinationHash, missing, err := publishedFileHash(destination)
		if err != nil {
			return err
		}
		if !missing && destinationHash == item.NewHash {
			continue
		}
		if item.ExpectedOld.Missing {
			if !missing {
				return fmt.Errorf("published destination changed during recovery")
			}
		} else if missing || destinationHash != item.ExpectedOld.Hash {
			return fmt.Errorf("published destination changed during recovery")
		}
	}
	for _, item := range journal.Stale {
		if _, err := inspectManagedPublishedFileForRemoval(root, item); err != nil {
			return err
		}
	}
	if err := rollbackHistoricalPublishQuarantines(root, txRoot, journal); err != nil {
		return err
	}
	if len(journal.Files)+len(journal.Stale) > 0 {
		if err := verifyPublishHardLinkCapability(txRoot); err != nil {
			return err
		}
	}
	for _, item := range journal.Files {
		if err := applyCurrentJournalFile(root, txRoot, item); err != nil {
			return err
		}
		if publishFault != nil {
			if err := publishFault("apply:" + item.Path); err != nil {
				return err
			}
		}
	}
	if publishFault != nil {
		if err := publishFault("apply"); err != nil {
			return err
		}
	}
	for _, item := range journal.Stale {
		if err := applyStaleJournalFile(root, txRoot, item); err != nil {
			return err
		}
		if publishFault != nil {
			if err := publishFault("delete:" + item.Path); err != nil {
				return err
			}
		}
	}
	if publishFault != nil {
		if err := publishFault("delete"); err != nil {
			return err
		}
	}
	manifestFiles := make([]managedFile, 0, len(journal.Files))
	for _, item := range journal.Files {
		manifestFiles = append(manifestFiles, managedFile{Path: item.Path, Hash: item.NewHash})
	}
	if err := savePublishManifest(root, publishManifest{SchemaVersion: 2, Files: manifestFiles}, caseInsensitive); err != nil {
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

func rollbackHistoricalPublishQuarantines(root, txRoot string, journal publishJournal) error {
	for _, item := range journal.Files {
		quarantined := publishQuarantineFile(txRoot, "current", item.Path)
		exists, err := regularFileExists(quarantined)
		if err != nil {
			return fmt.Errorf("historical publish quarantine rollback failed")
		}
		if !exists {
			continue
		}
		if item.ExpectedOld.Missing {
			return fmt.Errorf("historical publish quarantine is inconsistent")
		}
		quarantinedHash, err := fileHash(quarantined)
		if err != nil {
			return fmt.Errorf("historical publish quarantine rollback failed")
		}
		destination := filepath.Join(root, filepath.FromSlash(item.Path))
		destinationHash, missing, err := publishedFileHash(destination)
		if err != nil {
			return fmt.Errorf("historical publish quarantine rollback failed")
		}
		if quarantinedHash == item.NewHash {
			if missing {
				if err := restoreQuarantinedNoReplace(root, quarantined, item.Path); err != nil {
					return fmt.Errorf("historical publish quarantine rollback failed")
				}
				continue
			}
			if destinationHash != item.NewHash {
				return fmt.Errorf("historical publish quarantine rollback failed")
			}
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("historical publish quarantine rollback failed")
			}
			continue
		}
		if quarantinedHash != item.ExpectedOld.Hash {
			return fmt.Errorf("historical publish quarantine rollback failed")
		}
		if missing {
			if err := restoreQuarantinedNoReplace(root, quarantined, item.Path); err != nil {
				return fmt.Errorf("historical publish quarantine rollback failed")
			}
			continue
		}
		if destinationHash == item.ExpectedOld.Hash {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("historical publish quarantine rollback failed")
			}
			continue
		}
		if destinationHash != item.NewHash {
			return fmt.Errorf("historical publish quarantine rollback failed")
		}
	}
	for _, item := range journal.Stale {
		quarantined := publishQuarantineFile(txRoot, "stale", item.Path)
		exists, err := regularFileExists(quarantined)
		if err != nil {
			return fmt.Errorf("historical stale quarantine rollback failed")
		}
		if !exists {
			continue
		}
		quarantinedHash, err := fileHash(quarantined)
		if err != nil || quarantinedHash != item.Hash {
			return fmt.Errorf("historical stale quarantine rollback failed")
		}
		destination := filepath.Join(root, filepath.FromSlash(item.Path))
		destinationHash, missing, err := publishedFileHash(destination)
		if err != nil {
			return fmt.Errorf("historical stale quarantine rollback failed")
		}
		if missing {
			if err := restoreQuarantinedNoReplace(root, quarantined, item.Path); err != nil {
				return fmt.Errorf("historical stale quarantine rollback failed")
			}
			continue
		}
		if destinationHash != item.Hash {
			return fmt.Errorf("historical stale quarantine rollback failed")
		}
		if err := os.Remove(quarantined); err != nil {
			return fmt.Errorf("historical stale quarantine rollback failed")
		}
	}
	return nil
}

func applyCurrentJournalFile(root, txRoot string, item publishJournalFile) error {
	prepared := filepath.Join(txRoot, "files", filepath.FromSlash(item.Path))
	if hash, err := fileHash(prepared); err != nil || hash != item.NewHash {
		return fmt.Errorf("publish transaction is invalid")
	}
	quarantined := publishQuarantineFile(txRoot, "current", item.Path)
	if exists, err := regularFileExists(quarantined); err != nil {
		return fmt.Errorf("publish quarantine is invalid")
	} else if exists {
		return recoverCurrentQuarantine(root, prepared, quarantined, item)
	}
	destination := filepath.Join(root, filepath.FromSlash(item.Path))
	if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
		return err
	}
	hash, missing, err := publishedFileHash(destination)
	if err != nil {
		return err
	}
	if missing {
		if !item.ExpectedOld.Missing {
			return fmt.Errorf("published destination changed during recovery")
		}
	} else if hash != item.NewHash && (item.ExpectedOld.Missing || hash != item.ExpectedOld.Hash) {
		return fmt.Errorf("published destination changed during recovery")
	}
	if err := runPublishMutationHook("current", item.Path); err != nil {
		return err
	}
	if missing {
		return publishPreparedNoReplace(root, prepared, item.Path, item.NewHash)
	}
	if err := capturePublishedFile(root, txRoot, "current", item.Path); err != nil {
		return err
	}
	capturedHash, err := fileHash(quarantined)
	if err != nil || capturedHash != item.NewHash && (item.ExpectedOld.Missing || capturedHash != item.ExpectedOld.Hash) {
		if restoreErr := restoreQuarantinedNoReplace(root, quarantined, item.Path); restoreErr != nil {
			return fmt.Errorf("published destination changed; quarantined state recovery failed")
		}
		return fmt.Errorf("published destination changed during recovery")
	}
	if err := publishPreparedNoReplace(root, prepared, item.Path, item.NewHash); err != nil {
		if restoreErr := restoreQuarantinedNoReplace(root, quarantined, item.Path); restoreErr != nil {
			return fmt.Errorf("published destination installation failed; quarantined state recovery failed")
		}
		return fmt.Errorf("published destination installation failed; original destination was restored")
	}
	if err := os.Remove(quarantined); err != nil {
		return fmt.Errorf("publish quarantine could not be released")
	}
	return nil
}

func recoverCurrentQuarantine(root, prepared, quarantined string, item publishJournalFile) error {
	if item.ExpectedOld.Missing {
		return fmt.Errorf("publish quarantine is inconsistent with the journal")
	}
	quarantinedHash, err := fileHash(quarantined)
	if err != nil {
		return fmt.Errorf("publish quarantine is invalid")
	}
	destination := filepath.Join(root, filepath.FromSlash(item.Path))
	if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
		return err
	}
	destinationHash, missing, err := publishedFileHash(destination)
	if err != nil {
		return err
	}
	allowed := quarantinedHash == item.NewHash || quarantinedHash == item.ExpectedOld.Hash
	if !allowed {
		if missing || sameRegularFile(quarantined, destination) {
			if restoreErr := restoreQuarantinedNoReplace(root, quarantined, item.Path); restoreErr != nil {
				return fmt.Errorf("published destination changed; quarantined state recovery failed")
			}
		} else if destinationHash == quarantinedHash {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
		}
		return fmt.Errorf("published destination changed during recovery")
	}
	if !missing && destinationHash == item.NewHash {
		if err := os.Remove(quarantined); err != nil {
			return fmt.Errorf("publish quarantine could not be released")
		}
		return nil
	}
	if !missing {
		if quarantinedHash == item.ExpectedOld.Hash && destinationHash == quarantinedHash {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
			return fmt.Errorf("publish recovery requires another retry")
		}
		if sameRegularFile(quarantined, destination) {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
			return fmt.Errorf("publish recovery requires another retry")
		}
		return fmt.Errorf("published destination changed during recovery")
	}
	if quarantinedHash == item.NewHash {
		return restoreQuarantinedNoReplace(root, quarantined, item.Path)
	}
	if err := runPublishMutationHook("current", item.Path); err != nil {
		return err
	}
	if err := publishPreparedNoReplace(root, prepared, item.Path, item.NewHash); err != nil {
		return err
	}
	if err := os.Remove(quarantined); err != nil {
		return fmt.Errorf("publish quarantine could not be released")
	}
	return nil
}

func applyStaleJournalFile(root, txRoot string, item managedFile) error {
	quarantined := publishQuarantineFile(txRoot, "stale", item.Path)
	if exists, err := regularFileExists(quarantined); err != nil {
		return fmt.Errorf("publish quarantine is invalid")
	} else if exists {
		return recoverStaleQuarantine(root, quarantined, item)
	}
	exists, err := inspectManagedPublishedFileForRemoval(root, item)
	if err != nil || !exists {
		return err
	}
	if err := runPublishMutationHook("stale", item.Path); err != nil {
		return err
	}
	if err := capturePublishedFile(root, txRoot, "stale", item.Path); err != nil {
		return err
	}
	capturedHash, err := fileHash(quarantined)
	if err != nil || capturedHash != item.Hash {
		if restoreErr := restoreQuarantinedNoReplace(root, quarantined, item.Path); restoreErr != nil {
			return fmt.Errorf("stale file changed; quarantined state recovery failed")
		}
		return fmt.Errorf("stale managed published file was modified")
	}
	if err := os.Remove(quarantined); err != nil {
		return fmt.Errorf("publish quarantine could not be released")
	}
	return nil
}

func recoverStaleQuarantine(root, quarantined string, item managedFile) error {
	quarantinedHash, err := fileHash(quarantined)
	if err != nil {
		return fmt.Errorf("publish quarantine is invalid")
	}
	destination := filepath.Join(root, filepath.FromSlash(item.Path))
	if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
		return err
	}
	_, missing, err := publishedFileHash(destination)
	if err != nil {
		return err
	}
	if quarantinedHash != item.Hash {
		if missing || sameRegularFile(quarantined, destination) {
			if restoreErr := restoreQuarantinedNoReplace(root, quarantined, item.Path); restoreErr != nil {
				return fmt.Errorf("stale file changed; quarantined state recovery failed")
			}
		} else if destinationHash, hashErr := fileHash(destination); hashErr == nil && destinationHash == quarantinedHash {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
		}
		return fmt.Errorf("stale managed published file was modified")
	}
	if !missing {
		if destinationHash, hashErr := fileHash(destination); hashErr == nil && destinationHash == quarantinedHash {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
			return fmt.Errorf("publish recovery requires another retry")
		}
		if sameRegularFile(quarantined, destination) {
			if err := os.Remove(quarantined); err != nil {
				return fmt.Errorf("publish quarantine could not be released")
			}
			return fmt.Errorf("publish recovery requires another retry")
		}
		return fmt.Errorf("stale managed published file changed during recovery")
	}
	if err := os.Remove(quarantined); err != nil {
		return fmt.Errorf("publish quarantine could not be released")
	}
	return nil
}

func publishQuarantineFile(txRoot, kind, path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(txRoot, "quarantine", kind, hex.EncodeToString(sum[:]), "held")
}

func capturePublishedFile(root, txRoot, kind, rel string) error {
	quarantined := publishQuarantineFile(txRoot, kind, rel)
	if err := ensureRealDir(filepath.Dir(quarantined), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(quarantined); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("publish quarantine is not empty")
	}
	if err := inspectManagedPublishParents(root, rel, false); err != nil {
		return err
	}
	destination := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(destination)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("published destination changed during recovery")
	}
	if err := os.Rename(destination, quarantined); err != nil {
		return fmt.Errorf("published destination could not be quarantined")
	}
	if exists, err := regularFileExists(quarantined); err != nil || !exists {
		return fmt.Errorf("publish quarantine is invalid")
	}
	return nil
}

func publishPreparedNoReplace(root, prepared, rel, expectedHash string) error {
	if hash, err := fileHash(prepared); err != nil || hash != expectedHash {
		return fmt.Errorf("publish transaction is invalid")
	}
	if err := ensureManagedPublishParentDirectories(root, rel); err != nil {
		return err
	}
	destination := filepath.Join(root, filepath.FromSlash(rel))
	if _, err := os.Lstat(destination); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("published destination changed during recovery")
	}
	if err := publishLink(prepared, destination); err != nil {
		return fmt.Errorf("published destination could not be linked without replacement")
	}
	if !sameRegularFile(prepared, destination) {
		return fmt.Errorf("published destination could not be verified")
	}
	if err := inspectManagedPublishParents(root, rel, false); err != nil {
		return err
	}
	if hash, err := fileHash(destination); err != nil || hash != expectedHash {
		return fmt.Errorf("published destination could not be verified")
	}
	return nil
}

func restoreQuarantinedNoReplace(root, quarantined, rel string) error {
	quarantinedHash, err := fileHash(quarantined)
	if err != nil {
		return fmt.Errorf("quarantined user state recovery failed")
	}
	if err := ensureManagedPublishParentDirectories(root, rel); err != nil {
		return fmt.Errorf("quarantined user state recovery failed")
	}
	destination := filepath.Join(root, filepath.FromSlash(rel))
	if _, err := os.Lstat(destination); err == nil {
		if !sameRegularFile(quarantined, destination) {
			return fmt.Errorf("quarantined user state recovery failed: destination is occupied")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("quarantined user state recovery failed")
	} else if linkErr := publishLink(quarantined, destination); linkErr != nil {
		if copyErr := copyRegularFileNoReplace(quarantined, destination, quarantinedHash); copyErr != nil {
			return fmt.Errorf("quarantined user state recovery failed")
		}
	}
	if hash, err := fileHash(destination); err != nil || hash != quarantinedHash {
		return fmt.Errorf("quarantined user state recovery failed verification")
	}
	if err := os.Remove(quarantined); err != nil {
		return fmt.Errorf("publish quarantine could not be released")
	}
	return nil
}

func verifyPublishHardLinkCapability(txRoot string) error {
	dir := filepath.Join(txRoot, "link-capability")
	if err := ensureRealDir(dir, 0o700); err != nil {
		return fmt.Errorf("publish no-replace link capability could not be verified")
	}
	source, err := os.CreateTemp(dir, "source-*.tmp")
	if err != nil {
		return fmt.Errorf("publish no-replace link capability could not be verified")
	}
	sourcePath := source.Name()
	linkedPath := sourcePath + ".capability-link"
	defer os.Remove(sourcePath)
	defer os.Remove(linkedPath)
	if _, err := source.Write([]byte("kage-link-capability")); err != nil || source.Chmod(0o600) != nil || source.Sync() != nil || source.Close() != nil {
		_ = source.Close()
		return fmt.Errorf("publish no-replace link capability could not be verified")
	}
	if err := publishLink(sourcePath, linkedPath); err != nil || !sameRegularFile(sourcePath, linkedPath) {
		return fmt.Errorf("publish filesystem does not support required no-replace links")
	}
	if err := os.Remove(linkedPath); err != nil {
		return fmt.Errorf("publish no-replace link capability cleanup failed")
	}
	if err := os.Remove(sourcePath); err != nil {
		return fmt.Errorf("publish no-replace link capability cleanup failed")
	}
	return nil
}

func copyRegularFileNoReplace(source, destination, expectedHash string) error {
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxManagedPublishFileBytes {
		return fmt.Errorf("quarantined source is unsafe")
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("quarantined source could not be read")
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("restored destination could not be created without replacement")
	}
	createdInfo, statErr := output.Stat()
	cleanup := func() {
		_ = output.Close()
		current, currentErr := os.Lstat(destination)
		if statErr == nil && currentErr == nil && os.SameFile(createdInfo, current) {
			_ = os.Remove(destination)
		}
	}
	written, copyErr := io.Copy(output, io.LimitReader(input, maxManagedPublishFileBytes+1))
	if copyErr != nil || written > maxManagedPublishFileBytes {
		cleanup()
		return fmt.Errorf("restored destination could not be copied")
	}
	if err := output.Chmod(0o644); err != nil || output.Sync() != nil || output.Close() != nil {
		cleanup()
		return fmt.Errorf("restored destination could not be committed")
	}
	if hash, err := fileHash(destination); err != nil || hash != expectedHash {
		cleanup()
		return fmt.Errorf("restored destination could not be verified")
	}
	return nil
}

func ensureManagedPublishParentDirectories(root, rel string) error {
	if !validManagedPublishPath(rel) {
		return fmt.Errorf("published path is unsafe")
	}
	cursor := root
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		cursor = filepath.Join(cursor, filepath.FromSlash(part))
		info, err := os.Lstat(cursor)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(cursor, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("published directory could not be created")
			}
			info, err = os.Lstat(cursor)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("published path is unsafe")
		}
	}
	return inspectManagedPublishParents(root, rel, false)
}

func regularFileExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("file is unsafe")
	}
	return true, nil
}

func sameRegularFile(left, right string) bool {
	leftInfo, leftErr := os.Lstat(left)
	rightInfo, rightErr := os.Lstat(right)
	return leftErr == nil && rightErr == nil && leftInfo.Mode().IsRegular() && rightInfo.Mode().IsRegular() && leftInfo.Mode()&os.ModeSymlink == 0 && rightInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(leftInfo, rightInfo)
}

func runPublishMutationHook(operation, path string) error {
	if publishMutationHook == nil {
		return nil
	}
	return publishMutationHook(operation, path)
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
	if _, err := io.Copy(temp, input); err != nil {
		_ = temp.Close()
		return fmt.Errorf("publish transaction could not be staged")
	}
	if err := temp.Chmod(0o644); err != nil || temp.Sync() != nil || temp.Close() != nil {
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

func publishPathKey(path string, caseInsensitive bool) string {
	key := filepath.ToSlash(path)
	if caseInsensitive {
		return filesystemCaseOwnershipKey(key, true)
	}
	return key
}

func managedByKey(items []managedFile, caseInsensitive bool) map[string]managedFile {
	out := make(map[string]managedFile, len(items))
	for _, item := range items {
		out[publishPathKey(item.Path, caseInsensitive)] = item
	}
	return out
}

func fileHash(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxManagedPublishFileBytes {
		return "", fmt.Errorf("published file could not be hashed")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("published file could not be hashed")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return "", fmt.Errorf("published file could not be hashed")
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, maxManagedPublishFileBytes+1))
	if err != nil || written > maxManagedPublishFileBytes {
		return "", fmt.Errorf("published file could not be hashed")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func publishedFileHash(path string) (string, bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", true, nil
	} else if err != nil {
		return "", false, fmt.Errorf("published destination could not be inspected")
	}
	hash, err := fileHash(path)
	if err != nil {
		return "", false, fmt.Errorf("published destination is unsafe")
	}
	return hash, false, nil
}

func validateManagedDestinations(root string, previous publishManifest, current []managedFile, caseInsensitive bool) error {
	old := managedByKey(previous.Files, caseInsensitive)
	for _, item := range previous.Files {
		if err := inspectManagedPublishParents(root, item.Path, false); err != nil {
			return fmt.Errorf("managed public file was modified")
		}
		if hash, err := fileHash(filepath.Join(root, filepath.FromSlash(item.Path))); err != nil || hash != item.Hash {
			return fmt.Errorf("managed public file was modified")
		}
	}
	for _, item := range current {
		if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
			return err
		}
		path := filepath.Join(root, filepath.FromSlash(item.Path))
		if _, err := os.Lstat(path); err == nil {
			if _, ok := old[publishPathKey(item.Path, caseInsensitive)]; !ok {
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

func loadPublishManifest(root string, caseInsensitive bool) (publishManifest, error) {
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
	manifest := publishManifest{SchemaVersion: 2, Files: make([]managedFile, 0)}
	if raw.SchemaVersion == 1 {
		var paths []string
		if decodeStrict(raw.Files, &paths) != nil || paths == nil || len(paths) > 100000 {
			return publishManifest{}, fmt.Errorf("published manifest is invalid")
		}
		seen := make(map[string]bool, len(paths))
		for _, path := range paths {
			key := publishPathKey(path, caseInsensitive)
			if !validManagedPublishPath(path) || seen[key] {
				return publishManifest{}, fmt.Errorf("published manifest contains an unsafe path")
			}
			seen[key] = true
		}
		for _, path := range paths {
			if parentErr := inspectManagedPublishParents(root, path, false); parentErr != nil {
				return publishManifest{}, fmt.Errorf("published manifest is invalid")
			}
			hash, hashErr := fileHash(filepath.Join(root, filepath.FromSlash(path)))
			if hashErr != nil {
				return publishManifest{}, fmt.Errorf("published manifest is invalid")
			}
			manifest.Files = append(manifest.Files, managedFile{Path: path, Hash: hash})
		}
	} else {
		if decodeStrict(raw.Files, &manifest.Files) != nil || manifest.Files == nil {
			return publishManifest{}, fmt.Errorf("published manifest is invalid")
		}
	}
	if err := validatePublishManifest(manifest, caseInsensitive); err != nil {
		return publishManifest{}, err
	}
	return manifest, nil
}

func savePublishManifest(root string, manifest publishManifest, caseInsensitive bool) error {
	if err := validatePublishManifest(manifest, caseInsensitive); err != nil {
		return err
	}
	data, err := marshalPublishState(manifest)
	if err != nil {
		return err
	}
	return atomicWrite(publishManifestPath(root), data)
}

func loadPublishJournal(root string, caseInsensitive bool) (publishJournal, bool, error) {
	data, err := readBoundedState(publishJournalPath(root), maxPublishStateBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return publishJournal{}, false, nil
	}
	if err != nil {
		return publishJournal{}, false, fmt.Errorf("published journal could not be read")
	}
	var version struct {
		SchemaVersion int `json:"schema_version"`
	}
	if json.Unmarshal(data, &version) != nil || version.SchemaVersion == 1 {
		return publishJournal{}, false, fmt.Errorf("published journal schema cannot be recovered safely")
	}
	var journal publishJournal
	if decodeStrict(data, &journal) != nil || validatePublishJournal(journal, caseInsensitive) != nil {
		return publishJournal{}, false, fmt.Errorf("published journal is invalid")
	}
	return journal, true, nil
}

func savePublishJournal(root string, journal publishJournal, caseInsensitive bool) error {
	if err := validatePublishJournal(journal, caseInsensitive); err != nil {
		return fmt.Errorf("published journal is invalid")
	}
	data, err := marshalPublishState(journal)
	if err != nil {
		return err
	}
	return atomicWrite(publishJournalPath(root), data)
}

func validatePublishManifest(manifest publishManifest, caseInsensitive bool) error {
	if manifest.SchemaVersion != 2 || manifest.Files == nil || len(manifest.Files) > 100000 {
		return fmt.Errorf("published manifest is invalid")
	}
	seen := make(map[string]bool, len(manifest.Files))
	for _, item := range manifest.Files {
		key := publishPathKey(item.Path, caseInsensitive)
		if !validManagedPublishPath(item.Path) || !validSHA256(item.Hash) || seen[key] {
			return fmt.Errorf("published manifest contains an unsafe path")
		}
		seen[key] = true
	}
	return nil
}

func validatePublishJournal(journal publishJournal, caseInsensitive bool) error {
	if journal.SchemaVersion != 2 || journal.Phase != "prepared" || journal.Files == nil || journal.Stale == nil || len(journal.Files) > 100000 || len(journal.Stale) > 100000 {
		return fmt.Errorf("published journal is invalid")
	}
	seen := make(map[string]bool, len(journal.Files)+len(journal.Stale))
	for _, item := range journal.Files {
		key := publishPathKey(item.Path, caseInsensitive)
		expectedValid := item.ExpectedOld.Missing && item.ExpectedOld.Hash == "" || !item.ExpectedOld.Missing && validSHA256(item.ExpectedOld.Hash)
		if !validManagedPublishPath(item.Path) || !validSHA256(item.NewHash) || !expectedValid || seen[key] {
			return fmt.Errorf("published journal is invalid")
		}
		seen[key] = true
	}
	for _, item := range journal.Stale {
		key := publishPathKey(item.Path, caseInsensitive)
		if !validManagedPublishPath(item.Path) || !validSHA256(item.Hash) || seen[key] {
			return fmt.Errorf("published journal is invalid")
		}
		seen[key] = true
	}
	return nil
}

func validManagedPublishPath(path string) bool {
	if path == "" || len(path) > 4096 || strings.Contains(path, "\\") || strings.ContainsRune(path, 0) || strings.HasPrefix(path, "/") {
		return false
	}
	if len(path) >= 2 && path[1] == ':' {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return safePublishPath(filepath.FromSlash(path))
}

func validSHA256(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}

func marshalPublishState(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return appendPublishStateNewline(data, maxPublishStateBytes)
}

func appendPublishStateNewline(data []byte, limit int64) ([]byte, error) {
	if int64(len(data))+1 > limit {
		return nil, fmt.Errorf("published state is too large")
	}
	out := make([]byte, len(data)+1)
	copy(out, data)
	out[len(data)] = '\n'
	return out, nil
}

func readBoundedState(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > limit {
		return nil, fmt.Errorf("state is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, fmt.Errorf("state is invalid")
	}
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

func inspectManagedPublishedFileForRemoval(root string, item managedFile) (bool, error) {
	if !validManagedPublishPath(item.Path) || !validSHA256(item.Hash) {
		return false, fmt.Errorf("published manifest contains an unsafe path")
	}
	if err := inspectManagedPublishParents(root, item.Path, true); err != nil {
		return false, fmt.Errorf("stale managed published file is unsafe")
	}
	path := filepath.Join(root, filepath.FromSlash(item.Path))
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("stale managed published file is unsafe")
	}
	hash, err := fileHash(path)
	if err != nil || hash != item.Hash {
		return false, fmt.Errorf("stale managed published file was modified")
	}
	return true, nil
}

func inspectManagedPublishParents(root, rel string, allowMissing bool) error {
	if !validManagedPublishPath(rel) {
		return fmt.Errorf("published path is unsafe")
	}
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("published path is unsafe")
	}
	parts := strings.Split(rel, "/")
	cursor := root
	for _, part := range parts[:len(parts)-1] {
		cursor = filepath.Join(cursor, filepath.FromSlash(part))
		info, err := os.Lstat(cursor)
		if errors.Is(err, fs.ErrNotExist) && allowMissing {
			return nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("published path is unsafe")
		}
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
