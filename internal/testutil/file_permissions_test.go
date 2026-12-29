package testutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestEnforceFilePermissions_AppliesFileModesToEveryUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unreadable")
	if err := os.WriteFile(path, []byte("content"), 0o000); err != nil {
		t.Fatal(err)
	}

	t.Run("enforced", func(t *testing.T) {
		EnforceFilePermissions(t)
		if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("ReadFile() error = %v, want a permission error", err)
		}
		if err := os.WriteFile(filepath.Join(t.TempDir(), "own"), nil, 0o600); err != nil {
			t.Errorf("a file the owner may write was refused: %v", err)
		}
	})

	t.Run("restored afterwards", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("only root has an override to restore")
		}
		if _, err := os.ReadFile(path); err != nil {
			t.Errorf("root's own access was not restored: %v", err)
		}
	})
}
