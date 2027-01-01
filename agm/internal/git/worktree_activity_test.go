package git

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestWorktreeActivity(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	initTestRepo(t, repo)
	wt := filepath.Join(dir, "wt")
	run := func(args ...string) string {
		t.Helper()
		out, err := gittest.Command(t, "", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("-C", repo, "worktree", "add", "-b", "feature", wt)

	// Age everything git wrote for the worktree, as if it were made last month.
	old := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	gitDir := filepath.Join(repo, ".git", "worktrees", "wt")
	for _, p := range []string{
		filepath.Join(wt, ".git"), filepath.Join(gitDir, "HEAD"),
		filepath.Join(gitDir, "logs", "HEAD"), filepath.Join(gitDir, "index"),
	} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := WorktreeActivity(wt); err != nil || !got.Equal(old) {
		t.Fatalf("WorktreeActivity = %v, %v; want %v", got, err, old)
	}

	// Looking at a worktree is not using it. A changed file timestamp makes
	// `git status` rewrite the index, which is what a sweep does on every pass.
	for _, name := range []string{"README.md", "test.txt"} {
		if _, err := os.Stat(filepath.Join(wt, name)); err == nil {
			if err := os.Chtimes(filepath.Join(wt, name), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := HasUncommittedChanges(wt); err != nil {
		t.Fatal(err)
	}
	if got, err := WorktreeActivity(wt); err != nil || !got.Equal(old) {
		t.Errorf("after a status check: %v, %v; want still %v", got, err, old)
	}

	commitFile(t, wt, "new.txt", "x", "work")
	if got, err := WorktreeActivity(wt); err != nil || time.Since(got) > time.Minute {
		t.Errorf("after a commit: %v, %v; want just now", got, err)
	}

	// Without a reflog a commit leaves no trace that belongs to the worktree.
	run("-C", repo, "config", "core.logAllRefUpdates", "false")
	if err := os.Remove(filepath.Join(gitDir, "logs", "HEAD")); err != nil {
		t.Fatal(err)
	}
	commitFile(t, wt, "newer.txt", "x", "more work")
	if got, err := WorktreeActivity(wt); err == nil {
		t.Errorf("without a reflog: %v; want an error, because it hides a recent commit", got)
	}

	if _, err := WorktreeActivity(repo); err == nil {
		t.Error("a main checkout has no worktree link and must be an error")
	}
}
