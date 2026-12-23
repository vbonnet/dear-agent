package diskledger

import (
	"os"
	"path/filepath"
	"testing"
)

// Sandbox and worktree cleanup normally removes the very path it is handed.
// Reclaim must still be able to take its second measurement afterwards: a
// statfs on the now-missing path fails with ENOENT and would turn every
// successful cleanup into an error with no reclaim recorded.
func TestReclaimSurvivesRemovalOfDirectoryPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sandbox")
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "nested", "data.bin"), 1<<20)

	if _, err := Reclaim(dir, func() error { return os.RemoveAll(dir) }); err != nil {
		t.Fatalf("Reclaim(dir, RemoveAll(dir)) = %v, want nil: the cleanup succeeded", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("op did not run: %v", err)
	}
}

// The same holds when the path is a single file. Here Reclaim must also not
// hold the file itself open across the operation, or the filesystem cannot
// release its blocks until after the second measurement and the reclaim reads
// as zero.
func TestReclaimSurvivesRemovalOfFilePath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "orig.bin")
	writeFixture(t, file, cloneFixtureBytes)

	noise, err := freeSpaceNoise(filepath.Dir(file))
	if err != nil {
		t.Fatalf("noise probe: %v", err)
	}

	freed, err := Reclaim(file, func() error { return os.Remove(file) })
	if err != nil {
		t.Fatalf("Reclaim(file, Remove(file)) = %v, want nil: the cleanup succeeded", err)
	}
	if noise > cloneFixtureBytes/4 {
		t.Skipf("host free space is moving by %d bytes between samples; too noisy to assert the amount", noise)
	}
	if freed < cloneFixtureBytes/2 {
		t.Fatalf("Reclaim = %d, want roughly %d: the only reference was deleted", freed, int64(cloneFixtureBytes))
	}
}

// A path that does not exist before the operation is a caller error, not a
// reclaim of zero.
func TestReclaimRejectsMissingPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	ran := false
	if _, err := Reclaim(missing, func() error { ran = true; return nil }); err == nil {
		t.Fatal("Reclaim on a missing path returned nil error")
	}
	if ran {
		t.Fatal("Reclaim ran the operation without a baseline measurement")
	}
}
