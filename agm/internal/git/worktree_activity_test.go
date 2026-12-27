package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWorktreeActivity(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	initTestRepo(t, repo)
	wt := filepath.Join(dir, "wt")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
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

	// Replacing the logs folder with a file makes the reflog unreadable for any
	// user, where a permission bit would not stop root.
	logs := filepath.Join(gitDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatal(err)
	}
	if _, err := WorktreeActivity(wt); err != nil {
		t.Errorf("without a reflog: %v; a repository can have reflogs off", err)
	}
	if err := os.WriteFile(logs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := WorktreeActivity(wt); err == nil {
		t.Errorf("unreadable reflog gave %v; want an error, because it may hide a recent commit", got)
	}

	if _, err := WorktreeActivity(repo); err == nil {
		t.Error("a main checkout has no worktree link and must be an error")
	}
}
