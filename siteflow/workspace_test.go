package siteflow

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOutputLockIsExclusiveAndStaleFailsClosed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	first, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := acquireOutputLock(root); err == nil || !strings.Contains(err.Error(), "remove the stale lock") {
		t.Fatalf("second lock error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireOutputLock(root); err != nil {
		t.Fatalf("lock after release: %v", err)
	}
}

func TestOutputLockSerializesSameOutputWhileDifferentOutputProceeds(t *testing.T) {
	root := filepath.Join(t.TempDir(), "same")
	other := filepath.Join(filepath.Dir(root), "other")
	first, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, candidate := range []string{root, other} {
		candidate := candidate
		wg.Add(1)
		go func() {
			defer wg.Done()
			lock, err := acquireOutputLock(candidate)
			if err == nil {
				defer lock.Close()
			}
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	var locked, acquired int
	for err := range results {
		if err == nil {
			acquired++
		} else if strings.Contains(err.Error(), "locked") {
			locked++
		}
	}
	if acquired != 1 || locked != 1 {
		t.Fatalf("acquired/locked=%d/%d", acquired, locked)
	}
}

func TestWorkspaceMarkerStrictlyRejectsUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workflow.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"seed":"https://example.test/","capture_fingerprint":"x","unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkspaceMarker(path); err == nil {
		t.Fatal("marker with unknown fields was accepted")
	}
}
