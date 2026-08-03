package siteflow

import (
	"errors"
	"os"
	"path/filepath"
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
	manifest, err := loadPublishManifest(root)
	if err != nil || manifest.SchemaVersion != 2 || len(manifest.Files) != 1 || manifest.Files[0].Hash == "" {
		t.Fatalf("manifest=%+v err=%v", manifest, err)
	}
}
