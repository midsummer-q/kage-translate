package siteflow

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

func snapshotOutputTree(t *testing.T, root string) []string {
	t.Helper()
	var snapshot []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := fmt.Sprintf("%s|%s|%o", filepath.ToSlash(rel), info.Mode().Type(), info.Mode().Perm())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item += "|" + string(data)
		}
		snapshot = append(snapshot, item)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(snapshot)
	return snapshot
}

func requireSameSnapshot(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("output tree changed\nwant:\n%s\ngot:\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
}

func TestOutputLockIsExclusiveAndStaleFailsClosed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	first, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := acquireOutputLock(root); err == nil || !strings.Contains(err.Error(), "remove the stale lock") {
		t.Fatalf("second lock error = %v", err)
	} else if strings.Contains(err.Error(), filepath.Dir(root)) {
		t.Fatalf("stale lock error exposed an absolute path: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireOutputLock(root); err != nil {
		t.Fatalf("lock after release: %v", err)
	}
}

func TestOutputLockCaseAliasesAreExclusiveOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows case-alias regression")
	}
	root := filepath.Join(t.TempDir(), "MixedCaseOutput")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	first, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	second, err := acquireOutputLock(strings.ToUpper(root))
	if second != nil {
		_ = second.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("case alias lock error = %v", err)
	}
}

func TestFilesystemCaseOwnershipKeyUsesStableUnicodeFold(t *testing.T) {
	for _, pair := range [][2]string{
		{"Dir/S.html", "dir/ſ.HTML"},
		{"Dir/Σ.html", "dir/ς.HTML"},
		{"Dir/K.html", "dir/K.HTML"},
	} {
		if !strings.EqualFold(pair[0], pair[1]) {
			t.Fatalf("test pair is not case-fold equivalent: %q/%q", pair[0], pair[1])
		}
		if got, want := filesystemCaseOwnershipKey(pair[0], true), filesystemCaseOwnershipKey(pair[1], true); got != want {
			t.Fatalf("case-insensitive keys differ for %q/%q: %q/%q", pair[0], pair[1], got, want)
		}
		if got, want := filesystemCaseOwnershipKey(pair[0], false), filesystemCaseOwnershipKey(pair[1], false); got == want {
			t.Fatalf("case-sensitive keys were folded for %q/%q", pair[0], pair[1])
		}
	}
}

func TestOutputLockForExistingOutputLivesOutsidePublicRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "output")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "user.txt"), []byte("preserve me"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := snapshotOutputTree(t, root)

	lock, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(lock.path) != parent {
		_ = lock.Close()
		t.Fatalf("lock path = %q, want parent %q", lock.path, parent)
	}
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
}

func TestOutputLockForMissingNestedOutputDoesNotCreateOutputParents(t *testing.T) {
	ancestor := t.TempDir()
	root := filepath.Join(ancestor, "missing", "nested", "output")
	lock, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if filepath.Dir(lock.path) != ancestor {
		t.Fatalf("lock path = %q, want ancestor %q", lock.path, ancestor)
	}
	if _, err := os.Lstat(filepath.Join(ancestor, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing output parent was created: %v", err)
	}
}

func TestIdentityMismatchWhileLockedDoesNotMutateExistingOutput(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "output")
	private := filepath.Join(root, ".kage")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(private, "workflow.json")
	if err := os.WriteFile(marker, []byte(`{"schema_version":2,"seed":"https://first.example/","capture_fingerprint":"capture-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "user.txt"), []byte("preserve me"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := snapshotOutputTree(t, root)

	lock, err := acquireOutputLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inspectWorkspaceIdentity(marker, "https://second.example/", "capture-a"); err == nil || !strings.Contains(err.Error(), "different site") {
		_ = lock.Close()
		t.Fatalf("identity error = %v", err)
	}
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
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

func TestDetectFilesystemCaseModeUsesPrivateDirectoryAndInjectedMode(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "output")
	private := filepath.Join(root, ".kage")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	wantTree := snapshotOutputTree(t, root)
	for _, wantMode := range []bool{false, true} {
		called := false
		gotMode, err := detectFilesystemCaseModeWithProbe(root, func(probeDir string) (bool, error) {
			called = true
			if probeDir != private {
				t.Fatalf("publish probe dir = %q, want private dir %q (parent %q)", probeDir, private, parent)
			}
			return wantMode, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !called || gotMode != wantMode {
			t.Fatalf("called/mode = %t/%t, want true/%t", called, gotMode, wantMode)
		}
		requireSameSnapshot(t, snapshotOutputTree(t, root), wantTree)
	}
}

func TestOutputLockCaseProbeUsesNearestExistingAncestorWithoutCreatingOutput(t *testing.T) {
	ancestor := t.TempDir()
	root := filepath.Join(ancestor, "missing", "nested", "output")
	lock, err := acquireOutputLockWithProbe(root, func(probeDir string) (bool, error) {
		if probeDir != ancestor {
			t.Fatalf("lock probe dir = %q, want external ancestor %q", probeDir, ancestor)
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if filepath.Dir(lock.path) != ancestor {
		t.Fatalf("lock path = %q, want ancestor %q", lock.path, ancestor)
	}
	if _, err := os.Lstat(filepath.Join(ancestor, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing output parent was created: %v", err)
	}
}

func TestDetectFilesystemCaseModeDirectProbeCleansUpPrivateDirectory(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "output")
	private := filepath.Join(root, ".kage")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "user.txt"), []byte("preserve me"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := snapshotOutputTree(t, root)
	if _, err := detectFilesystemCaseMode(root); err != nil {
		t.Fatal(err)
	}
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
}

func TestDetectFilesystemCaseModeCleansUpTemporarilyCreatedPrivateDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, ".kage")
	gotMode, err := detectFilesystemCaseModeWithProbe(root, func(probeDir string) (bool, error) {
		if probeDir != private {
			t.Fatalf("publish probe dir = %q, want %q", probeDir, private)
		}
		if info, err := os.Lstat(probeDir); err != nil || !info.IsDir() {
			t.Fatalf("temporary private probe directory is unavailable: info=%v err=%v", info, err)
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !gotMode {
		t.Fatal("injected case-insensitive result was not returned")
	}
	if _, err := os.Lstat(private); !os.IsNotExist(err) {
		t.Fatalf("temporary private probe directory remains: %v", err)
	}
}

func TestOutputLockCaseProbeStaysOutsideExistingOutput(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "output")
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := snapshotOutputTree(t, root)
	lock, err := acquireOutputLockWithProbe(root, func(probeDir string) (bool, error) {
		if probeDir != parent {
			t.Fatalf("lock probe dir = %q, want external parent %q", probeDir, parent)
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	requireSameSnapshot(t, snapshotOutputTree(t, root), want)
}

func TestDetectFilesystemCaseModeFailsClosedForNonDirectoryPrivateRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".kage"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	if _, err := detectFilesystemCaseModeWithProbe(root, func(string) (bool, error) {
		called = true
		return false, nil
	}); err == nil {
		t.Fatal("non-directory private root was accepted")
	}
	if called {
		t.Fatal("publish probe ran for non-directory private root")
	}
}

func TestDetectFilesystemCaseModeFailsClosedBeforeProbeForNonDirectory(t *testing.T) {
	parent := t.TempDir()
	file := filepath.Join(parent, "not-a-directory")
	if err := os.WriteFile(file, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{file, filepath.Join(file, "nested", "output")} {
		called := false
		if _, err := detectFilesystemCaseModeWithProbe(root, func(string) (bool, error) {
			called = true
			return false, nil
		}); err == nil {
			t.Fatalf("non-directory root %q was accepted", root)
		}
		if called {
			t.Fatalf("probe ran for unsafe root %q", root)
		}
	}
}

func TestDetectFilesystemCaseModeFailsClosedForSymlinkedOutputPath(t *testing.T) {
	parent := t.TempDir()
	realParent := filepath.Join(parent, "real")
	realOutput := filepath.Join(realParent, "output")
	if err := os.MkdirAll(realOutput, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "linked")
	if err := os.Symlink(realParent, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	called := false
	if _, err := detectFilesystemCaseModeWithProbe(filepath.Join(link, "output"), func(string) (bool, error) {
		called = true
		return false, nil
	}); err == nil {
		t.Fatal("symlinked output path was accepted")
	}
	if called {
		t.Fatal("probe ran for symlinked output path")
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
