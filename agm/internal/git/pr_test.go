package git

import (
	"os"
	"path/filepath"
	"testing"
)

// A hook starts in another repository. Resolve the branch with real Git in
// the CLI's working directory, without sending a request to GitHub.
func TestPullRequestLookupsUseTheSelectedRepository(t *testing.T) {
	selected, hook := newParkRepo(t), newParkRepo(t)
	bin := t.TempDir()
	script := `#!/bin/sh
set -eu
head=$(git symbolic-ref --short HEAD)
printf 'OPEN\t%s%s\n' "$head" "$NUMBER_FIELD"
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_DIR", filepath.Join(hook.repo, ".git"))
	t.Setenv("GIT_WORK_TREE", hook.repo)
	t.Setenv("NUMBER_FIELD", "")
	if state, known := PRState(selected.wt, "feature"); !known || state != "OPEN" {
		t.Errorf("selected branch state = %q, known = %v", state, known)
	}
	t.Setenv("NUMBER_FIELD", "\t42")
	if number, known := OpenPRForBranch(selected.wt, "feature"); !known || number != 42 {
		t.Errorf("selected branch PR = %d, known = %v", number, known)
	}
	if _, known := OpenPRForBranch(selected.wt, "main"); known {
		t.Error("the hook branch supplied the selected repository's result")
	}
}

// The reaper's safety rests on PRMergedState answering "unknown" (false,false)
// whenever it cannot positively prove a merge. These are the deterministic
// unknown paths that need no network or gh binary.

func TestPRMergedState_EmptyBranchIsUnknown(t *testing.T) {
	merged, known := PRMergedState("/anything", "")
	if merged || known {
		t.Fatalf("empty branch must be unknown, got merged=%v known=%v", merged, known)
	}
}

func TestPRMergedState_NotAGitRepoIsUnknown(t *testing.T) {
	dir := t.TempDir() // a bare temp dir, no .git anywhere up the tree
	merged, known := PRMergedState(filepath.Join(dir, "nope"), "claude/x")
	if merged || known {
		t.Fatalf("non-git path must be unknown, got merged=%v known=%v", merged, known)
	}
}

// The sweep's safety likewise rests on PRState answering unknown ("",false)
// whenever it cannot positively prove a PR's state.

func TestPRState_EmptyBranchIsUnknown(t *testing.T) {
	state, known := PRState("/anything", "")
	if state != "" || known {
		t.Fatalf("empty branch must be unknown, got state=%q known=%v", state, known)
	}
}

func TestPRState_NotAGitRepoIsUnknown(t *testing.T) {
	dir := t.TempDir()
	state, known := PRState(filepath.Join(dir, "nope"), "claude/x")
	if state != "" || known {
		t.Fatalf("non-git path must be unknown, got state=%q known=%v", state, known)
	}
}
