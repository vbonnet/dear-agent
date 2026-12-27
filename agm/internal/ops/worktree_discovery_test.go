package ops

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
)

// Every place a harness is known to leave worktrees in, in one repository.
func TestSweep_CleansWhereEveryHarnessLeavesWorktrees(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", "")
	repo := filepath.Join(home, "src", "project")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-b", "main")
	git(t, repo, "commit", "--allow-empty", "-m", "init")

	made := map[string]string{ // name -> path
		"by-session":    filepath.Join(home, "worktrees", "project", "by-session"),
		"flat":          filepath.Join(home, "worktrees", "flat"),
		"codex-session": filepath.Join(home, ".codex", "worktrees", "codex-session"),
		"claude":        filepath.Join(repo, ".claude", "worktrees", "claude"),
		"gemini":        filepath.Join(repo, ".gemini", "worktrees", "gemini"),
	}
	kept := map[string]string{
		"codex-chat": filepath.Join(home, ".codex", "worktrees", "1a2b", "project"),
		"by-hand":    filepath.Join(home, "src", "project-by-hand"),
	}
	for _, group := range []map[string]string{made, kept} {
		for name, path := range group {
			git(t, repo, "worktree", "add", "-b", name, path)
		}
	}
	gone := filepath.Join(home, "worktrees", "project", "gone")
	git(t, repo, "worktree", "add", "-b", "gone", gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}

	res, err := Sweep(SweepOptions{
		Where: agent.AllWorktreeLocations(home), Execute: true, ActiveSessionsKnown: true,
		MinIdle: time.Hour, Now: func() time.Time { return time.Now().Add(24 * time.Hour) },
	}, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range made {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s was left at %s", name, path)
		}
	}
	for name, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
		if class, reason := classOf(t, res, path); class != ClassUnknown || reason != outsideSweptFolders {
			t.Errorf("%s is reported as %s/%s, want it named as outside", name, class, reason)
		}
	}
	if len(res.Worktrees) != len(made)+len(kept) {
		t.Errorf("%d worktrees reported, want %d: %+v", len(res.Worktrees), len(made)+len(kept), res.Worktrees)
	}
	for _, w := range res.Worktrees {
		if w.Repo != "project" && w.Repo != "1a2b" {
			t.Errorf("%s is filed under repository %q", w.Path, w.Repo)
		}
	}
}

func TestSweep_CanBeLimitedToOneRepository(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "worktrees")
	worktree := map[string]string{}
	for _, name := range []string{"archived", "other"} {
		repo := filepath.Join(root, "src", name)
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "init", "-b", "main")
		git(t, repo, "commit", "--allow-empty", "-m", "init")
		worktree[name] = filepath.Join(base, name, "done")
		git(t, repo, "worktree", "add", "-b", "done", worktree[name])
	}

	res, err := Sweep(SweepOptions{
		Where:      agent.WorktreeLocations{Folders: []string{base}},
		Repository: filepath.Join(root, "src", "archived"),
		Execute:    true, ActiveSessionsKnown: true,
	}, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 1 || res.Removed[0] != worktree["archived"] || len(res.Worktrees) != 1 {
		t.Errorf("removed %v of %+v, want only the one repository looked at", res.Removed, res.Worktrees)
	}
	if _, err := os.Stat(worktree["other"]); err != nil {
		t.Errorf("the other repository's worktree is gone: %v", err)
	}
}

// Some harnesses keep all worktrees inside the repository, where looking through
// the shared folders does not find it.
func TestSweep_FindsWorktreesInsideTheRepositoryItIsGiven(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "src", "project")
	git(t, root, "init", "-b", "main", repo)
	git(t, repo, "commit", "--allow-empty", "-m", "init")
	inside := filepath.Join(repo, ".claude", "worktrees", "done")
	git(t, repo, "worktree", "add", "-b", "done", inside)
	opts := SweepOptions{
		Where: agent.WorktreeLocations{
			Folders: []string{filepath.Join(root, "worktrees")}, InRepo: []string{filepath.Join(".claude", "worktrees")},
		},
		Repository: repo, Execute: true, ActiveSessionsKnown: true,
	}

	res, err := Sweep(opts, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Removed, []string{inside}) {
		t.Errorf("removed %v of %+v, want %s", res.Removed, res.Worktrees, inside)
	}

	opts.Repository = filepath.Join(root, "no-such-repository")
	if _, err := Sweep(opts, NewRealSweepDeps(), nil); err == nil {
		t.Error("a repository that cannot be read looks like one with nothing to clean up")
	}
}
