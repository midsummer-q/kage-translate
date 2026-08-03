package siteflow

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const maxWorkspaceStateBytes = 64 << 10

type outputLock struct {
	path   string
	closed bool
}

// acquireOutputLock serializes every mutation of one public output root. A
// lock is deliberately never auto-broken: a leftover lock is ambiguous and
// requires an explicit operator recovery after inspecting the prior process.
func acquireOutputLock(root string) (*outputLock, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workflow output lock could not be acquired")
	}
	ancestor := abs
	for {
		if info, statErr := os.Lstat(ancestor); statErr == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("workflow output lock could not be acquired")
			}
			break
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("workflow output lock could not be acquired")
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return nil, fmt.Errorf("workflow output lock could not be acquired")
		}
		ancestor = parent
	}
	sum := sha256.Sum256([]byte(abs))
	path := filepath.Join(ancestor, ".kage-lock-"+fmt.Sprintf("%x", sum[:8]))
	if err := os.Mkdir(path, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("workflow output is locked; inspect the prior run and remove the stale lock: %s", path)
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
