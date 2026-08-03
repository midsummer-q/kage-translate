package siteflow

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPublishRecoveryUsesPreparedTransactionNotChangedStaging(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	write := func(root, text string) {
		path := filepath.Join(root, "index.html")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(staging, "first")
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	write(staging, "prepared")
	publishFault = func(stage string) error {
		if stage == "apply" {
			return errors.New("injected")
		}
		return nil
	}
	defer func() { publishFault = nil }()
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("injected apply fault was ignored")
	}
	write(staging, "changed-after-crash")
	publishFault = nil
	if err := recoverPublish(public); err != nil {
		t.Fatalf("recover: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(public, "index.html"))
	if err != nil || string(data) != "prepared" {
		t.Fatalf("recovered=%q err=%v", data, err)
	}
}

func TestPublishRejectsUserCollisionAndModifiedManagedFile(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("managed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "index.html"), []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("modified managed file was overwritten")
	}
	otherStage, otherPublic := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(otherStage, "index.html"), []byte("managed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherPublic, "index.html"), []byte("user"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(otherStage, otherPublic, nil); err == nil {
		t.Fatal("user-owned collision was overwritten")
	}
}

func TestPublishFaultStagesRecoverOrLeaveNoDurableJournal(t *testing.T) {
	for _, stage := range []string{"prepare", "apply", "delete", "manifest"} {
		t.Run(stage, func(t *testing.T) {
			staging, public := t.TempDir(), t.TempDir()
			path := filepath.Join(staging, "index.html")
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := publishMirror(staging, public, nil); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			publishFault = func(got string) error {
				if got == stage {
					return errors.New("injected")
				}
				return nil
			}
			if err := publishMirror(staging, public, nil); err == nil {
				t.Fatal("fault was ignored")
			}
			publishFault = nil
			if stage == "prepare" {
				if err := publishMirror(staging, public, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := recoverPublish(public); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(public, "index.html"))
			if err != nil || string(data) != "new" {
				t.Fatalf("output=%q err=%v", data, err)
			}
			if _, err := os.Stat(publishJournalPath(public)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal remains: %v", err)
			}
		})
	}
}

func TestPublishManifestSchema1MigratesWithCurrentHashes(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishManifestPath(root), []byte(`{"schema_version":1,"files":["index.html"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := loadPublishManifest(root, false)
	if err != nil || manifest.SchemaVersion != 2 || len(manifest.Files) != 1 || manifest.Files[0].Hash == "" {
		t.Fatalf("manifest=%+v err=%v", manifest, err)
	}
}

func TestPublishRecoveryRejectsUserChangeAfterApply(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "index.html")
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishFault = func(stage string) error {
		if stage == "apply" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("apply fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(publicPath, []byte("user-after-apply"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery overwrote a user change made after apply")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-after-apply" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishRecoveryRejectsUserRecreationAfterDelete(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "stale.html")
	publicPath := filepath.Join(public, "stale.html")
	if err := os.WriteFile(stagePath, []byte("managed-old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stagePath); err != nil {
		t.Fatal(err)
	}
	publishFault = func(stage string) error {
		if stage == "delete" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("delete fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(publicPath, []byte("user-after-delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery deleted a user file recreated after delete")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-after-delete" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishRecoveryRejectsUserFileCreatedBeforeExpectedMissingApply(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("managed"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishFault = func(stage string) error {
		if stage == "journal" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("post-journal fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(publicPath, []byte("user-created"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery overwrote a user-created expected-missing destination")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-created" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishRecoveryRejectsUserChangeAfterPartialApply(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("old-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("new-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	publishFault = func(stage string) error {
		if stage == "apply:a.html" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("partial-apply fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(filepath.Join(public, "a.html"), []byte("user-after-partial-apply"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery overwrote a user change after partial apply")
	}
	a, errA := os.ReadFile(filepath.Join(public, "a.html"))
	b, errB := os.ReadFile(filepath.Join(public, "b.html"))
	if errA != nil || errB != nil || string(a) != "user-after-partial-apply" || string(b) != "old-b.html" {
		t.Fatalf("a=%q errA=%v b=%q errB=%v", a, errA, b, errB)
	}
}

func TestPublishRecoveryRejectsUserRecreationAfterPartialDelete(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("old-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.Remove(filepath.Join(staging, name)); err != nil {
			t.Fatal(err)
		}
	}
	publishFault = func(stage string) error {
		if stage == "delete:a.html" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("partial-delete fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(filepath.Join(public, "a.html"), []byte("user-after-partial-delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery deleted a user recreation after partial delete")
	}
	a, errA := os.ReadFile(filepath.Join(public, "a.html"))
	b, errB := os.ReadFile(filepath.Join(public, "b.html"))
	if errA != nil || errB != nil || string(a) != "user-after-partial-delete" || string(b) != "old-b.html" {
		t.Fatalf("a=%q errA=%v b=%q errB=%v", a, errA, b, errB)
	}
}

func TestPublishRecoveryPreflightsAllCurrentFilesBeforeMutation(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("old-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("new-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	publishFault = func(stage string) error {
		if stage == "journal" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("post-journal fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(filepath.Join(public, "b.html"), []byte("user-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery accepted a later user-modified current file")
	}
	a, errA := os.ReadFile(filepath.Join(public, "a.html"))
	b, errB := os.ReadFile(filepath.Join(public, "b.html"))
	if errA != nil || errB != nil || string(a) != "old-a.html" || string(b) != "user-b" {
		t.Fatalf("a=%q errA=%v b=%q errB=%v", a, errA, b, errB)
	}
}

func TestPublishRecoveryPreflightsAllStaleFilesBeforeDeletion(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("old-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.html", "b.html"} {
		if err := os.Remove(filepath.Join(staging, name)); err != nil {
			t.Fatal(err)
		}
	}
	publishFault = func(stage string) error {
		if stage == "journal" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("post-journal fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	if err := os.WriteFile(filepath.Join(public, "b.html"), []byte("user-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPublish(public); err == nil {
		t.Fatal("recovery accepted a later user-modified stale file")
	}
	a, errA := os.ReadFile(filepath.Join(public, "a.html"))
	b, errB := os.ReadFile(filepath.Join(public, "b.html"))
	if errA != nil || errB != nil || string(a) != "old-a.html" || string(b) != "user-b" {
		t.Fatalf("a=%q errA=%v b=%q errB=%v", a, errA, b, errB)
	}
}

func TestPublishJournalSchema1FailsClosed(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"schema_version":1,"phase":"prepared","files":[{"path":"index.html","hash":"` + strings.Repeat("0", 64) + `"}],"stale":[]}`
	if err := os.WriteFile(publishJournalPath(root), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := loadPublishJournal(root, false); err == nil || exists {
		t.Fatalf("legacy journal was not rejected: exists=%v err=%v", exists, err)
	}
}

func TestPublishManifestSchema2RejectsNestedUnknownField(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schema_version":2,"files":[{"path":"index.html","hash":"` + strings.Repeat("0", 64) + `","extra":true}]}`
	if err := os.WriteFile(publishManifestPath(root), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPublishManifest(root, false); err == nil {
		t.Fatal("schema2 nested unknown field was accepted")
	}
}

func TestPublishManifestSchema1RejectsSymlinkAndOversizedFile(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "target.html")
		if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "link.html")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.WriteFile(publishManifestPath(root), []byte(`{"schema_version":1,"files":["link.html"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPublishManifest(root, false); err == nil {
			t.Fatal("schema1 manifest followed a symlink")
		}
	})

	t.Run("oversized", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
			t.Fatal(err)
		}
		large := filepath.Join(root, "large.bin")
		if err := os.WriteFile(large, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(large, (64<<20)+1); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(publishManifestPath(root), []byte(`{"schema_version":1,"files":["large.bin"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPublishManifest(root, false); err == nil {
			t.Fatal("schema1 manifest hashed an oversized file")
		}
	})

	t.Run("symlinked_parent_directory", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "outside.html"), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
		if err := os.WriteFile(publishManifestPath(root), []byte(`{"schema_version":1,"files":["linked/outside.html"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPublishManifest(root, false); err == nil {
			t.Fatal("schema1 manifest followed a symlinked parent directory")
		}
	})
}

func TestPublishManifestValidatesAllSchema1PathsBeforeFileAccess(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schema_version":1,"files":["missing-first.html","../outside.html"]}`
	if err := os.WriteFile(publishManifestPath(root), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadPublishManifest(root, false)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("unsafe path was not rejected before missing file access: %v", err)
	}
}

func TestPublishManifestUsesExplicitFilesystemCaseMode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schema_version":2,"files":[` +
		`{"path":"Index.html","hash":"` + strings.Repeat("0", 64) + `"},` +
		`{"path":"index.html","hash":"` + strings.Repeat("1", 64) + `"}]}`
	if err := os.WriteFile(publishManifestPath(root), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if manifest, err := loadPublishManifest(root, false); err != nil || len(manifest.Files) != 2 {
		t.Fatalf("case-sensitive load: manifest=%+v err=%v", manifest, err)
	}
	if _, err := loadPublishManifest(root, true); err == nil {
		t.Fatal("case-insensitive load accepted colliding paths")
	}
	if publishPathKey("Dir/Index.HTML", false) == publishPathKey("dir/index.html", false) {
		t.Fatal("case-sensitive ownership keys were folded")
	}
	if publishPathKey("Dir/Index.HTML", true) != publishPathKey("dir/index.html", true) {
		t.Fatal("case-insensitive ownership keys were not folded")
	}
}

func TestPublishManifestRejectsUnicodeEqualFoldCollision(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kage"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schema_version":2,"files":[` +
		`{"path":"S.html","hash":"` + strings.Repeat("0", 64) + `"},` +
		`{"path":"ſ.html","hash":"` + strings.Repeat("1", 64) + `"}]}`
	if err := os.WriteFile(publishManifestPath(root), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPublishManifest(root, true); err == nil {
		t.Fatal("case-insensitive load accepted Unicode EqualFold collision")
	}
	if publishPathKey("S.html", true) != publishPathKey("ſ.html", true) {
		t.Fatal("case-insensitive ownership keys did not canonicalize Unicode EqualFold equivalents")
	}
}

func TestPublishStateLimitIncludesFinalNewline(t *testing.T) {
	t.Run("exactly_limit_with_newline", func(t *testing.T) {
		root := t.TempDir()
		state, err := appendPublishStateNewline(make([]byte, maxPublishStateBytes-1), maxPublishStateBytes)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "state.json")
		if err := os.WriteFile(path, state, 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := readBoundedState(path, maxPublishStateBytes)
		if err != nil || len(data) != maxPublishStateBytes || data[len(data)-1] != '\n' {
			t.Fatalf("size=%d trailing-newline=%v err=%v", len(data), len(data) > 0 && data[len(data)-1] == '\n', err)
		}
	})

	t.Run("newline_would_exceed_limit", func(t *testing.T) {
		if _, err := appendPublishStateNewline(make([]byte, maxPublishStateBytes), maxPublishStateBytes); err == nil {
			t.Fatal("state larger than the limit after final newline was accepted")
		}
	})

	t.Run("manifest_save_and_read_share_the_same_limit", func(t *testing.T) {
		root := t.TempDir()
		if err := savePublishManifest(root, publishManifest{SchemaVersion: 2, Files: []managedFile{}}, false); err != nil {
			t.Fatal(err)
		}
		data, err := readBoundedState(publishManifestPath(root), maxPublishStateBytes)
		if err != nil || len(data) == 0 || data[len(data)-1] != '\n' {
			t.Fatalf("state=%q err=%v", data, err)
		}
	})
}

func TestPrivateAtomicReplacePublishesMode0644(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not portable on Windows")
	}
	root := t.TempDir()
	txRoot := filepath.Join(root, "tx")
	source := filepath.Join(root, "source")
	destination := filepath.Join(root, "public", "index.html")
	if err := os.WriteFile(source, []byte("published"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := privateAtomicReplace(source, destination, txRoot); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("mode=%#o want 0644", got)
	}
}

func TestPublishMutationTOCTOURejectsChangedExpectedExistingFile(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "index.html")
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishMutationHook = func(operation, path string) error {
		if operation == "current" && path == "index.html" {
			return os.WriteFile(publicPath, []byte("user-raced-existing"), 0o600)
		}
		return nil
	}
	t.Cleanup(func() { publishMutationHook = nil })
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("publish overwrote a changed expected-existing destination")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-raced-existing" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishMutationTOCTOURejectsCreatedExpectedMissingFile(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("managed"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishMutationHook = func(operation, path string) error {
		if operation == "current" && path == "index.html" {
			return os.WriteFile(publicPath, []byte("user-raced-missing"), 0o600)
		}
		return nil
	}
	t.Cleanup(func() { publishMutationHook = nil })
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("publish overwrote a newly-created expected-missing destination")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-raced-missing" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishMutationTOCTOURejectsChangedStaleFile(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "stale.html")
	publicPath := filepath.Join(public, "stale.html")
	if err := os.WriteFile(stagePath, []byte("managed-old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stagePath); err != nil {
		t.Fatal(err)
	}
	publishMutationHook = func(operation, path string) error {
		if operation == "stale" && path == "stale.html" {
			return os.WriteFile(publicPath, []byte("user-raced-stale"), 0o600)
		}
		return nil
	}
	t.Cleanup(func() { publishMutationHook = nil })
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("publish deleted a changed stale destination")
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "user-raced-stale" {
		t.Fatalf("public=%q err=%v", data, err)
	}
}

func TestPublishMutationTOCTOURejectsParentReplacedBySymlink(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	outside := t.TempDir()
	probe := filepath.Join(public, "symlink-probe")
	if err := os.Symlink(outside, probe); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	stageDir := filepath.Join(staging, "nested")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stagePath := filepath.Join(stageDir, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publicDir := filepath.Join(public, "nested")
	movedDir := filepath.Join(public, "nested-user-state")
	publishMutationHook = func(operation, path string) error {
		if operation != "current" || path != "nested/index.html" {
			return nil
		}
		if err := os.Rename(publicDir, movedDir); err != nil {
			return err
		}
		return os.Symlink(outside, publicDir)
	}
	t.Cleanup(func() { publishMutationHook = nil })
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("publish followed a parent symlink installed after preflight")
	}
	data, err := os.ReadFile(filepath.Join(movedDir, "index.html"))
	if err != nil || string(data) != "old" {
		t.Fatalf("moved user state=%q err=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "index.html")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private prepared content escaped through symlink: %v", err)
	}
}

func TestPublishMutationRecoveryRemainsIdempotent(t *testing.T) {
	t.Run("normal_expected_missing", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("managed"), 0o600); err != nil {
			t.Fatal(err)
		}
		publishFault = func(stage string) error {
			if stage == "journal" {
				return errors.New("injected")
			}
			return nil
		}
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("post-journal fault was ignored")
		}
		publishFault = nil
		t.Cleanup(func() { publishFault = nil })
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(public, "index.html"))
		if err != nil || string(data) != "managed" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})

	t.Run("already_applied_new", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		publishFault = func(stage string) error {
			if stage == "apply" {
				return errors.New("injected")
			}
			return nil
		}
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("apply fault was ignored")
		}
		publishFault = nil
		t.Cleanup(func() { publishFault = nil })
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(public, "index.html"))
		if err != nil || string(data) != "new" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})
}

func TestPublishQuarantineRecoveryIsIdempotent(t *testing.T) {
	prepareJournal := func(t *testing.T, staging, public string) {
		t.Helper()
		publishFault = func(stage string) error {
			if stage == "journal" {
				return errors.New("injected")
			}
			return nil
		}
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("post-journal fault was ignored")
		}
		publishFault = nil
		t.Cleanup(func() { publishFault = nil })
	}

	t.Run("current_after_capture", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		publicPath := filepath.Join(public, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		prepareJournal(t, staging, public)
		quarantined := publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(publicPath, quarantined); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(publicPath)
		if err != nil || string(data) != "new" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})

	t.Run("current_after_no_replace_link", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		publicPath := filepath.Join(public, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		prepareJournal(t, staging, public)
		txRoot := publishTransactionRoot(public)
		quarantined := publishQuarantineFile(txRoot, "current", "index.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(publicPath, quarantined); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(txRoot, "files", "index.html"), publicPath); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(publicPath)
		if err != nil || string(data) != "new" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})

	t.Run("stale_after_capture", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "stale.html")
		publicPath := filepath.Join(public, "stale.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(stagePath); err != nil {
			t.Fatal(err)
		}
		prepareJournal(t, staging, public)
		quarantined := publishQuarantineFile(publishTransactionRoot(public), "stale", "stale.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(publicPath, quarantined); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(publicPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale destination remains: %v", err)
		}
	})
}

func TestPublishHardLinkCapabilityFailureDoesNotMutatePublicState(t *testing.T) {
	denyLinks := func(string, string) error { return errors.New("injected link failure") }

	t.Run("expected_existing", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		publicPath := filepath.Join(public, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		publishLink = denyLinks
		t.Cleanup(func() { publishLink = os.Link })
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("missing hard-link capability was ignored")
		}
		data, err := os.ReadFile(publicPath)
		if err != nil || string(data) != "old" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})

	t.Run("expected_missing", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		publishLink = denyLinks
		t.Cleanup(func() { publishLink = os.Link })
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("missing hard-link capability was ignored")
		}
		if _, err := os.Lstat(filepath.Join(public, "index.html")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected-missing destination was mutated: %v", err)
		}
	})

	t.Run("stale", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "stale.html")
		publicPath := filepath.Join(public, "stale.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(stagePath); err != nil {
			t.Fatal(err)
		}
		publishLink = denyLinks
		t.Cleanup(func() { publishLink = os.Link })
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("missing hard-link capability was ignored")
		}
		data, err := os.ReadFile(publicPath)
		if err != nil || string(data) != "old" {
			t.Fatalf("public=%q err=%v", data, err)
		}
	})
}

func TestPublishInstallAndRestoreLinkFailureCopiesOldStateBack(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "index.html")
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishLink = func(oldname, newname string) error {
		if strings.Contains(oldname, "capability") || strings.Contains(newname, "capability") {
			return os.Link(oldname, newname)
		}
		return errors.New("injected public link failure")
	}
	t.Cleanup(func() { publishLink = os.Link })
	err := publishMirror(staging, public, nil)
	if err == nil || !strings.Contains(err.Error(), "original destination was restored") || strings.Contains(err.Error(), public) {
		t.Fatalf("unsafe or unsanitized error: %v", err)
	}
	data, readErr := os.ReadFile(publicPath)
	if readErr != nil || string(data) != "old" {
		t.Fatalf("public=%q err=%v", data, readErr)
	}
	quarantined := publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
	if _, err := os.Lstat(quarantined); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restored quarantine remains: %v", err)
	}
}

func TestPublishRestoreFailurePreservesConcurrentUserAndHeldState(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "index.html")
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishLink = func(oldname, newname string) error {
		if strings.Contains(oldname, "capability") || strings.Contains(newname, "capability") {
			return os.Link(oldname, newname)
		}
		if strings.Contains(filepath.ToSlash(oldname), "/files/") {
			if err := os.WriteFile(newname, []byte("concurrent-user"), 0o600); err != nil {
				return err
			}
		}
		return errors.New("injected public link failure")
	}
	t.Cleanup(func() { publishLink = os.Link })
	err := publishMirror(staging, public, nil)
	if err == nil || !strings.Contains(err.Error(), "recovery failed") || strings.Contains(err.Error(), public) {
		t.Fatalf("unsafe or unsanitized error: %v", err)
	}
	data, readErr := os.ReadFile(publicPath)
	if readErr != nil || string(data) != "concurrent-user" {
		t.Fatalf("public=%q err=%v", data, readErr)
	}
	quarantined := publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
	held, heldErr := os.ReadFile(quarantined)
	if heldErr != nil || string(held) != "old" {
		t.Fatalf("held=%q err=%v", held, heldErr)
	}
}

func TestPublishRecoveryRecognizesCopiedOldDestinationWithHeldState(t *testing.T) {
	staging, public := t.TempDir(), t.TempDir()
	stagePath := filepath.Join(staging, "index.html")
	publicPath := filepath.Join(public, "index.html")
	if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishMirror(staging, public, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishFault = func(stage string) error {
		if stage == "journal" {
			return errors.New("injected")
		}
		return nil
	}
	if err := publishMirror(staging, public, nil); err == nil {
		t.Fatal("post-journal fault was ignored")
	}
	publishFault = nil
	t.Cleanup(func() { publishFault = nil })
	quarantined := publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
	if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(publicPath, quarantined); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publicPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	firstErr := recoverPublish(public)
	if _, err := os.Lstat(quarantined); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recognized copied restore did not release held: %v", err)
	}
	if firstErr != nil {
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(publicPath)
	if err != nil || string(data) != "new" {
		t.Fatalf("public=%q err=%v", data, err)
	}
	if _, err := os.Lstat(publishJournalPath(public)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful recovery left journal: %v", err)
	}
}

func TestPublishRecoveryRollsBackHistoricalHeldBeforeCapabilityGate(t *testing.T) {
	prepareJournal := func(t *testing.T, staging, public string) {
		t.Helper()
		publishFault = func(stage string) error {
			if stage == "journal" {
				return errors.New("injected")
			}
			return nil
		}
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("post-journal fault was ignored")
		}
		publishFault = nil
		t.Cleanup(func() { publishFault = nil })
	}
	denyLinks := func(string, string) error { return errors.New("hard links unsupported") }

	t.Run("current_held", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		publicPath := filepath.Join(public, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		prepareJournal(t, staging, public)
		quarantined := publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(publicPath, quarantined); err != nil {
			t.Fatal(err)
		}
		publishLink = denyLinks
		t.Cleanup(func() { publishLink = os.Link })
		for attempt := 0; attempt < 2; attempt++ {
			err := recoverPublish(public)
			if err == nil || !strings.Contains(err.Error(), "no-replace links") || strings.Contains(err.Error(), public) {
				t.Fatalf("attempt %d unsafe error: %v", attempt, err)
			}
			data, readErr := os.ReadFile(publicPath)
			if readErr != nil || string(data) != "old" {
				t.Fatalf("attempt %d public=%q err=%v", attempt, data, readErr)
			}
			if _, heldErr := os.Lstat(quarantined); !errors.Is(heldErr, os.ErrNotExist) {
				t.Fatalf("attempt %d held remains: %v", attempt, heldErr)
			}
			if _, journalErr := os.Lstat(publishJournalPath(public)); journalErr != nil {
				t.Fatalf("attempt %d journal missing: %v", attempt, journalErr)
			}
		}
	})

	t.Run("stale_held", func(t *testing.T) {
		staging, public := t.TempDir(), t.TempDir()
		stagePath := filepath.Join(staging, "stale.html")
		publicPath := filepath.Join(public, "stale.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(stagePath); err != nil {
			t.Fatal(err)
		}
		prepareJournal(t, staging, public)
		quarantined := publishQuarantineFile(publishTransactionRoot(public), "stale", "stale.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(publicPath, quarantined); err != nil {
			t.Fatal(err)
		}
		publishLink = denyLinks
		t.Cleanup(func() { publishLink = os.Link })
		for attempt := 0; attempt < 2; attempt++ {
			err := recoverPublish(public)
			if err == nil || !strings.Contains(err.Error(), "no-replace links") || strings.Contains(err.Error(), public) {
				t.Fatalf("attempt %d unsafe error: %v", attempt, err)
			}
			data, readErr := os.ReadFile(publicPath)
			if readErr != nil || string(data) != "old" {
				t.Fatalf("attempt %d public=%q err=%v", attempt, data, readErr)
			}
			if _, heldErr := os.Lstat(quarantined); !errors.Is(heldErr, os.ErrNotExist) {
				t.Fatalf("attempt %d held remains: %v", attempt, heldErr)
			}
		}
	})
}

func TestPublishRecoveryHandlesHeldNewAndDestinationNewCrashState(t *testing.T) {
	setup := func(t *testing.T) (public, publicPath, quarantined string) {
		t.Helper()
		staging := t.TempDir()
		public = t.TempDir()
		stagePath := filepath.Join(staging, "index.html")
		publicPath = filepath.Join(public, "index.html")
		if err := os.WriteFile(stagePath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishMirror(staging, public, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagePath, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		publishFault = func(stage string) error {
			if stage == "journal" {
				return errors.New("injected")
			}
			return nil
		}
		if err := publishMirror(staging, public, nil); err == nil {
			t.Fatal("post-journal fault was ignored")
		}
		publishFault = nil
		t.Cleanup(func() { publishFault = nil })
		quarantined = publishQuarantineFile(publishTransactionRoot(public), "current", "index.html")
		if err := os.MkdirAll(filepath.Dir(quarantined), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(quarantined, []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(publicPath, []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
		return public, publicPath, quarantined
	}

	t.Run("capability_available_completes", func(t *testing.T) {
		public, publicPath, quarantined := setup(t)
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(publicPath)
		if err != nil || string(data) != "new" {
			t.Fatalf("public=%q err=%v", data, err)
		}
		if _, err := os.Lstat(quarantined); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("held remains: %v", err)
		}
		if _, err := os.Lstat(publishJournalPath(public)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("journal remains: %v", err)
		}
	})

	t.Run("capability_unavailable_reaches_gate", func(t *testing.T) {
		public, publicPath, quarantined := setup(t)
		publishLink = func(string, string) error { return errors.New("hard links unsupported") }
		t.Cleanup(func() { publishLink = os.Link })
		for attempt := 0; attempt < 2; attempt++ {
			err := recoverPublish(public)
			if err == nil || !strings.Contains(err.Error(), "no-replace links") || strings.Contains(err.Error(), "historical publish quarantine") {
				t.Fatalf("attempt %d did not reach capability gate: %v", attempt, err)
			}
			data, readErr := os.ReadFile(publicPath)
			if readErr != nil || string(data) != "new" {
				t.Fatalf("attempt %d public=%q err=%v", attempt, data, readErr)
			}
			if _, heldErr := os.Lstat(quarantined); !errors.Is(heldErr, os.ErrNotExist) {
				t.Fatalf("attempt %d held remains: %v", attempt, heldErr)
			}
		}
	})

	t.Run("different_destination_fails_closed", func(t *testing.T) {
		public, publicPath, quarantined := setup(t)
		if err := os.WriteFile(publicPath, []byte("user-other"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := recoverPublish(public); err == nil {
			t.Fatal("held new plus different destination was accepted")
		}
		data, readErr := os.ReadFile(publicPath)
		if readErr != nil || string(data) != "user-other" {
			t.Fatalf("public=%q err=%v", data, readErr)
		}
		held, heldErr := os.ReadFile(quarantined)
		if heldErr != nil || string(held) != "new" {
			t.Fatalf("held=%q err=%v", held, heldErr)
		}
	})
}
