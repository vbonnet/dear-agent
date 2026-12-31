package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBootstrapKeepsHistoryWhenStorageOverlaps(t *testing.T) {
	for _, tc := range []struct {
		name, target string
	}{
		{"same root", "home/.agm"},
		{"above local storage", "home"},
		{"case variant", "home/.AGM/central"},
		{"sibling", "home/.agm-central"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := physicalPath(t, t.TempDir())
			home := makeAuthorityDir(t, filepath.Join(root, "home"))
			local := makeAuthorityDir(t, filepath.Join(home, ".agm"))
			clearWorkspaceDiscoveryEnv(t)
			t.Setenv("HOME", home)
			history := filepath.Join(local, "history")
			if err := os.WriteFile(history, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(writeRuntimeAuthorityConfig(t, root, root, tc.target))
			if err != nil {
				t.Fatal(err)
			}
			independent := tc.name == "sibling"
			if tc.name == "case variant" {
				_, err := os.Stat(filepath.Join(home, ".AGM"))
				independent = os.IsNotExist(err)
			}
			err = EnsureSymlinkBootstrap(cfg)
			if independent {
				if err != nil {
					t.Fatal(err)
				}
				assertFileContents(t, filepath.Join(root, tc.target, "history"), "keep")
				return
			}
			if err == nil {
				t.Error("accepted an overlapping central directory")
			}
			assertFileContents(t, history, "keep")
			if backups, err := filepath.Glob(local + ".backup.*"); err != nil || len(backups) != 0 {
				t.Errorf("unexpected backup after rejection: %v, %v", backups, err)
			}
		})
	}
}

func TestFirstBootstrapRejectsNestedStorageBeforeCreation(t *testing.T) {
	root := physicalPath(t, t.TempDir())
	home := makeAuthorityDir(t, filepath.Join(root, "home"))
	clearWorkspaceDiscoveryEnv(t)
	t.Setenv("HOME", home)
	cfg, err := Load(writeRuntimeAuthorityConfig(t, root, home, ".agm/central"))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureSymlinkBootstrap(cfg); err == nil {
		t.Fatal("created an overlapping central directory")
	}
	if _, err := os.Lstat(filepath.Join(home, ".agm")); !os.IsNotExist(err) {
		t.Errorf("first bootstrap changed the compatibility path: %v", err)
	}
}
