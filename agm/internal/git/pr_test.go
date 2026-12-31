package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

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

func TestRepoFromPRURL(t *testing.T) {
	cases := []struct {
		url  string
		num  int
		want string
		ok   bool
	}{
		{"https://github.com/upstream/proj/pull/42", 42, "upstream/proj", true},
		{"https://github.com/upstream/proj/pull/42", 7, "", false},
		{"https://github.com/upstream/proj/issues/42", 42, "", false},
		{"http://github.com/upstream/proj/pull/42", 42, "", false},
		{"https://github.com//proj/pull/42", 42, "", false},
		{"https://github.com.evil.example/upstream/proj/pull/42", 42, "", false},
		{"https://ghe.example.com/upstream/proj/pull/42", 42, "", false},
		{"https://github.com/upstream/proj/pull/42?x=1", 42, "", false},
		{"https://github.com/up/str/eam/pull/42", 42, "", false},
		{"", 42, "", false},
	}
	for _, c := range cases {
		got, ok := repoFromPRURL(c.url, c.num)
		if got != c.want || ok != c.ok {
			t.Errorf("repoFromPRURL(%q, %d) = %q, %v; want %q, %v", c.url, c.num, got, ok, c.want, c.ok)
		}
	}
}

// TestPRRepository_FollowsGHResolution stands in for gh with a script that
// answers from GH_REPO, as gh does, and checks that the repository comes from
// that answer and not from the checkout's origin remote.
func TestPRRepository_FollowsGHResolution(t *testing.T) {
	dir := gittest.NewRepo(t)
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/fork-owner/proj.git")
	bin := t.TempDir()
	script := "#!/bin/sh\nfor a; do n=$a; done\necho \"https://github.com/$GH_REPO/pull/$n\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_REPO", "upstream-owner/proj")

	got, ok := PRRepository(dir, 42)
	if !ok || got != "upstream-owner/proj" {
		t.Fatalf("PRRepository = %q, %v; want upstream-owner/proj, true", got, ok)
	}
	if _, ok := PRRepository(dir, 0); ok {
		t.Error("PRRepository(0) should be unknown")
	}
}

func TestValidRepoSlug(t *testing.T) {
	good := []string{"vbonnet/dear-agent", "a/b", "Org-1/repo.name_x", "o/.github"}
	bad := []string{"", "vbonnet", "/repo", "owner/", "-owner/r", "owner-/r", "o/r/extra",
		"o/r?x=1", "o/r#frag", "github.com/o/r", "o/.", "o/..", "o o/r", "o/r\n"}
	for _, s := range good {
		if !ValidRepoSlug(s) {
			t.Errorf("ValidRepoSlug(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if ValidRepoSlug(s) {
			t.Errorf("ValidRepoSlug(%q) = true, want false", s)
		}
	}
}
