package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

	// The only worktree of this one is inside it.
	alone := filepath.Join(home, "src", "alone")
	git(t, home, "init", "-b", "main", alone)
	git(t, alone, "commit", "--allow-empty", "-m", "init")
	inAlone := filepath.Join(alone, ".claude", "worktrees", "in-alone")
	git(t, alone, "worktree", "add", "-b", "in-alone", inAlone)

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
	made["in-alone"] = inAlone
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
		want := "project"
		if w.Path == inAlone {
			want = "alone"
		}
		if w.Repo != want {
			t.Errorf("%s is filed under repository %q, want %q", w.Path, w.Repo, want)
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

// "Nothing is there" and "it could not be read" are different answers. A folder
// that git no longer knows takes up space all the same.
func TestSweep_ReportsWhatItCannotLookUp(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(base, "project", "stray")
	if err := os.MkdirAll(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	link := "gitdir: " + filepath.Join(base, "deleted", ".git", "worktrees", "stray")
	if err := os.WriteFile(filepath.Join(stray, ".git"), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Sweep(SweepOptions{
		Where: agent.WorktreeLocations{Folders: []string{base}}, Execute: true, ActiveSessionsKnown: true,
	}, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if class, reason := classOf(t, res, stray); class != ClassUnknown || !strings.HasPrefix(reason, "lookup-failed") {
		t.Errorf("reported as %s/%s, want it named as a failed lookup", class, reason)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Errorf("it was removed: %v", err)
	}
}

// One folder nobody can read must not keep the whole disk from being cleaned.
func TestSweep_CleansBesideAFolderItCannotRead(t *testing.T) {
	loopedGit := func(t *testing.T, folder string) {
		if err := os.Symlink(".git", filepath.Join(folder, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	noPermission := func(t *testing.T, folder string) {
		if os.Geteuid() == 0 {
			t.Skip("root may read everything")
		}
		if err := os.Chmod(folder, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	}
	tests := []struct {
		name       string
		unreadable string // sorts before the sibling that is swept
		hide       func(*testing.T, string)
	}{
		{"a folder whose .git cannot be read", "worktrees/a", loopedGit},
		{"one a level further down", "worktrees/project/a", loopedGit},
		{"a folder without permission", "worktrees/a", noPermission},
		{"one a level further down without permission", "worktrees/project/a", noPermission},
		{"a whole location", "a-location", noPermission},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(home, "src")
			git(t, home, "init", "-b", "main", repo)
			git(t, repo, "commit", "--allow-empty", "-m", "init")
			done := filepath.Join(home, "worktrees", "project", "done")
			git(t, repo, "worktree", "add", "-b", "done", done)
			unreadable := filepath.Join(home, tc.unreadable)
			if err := os.MkdirAll(unreadable, 0o700); err != nil {
				t.Fatal(err)
			}
			tc.hide(t, unreadable)

			res, err := Sweep(SweepOptions{
				Where: agent.WorktreeLocations{
					Folders: []string{filepath.Join(home, "a-location"), filepath.Join(home, "worktrees")},
				},
				Execute: true, ActiveSessionsKnown: true,
			}, NewRealSweepDeps(), nil)
			if err != nil {
				t.Fatal(err)
			}

			if class, reason := classOf(t, res, unreadable); class != ClassUnknown || !strings.HasPrefix(reason, "lookup-failed") {
				t.Errorf("reported as %s/%s, want it named as a failed lookup", class, reason)
			}
			if _, err := os.Stat(done); !os.IsNotExist(err) {
				t.Errorf("the merged worktree beside it was left: %v", err)
			}
		})
	}
}
