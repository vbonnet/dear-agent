package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

// Git runs the copy of the post-merge hook in the user's hooks folder, not the
// one in the repository. As long as nothing updates that copy, a fix to the hook
// changes nothing on the host that needs it.
func TestManifestKeepsThePostMergeHookCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "deploy", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := manifest.Select([]string{"post-merge-hook"})
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	installed := filepath.Join(home, ".config", "git", "hooks", "post-merge")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n# last month's hook\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Deploy(artifacts[0], Options{RepoRoot: root, Home: home}); err != nil {
		t.Fatal(err)
	}

	want, err := os.ReadFile(filepath.Join(root, "scripts", "git-hooks", "post-merge"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(installed); err != nil || string(got) != string(want) {
		t.Errorf("the installed hook is not the repository's: %d bytes, want %d (%v)", len(got), len(want), err)
	}
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("mode %v; git skips a hook that is not executable", info.Mode())
	}
}
