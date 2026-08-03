package siteflow

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const maxWorkspaceStateBytes = 64 << 10

type outputLock struct {
	path   string
	closed bool
}

type filesystemCaseProbe func(string) (bool, error)

// detectFilesystemCaseMode reports the semantics of the output's filesystem
// using a short-lived probe in the private .kage directory.
func detectFilesystemCaseMode(publicRoot string) (bool, error) {
	return detectFilesystemCaseModeWithProbe(publicRoot, probeFilesystemCaseMode)
}

func detectFilesystemCaseModeWithProbe(publicRoot string, probe filesystemCaseProbe) (bool, error) {
	if probe == nil {
		return false, errors.New("workflow filesystem case mode could not be detected")
	}
	probeDir, cleanup, err := outputPrivateCaseProbeDirectory(publicRoot)
	if err != nil {
		return false, errors.New("workflow filesystem case mode could not be detected")
	}
	caseInsensitive, err := probe(probeDir)
	cleanupErr := cleanup()
	if err != nil || cleanupErr != nil {
		return false, errors.New("workflow filesystem case mode could not be detected")
	}
	return caseInsensitive, nil
}

func outputPrivateCaseProbeDirectory(publicRoot string) (string, func() error, error) {
	abs, err := filepath.Abs(publicRoot)
	if err != nil {
		return "", nil, err
	}
	abs = filepath.Clean(abs)
	if err := requireRealDirectoryChain(abs); err != nil {
		return "", nil, err
	}

	private := filepath.Join(abs, ".kage")
	created := false
	info, err := os.Lstat(private)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(private, 0o700); err != nil {
			return "", nil, err
		}
		created = true
		info, err = os.Lstat(private)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		if created {
			_ = os.Remove(private)
		}
		return "", nil, errors.New("unsafe private output path")
	}
	if err := requireRealDirectoryChain(private); err != nil {
		if created {
			_ = os.Remove(private)
		}
		return "", nil, err
	}
	cleanup := func() error { return nil }
	if created {
		cleanup = func() error {
			if err := os.Remove(private); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.New("temporary private probe directory could not be cleaned")
			}
			return nil
		}
	}
	return private, cleanup, nil
}

// outputExternalDirectory returns a real existing directory outside publicRoot.
// An existing output uses its parent; a missing nested output uses its nearest
// existing ancestor and no missing path component is created.
func outputExternalDirectory(publicRoot string) (string, string, error) {
	abs, err := filepath.Abs(publicRoot)
	if err != nil {
		return "", "", err
	}
	abs = filepath.Clean(abs)
	cursor := abs
	rootExists := false
	for {
		info, statErr := os.Lstat(cursor)
		if statErr == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", "", errors.New("unsafe output path")
			}
			rootExists = cursor == abs
			break
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", "", statErr
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return "", "", errors.New("output path has no existing directory")
		}
		cursor = parent
	}

	external := cursor
	if rootExists {
		external = filepath.Dir(abs)
		if external == abs {
			return "", "", errors.New("output root has no external directory")
		}
	}
	if err := requireRealDirectoryChain(external); err != nil {
		return "", "", err
	}
	if rootExists {
		if err := requireRealDirectoryChain(abs); err != nil {
			return "", "", err
		}
	}
	return abs, external, nil
}

func requireRealDirectoryChain(path string) error {
	for cursor := filepath.Clean(path); ; cursor = filepath.Dir(cursor) {
		info, err := os.Lstat(cursor)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe output path")
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return nil
		}
	}
}

func probeFilesystemCaseMode(probeDir string) (caseInsensitive bool, resultErr error) {
	probe, err := os.CreateTemp(probeDir, ".kage-case-probe-a-*")
	if err != nil {
		return false, err
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return false, err
	}
	defer func() {
		if err := os.Remove(probePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			caseInsensitive = false
			resultErr = errors.New("filesystem case probe could not be cleaned")
		}
	}()

	original, err := os.Lstat(probePath)
	if err != nil {
		return false, err
	}
	alternateName := strings.ToUpper(filepath.Base(probePath))
	if alternateName == filepath.Base(probePath) {
		alternateName = strings.ToLower(filepath.Base(probePath))
	}
	alternate, err := os.Lstat(filepath.Join(probeDir, alternateName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !os.SameFile(original, alternate) {
		return false, errors.New("filesystem case probe collided with another file")
	}
	return true, nil
}

func filesystemCaseOwnershipKey(path string, caseInsensitive bool) string {
	if !caseInsensitive {
		return path
	}
	return strings.Map(func(value rune) rune {
		canonical := value
		for folded := unicode.SimpleFold(value); folded != value; folded = unicode.SimpleFold(folded) {
			if folded < canonical {
				canonical = folded
			}
		}
		return canonical
	}, path)
}

// acquireOutputLock serializes every mutation of one public output root. A
// lock is deliberately never auto-broken: a leftover lock is ambiguous and
// requires an explicit operator recovery after inspecting the prior process.
func acquireOutputLock(root string) (*outputLock, error) {
	return acquireOutputLockWithProbe(root, probeFilesystemCaseMode)
}

func acquireOutputLockWithProbe(root string, probe filesystemCaseProbe) (*outputLock, error) {
	if probe == nil {
		return nil, fmt.Errorf("workflow output lock could not be acquired")
	}
	abs, lockDir, err := outputExternalDirectory(root)
	if err != nil {
		return nil, fmt.Errorf("workflow output lock could not be acquired")
	}
	caseInsensitive, err := probe(lockDir)
	if err != nil {
		return nil, fmt.Errorf("workflow output lock could not be acquired")
	}
	key := filesystemCaseOwnershipKey(abs, caseInsensitive)
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(lockDir, ".kage-lock-"+fmt.Sprintf("%x", sum[:8]))
	if err := os.Mkdir(path, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("workflow output is locked; inspect the prior run and remove the stale lock")
		}
		return nil, fmt.Errorf("workflow output lock could not be acquired")
	}
	return &outputLock{path: path}, nil
}

func (l *outputLock) Close() error {
	if l == nil || l.closed {
		return nil
	}
	l.closed = true
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("workflow output lock could not be released")
	}
	return nil
}

func readWorkspaceMarker(path string) (workflowMarker, error) {
	if info, statErr := os.Lstat(path); statErr == nil && (info.Size() > maxWorkspaceStateBytes || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return workflowMarker{}, fmt.Errorf("workflow identity is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return workflowMarker{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxWorkspaceStateBytes+1))
	decoder.DisallowUnknownFields()
	var marker workflowMarker
	if err := decoder.Decode(&marker); err != nil {
		return workflowMarker{}, fmt.Errorf("workflow identity is invalid")
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return workflowMarker{}, fmt.Errorf("workflow identity is invalid")
	}
	if marker.SchemaVersion != 1 && marker.SchemaVersion != 2 {
		return workflowMarker{}, fmt.Errorf("workflow identity is invalid")
	}
	if len(marker.Seed) > 4096 || len(marker.CaptureFingerprint) > 256 {
		return workflowMarker{}, fmt.Errorf("workflow identity is invalid")
	}
	return marker, nil
}

// inspectWorkspaceIdentity is read-only and must happen while holding the
// output lock before EnsureLayout can alter an existing output.
func inspectWorkspaceIdentity(path, seed, fingerprint string) (bool, error) {
	marker, err := readWorkspaceMarker(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if marker.SchemaVersion == 1 {
		if marker.URL != seed {
			return false, errors.New("workflow output belongs to a different site")
		}
		return false, nil // legacy state is compatible but never completion-skippable.
	}
	if marker.Seed != seed {
		return false, errors.New("workflow output belongs to a different site")
	}
	if marker.CaptureFingerprint != fingerprint {
		return false, errors.New("workflow capture settings differ from the existing output")
	}
	return marker.Complete, nil
}

// claimWorkspaceIdentity performs the first mutable identity claim after the
// pre-mutation inspection. O_EXCL plus a read-back makes the winner explicit.
func claimWorkspaceIdentity(path, seed, fingerprint string) error {
	marker, err := readWorkspaceMarker(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := ensureRealDir(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		data, marshalErr := json.Marshal(workflowMarker{SchemaVersion: 2, Seed: seed, CaptureFingerprint: fingerprint})
		if marshalErr != nil {
			return marshalErr
		}
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(createErr, os.ErrExist) {
			marker, err = readWorkspaceMarker(path)
		} else if createErr == nil {
			_, writeErr := file.Write(append(data, '\n'))
			syncErr := file.Sync()
			closeErr := file.Close()
			if writeErr != nil || syncErr != nil || closeErr != nil {
				return errors.New("workflow identity could not be claimed")
			}
			marker, err = readWorkspaceMarker(path)
		} else {
			return errors.New("workflow identity could not be claimed")
		}
	}
	if err != nil {
		return err
	}
	if marker.SchemaVersion == 1 && marker.URL == seed {
		return saveWorkflowMarker(path, workflowMarker{SchemaVersion: 2, Seed: seed, CaptureFingerprint: fingerprint})
	}
	if marker.SchemaVersion != 2 || marker.Seed != seed {
		return errors.New("workflow output belongs to a different site")
	}
	if marker.CaptureFingerprint != fingerprint {
		return errors.New("workflow capture settings differ from the existing output")
	}
	return nil
}

// ensureWorkspaceIdentity remains the runner-facing name while the lock-aware
// runner performs a read-only inspection before calling this mutation step.
func ensureWorkspaceIdentity(path, seed, fingerprint string) error {
	return claimWorkspaceIdentity(path, seed, fingerprint)
}
