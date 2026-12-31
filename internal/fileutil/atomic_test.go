package fileutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAtomicWrite_CreatesFileWithContentAndPerm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	want := []byte("hello: world\n")
	if err := AtomicWrite(path, want, 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("content = %q, want %q", got, want)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("perm = %o, want 600", info.Mode().Perm())
	}
}

func TestAtomicWrite_OverwritesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	if err := AtomicWrite(path, []byte("v1"), 0o644); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWrite(path, []byte("version-two-longer"), 0o644); err != nil {
		t.Fatalf("second write: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "version-two-longer" {
		t.Errorf("content = %q, want overwrite", got)
	}
}

func TestAtomicWrite_CreatesMissingParentDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "deeper", "state.yaml")

	if err := AtomicWrite(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file to exist: %v", err)
	}
}

// TestAtomicWrite_NoTempLeftBehind verifies the temp file is renamed away (not
// left as clutter) on the success path.
func TestAtomicWrite_NoTempLeftBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	if err := AtomicWrite(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.yaml" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dir contents = %v, want exactly [state.yaml]", names)
	}
}

func TestAtomicWrite_PublishesFinalModeBeforeDirectorySync(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ordered.txt")
	want := []byte("durable contents")
	wantErr := errors.New("directory sync failed")
	called := false

	err := atomicWrite(path, want, 0o640, func(synced string) error {
		called = true
		if synced != dir {
			t.Fatalf("synced directory = %q, want %q", synced, dir)
		}
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("file was not published before the directory sync: %v", readErr)
		}
		if string(got) != string(want) {
			t.Fatalf("published content = %q, want %q", got, want)
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat published file: %v", statErr)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
			t.Fatalf("published perm = %o, want 640", info.Mode().Perm())
		}
		return wantErr
	})
	if !called {
		t.Fatal("AtomicWrite did not sync the destination directory")
	}
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "sync parent directory") {
		t.Fatalf("AtomicWrite error = %v, want the directory-sync failure", err)
	}
}

func TestSyncDir_RejectsMissingDirectory(t *testing.T) {
	err := SyncDir(filepath.Join(t.TempDir(), "missing"))
	if err == nil || !strings.Contains(err.Error(), "open directory for sync") {
		t.Fatalf("SyncDir error = %v, want a missing-directory error", err)
	}
}

func TestMkdirAllDurable_SyncsEveryCreatedParentTopDown(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	nested := filepath.Join(first, "nested")
	var synced []string
	record := func(path string) error {
		synced = append(synced, path)
		return nil
	}

	if err := mkdirAllDurable(nested, 0o700, record); err != nil {
		t.Fatalf("mkdirAllDurable: %v", err)
	}
	if !slices.Equal(synced, []string{base, first}) {
		t.Fatalf("synced parents = %v, want [%s %s]", synced, base, first)
	}
	if info, err := os.Stat(nested); err != nil || !info.IsDir() {
		t.Fatalf("stat created directory = (%v, %v), want a directory", info, err)
	}

	synced = nil
	if err := mkdirAllDurable(nested, 0o700, record); err != nil {
		t.Fatalf("mkdirAllDurable on an existing directory: %v", err)
	}
	if len(synced) != 0 {
		t.Fatalf("existing directory synced parents %v, want none", synced)
	}
}

func TestMkdirAllDurable_RejectsFileInPath(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := mkdirAllDurable(filepath.Join(file, "child"), 0o700, func(string) error { return nil })
	if err == nil {
		t.Fatal("mkdirAllDurable under a regular file succeeded, want an error")
	}
}

// A failed parent sync must not leave behind directories that a retry would
// find present and skip: the retry has to sync the whole new ancestry again.
func TestMkdirAllDurable_RetryAfterFailedSyncResyncsAncestry(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	nested := filepath.Join(first, "nested")
	wantErr := errors.New("directory sync failed")

	failSecond := func(path string) error {
		if path == first {
			return wantErr
		}
		return nil
	}
	err := mkdirAllDurable(nested, 0o700, failSecond)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "sync parent of created directory") {
		t.Fatalf("mkdirAllDurable error = %v, want the parent-sync failure", err)
	}
	if _, statErr := os.Stat(first); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stat %s after failed sync = %v, want it removed so a retry recreates it", first, statErr)
	}

	var synced []string
	if err := mkdirAllDurable(nested, 0o700, func(path string) error {
		synced = append(synced, path)
		return nil
	}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !slices.Equal(synced, []string{base, first}) {
		t.Fatalf("retry synced parents = %v, want [%s %s]", synced, base, first)
	}
}

// Cleanup after a failed sync must not delete what another writer has put in
// a directory meanwhile.
func TestMkdirAllDurable_FailedSyncKeepsDirectoriesOthersFilled(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	nested := filepath.Join(first, "nested")
	other := filepath.Join(first, "other-writer")
	wantErr := errors.New("directory sync failed")

	err := mkdirAllDurable(nested, 0o700, func(path string) error {
		if path == first {
			if mkErr := os.Mkdir(other, 0o700); mkErr != nil {
				t.Fatal(mkErr)
			}
			return wantErr
		}
		return nil
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("mkdirAllDurable error = %v, want the parent-sync failure", err)
	}
	if strings.Contains(err.Error(), "remove partially created directory") {
		t.Fatalf("cleanup reported a failure for a directory another writer filled: %v", err)
	}
	if _, statErr := os.Stat(other); statErr != nil {
		t.Fatalf("other writer's directory was removed: %v", statErr)
	}
	if _, statErr := os.Stat(nested); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stat %s = %v, want the empty directory this call made removed", nested, statErr)
	}
}
