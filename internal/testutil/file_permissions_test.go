package testutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnforceFilePermissions_AppliesFileModesToEveryUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unreadable")
	if err := os.WriteFile(path, []byte("content"), 0o000); err != nil {
		t.Fatal(err)
	}

	// Hold the thread across the helper's own cleanup, which runs first, so that
	// the last check sees the thread that was changed.
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	_, before := os.ReadFile(path)
	t.Cleanup(func() {
		if _, after := os.ReadFile(path); (after == nil) != (before == nil) {
			t.Errorf("ReadFile() error = %v afterwards, was %v", after, before)
		}
	})

	EnforceFilePermissions(t)
	if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("ReadFile() error = %v, want a permission error", err)
	}
	if err := os.WriteFile(filepath.Join(t.TempDir(), "own"), nil, 0o600); err != nil {
		t.Errorf("a file the owner may write was refused: %v", err)
	}
}
