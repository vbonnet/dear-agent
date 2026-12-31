package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBootstrapRollbackPreservesOnlyExistingParents(t *testing.T) {
	root := physicalPath(t, t.TempDir())
	home := makeAuthorityDir(t, filepath.Join(root, "home"))
	local := makeAuthorityDir(t, filepath.Join(home, ".agm"))
	ws := makeAuthorityDir(t, filepath.Join(root, "workspace"))
	parent := makeAuthorityDir(t, filepath.Join(ws, "existing"))
	clearWorkspaceDiscoveryEnv(t)
	t.Setenv("HOME", home)
	history := filepath.Join(local, "history")
	if err := os.WriteFile(history, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Copy the history before failing on the dangling entry.
	symlinkOrSkip(t, "missing", filepath.Join(local, "z-link"))
	cfg, err := Load(writeRuntimeAuthorityConfig(t, root, ws, "existing/new/shared/storage"))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureSymlinkBootstrap(cfg); err == nil {
		t.Fatal("migration succeeded with a dangling entry")
	}
	assertFileContents(t, history, "keep")
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Errorf("expected original empty parent, got %v, %v", entries, err)
	}
}
