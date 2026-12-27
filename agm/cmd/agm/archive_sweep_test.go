package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"github.com/vbonnet/dear-agent/agm/internal/session"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// A session archives itself with --async --cleanup-worktrees. The flag used to
// be read only after a synchronous archive, so it did nothing there.
func TestRepositoryToSweep(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, worktree := filepath.Join(root, "project"), filepath.Join(root, "worktree")
	gittest.InitRepo(t, repo)
	if out, err := gittest.Command(t, repo, "worktree", "add", "-b", "feature", worktree).CombinedOutput(); err != nil {
		t.Fatalf("add worktree: %v\n%s", err, out)
	}
	// Hook settings from another repository must not redirect the sweep.
	other := gittest.NewRepo(t)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	old := cleanupWorktrees
	t.Cleanup(func() { cleanupWorktrees = old })

	session := func(workingDirectory, project string) *ops.GetSessionResult {
		return &ops.GetSessionResult{Session: ops.SessionDetail{WorkingDirectory: workingDirectory, Project: project}}
	}
	tests := []struct {
		name    string
		asked   bool
		session *ops.GetSessionResult
		want    string
	}{
		{"works in a worktree", true, session(worktree, ""), repo},
		{"its worktree is already gone", true, session(filepath.Join(root, "gone"), repo), repo},
		{"has no repository", true, session(root, ""), ""},
		{"was not asked to clean up", false, session(worktree, repo), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanupWorktrees = tc.asked
			if got := repositoryToSweep(tc.session); got != tc.want {
				t.Errorf("repositoryToSweep = %q, want %q", got, tc.want)
			}
		})
	}
}

// worktreeOf adds a worktree of repo that was last used at lastUsed.
func worktreeOf(t *testing.T, repo, name string, lastUsed time.Time) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, name)
	gittest.Run(t, repo, "worktree", "add", "-b", name, wt)
	setLastUsed(t, wt, lastUsed)
	return wt
}

// inDeletedFolder leaves the test in a folder that is gone, as an archive does
// that removed the worktree it was started in.
func inDeletedFolder(t *testing.T) {
	t.Helper()
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
}

func noActiveSessions(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }

// Both ways through the archive command, up to the call that sweeps or starts
// the reaper that does.
func TestArchiveSession_CleanupWorktreesSweepsTheRepository(t *testing.T) {
	const id, name, tmuxName = "sweep-after-archive", "sweep-after", "sweep-after-tmux"
	setup := func(t *testing.T) (repo string) {
		t.Helper()
		_, sessionsDir, cleanup := setupArchiveDryRunTest(t)
		t.Cleanup(cleanup)
		configureSingleArchiveDryRun(t)
		setHumanText(t)
		dryRun, cleanupWorktrees = false, true
		repo = gittest.NewRepo(t)
		if resolved, err := filepath.EvalSymlinks(repo); err == nil {
			repo = resolved
		}
		createArchiveTestSession(t, sessionsDir, id, name, tmuxName, "")
		setArchiveTestProject(t, id, worktreeOf(t, repo, "work", time.Now()))
		return repo
	}

	for _, sweepErr := range []error{nil, errors.New("disk is read-only")} {
		t.Run("synchronous", func(t *testing.T) {
			repo := setup(t)
			restoreSweepFlags(t)
			withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
			original := sweepWorktrees
			t.Cleanup(func() { sweepWorktrees = original })
			var swept []ops.SweepOptions
			sweepWorktrees = func(opts ops.SweepOptions, _ ops.SweepDeps, _ *slog.Logger) (*ops.SweepResult, error) {
				swept = append(swept, opts)
				return &ops.SweepResult{}, sweepErr
			}

			if err := archiveSession(nil, []string{name}); err != nil {
				t.Fatalf("the archive failed because of its cleanup: %v", err)
			}

			if len(swept) != 1 || swept[0].Repository != repo || !swept[0].Execute ||
				swept[0].MinIdle != defaultSweepMinIdle || swept[0].StaleAfter != 0 {
				t.Fatalf("swept %+v, want %s once, with the defaults of the periodic sweep", swept, repo)
			}
			if m := readSessionFromDolt(t, id); m.Lifecycle != manifest.LifecycleArchived {
				t.Errorf("lifecycle = %q, want archived", m.Lifecycle)
			}
			// The next sweep in this process deletes nothing unless it is told to.
			sweepErr = nil
			if err := runWorktreeSweep(&cobra.Command{}, nil); err != nil {
				t.Fatal(err)
			}
			if next := swept[1]; next.Execute || next.Repository != "" {
				t.Errorf("a later dry run got execute=%v, repository=%q", next.Execute, next.Repository)
			}
		})
	}

	t.Run("detached", func(t *testing.T) {
		repo := setup(t)
		asyncArchive = true
		oldClient, oldSpawn := tmuxClient, spawnReaperFn
		t.Cleanup(func() { tmuxClient, spawnReaperFn = oldClient, oldSpawn })
		tmuxClient = &session.MockTmux{Sessions: map[string]bool{tmuxName: true}}
		var toSweep string
		spawnReaperFn = func(_, _, _ string, _ manifest.SessionOutcome, _ bool, sweepRepo string) error {
			toSweep = sweepRepo
			return nil
		}

		if err := archiveSession(nil, []string{name}); err != nil {
			t.Fatal(err)
		}
		if toSweep != repo {
			t.Errorf("the reaper is told to sweep %q, want %q", toSweep, repo)
		}
	})
}

func TestSweepRepositoryPreview(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := gittest.InitRepo(t, filepath.Join(home, "selected"))
	other := gittest.InitRepo(t, filepath.Join(home, "other"))
	work := worktreeOf(t, target, "selected-work", time.Now())
	second := worktreeOf(t, other, "other-work", time.Now())
	t.Setenv("HOME", home)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	restoreSweepFlags(t)
	withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
	old := outputFormat
	outputFormat = "json"
	t.Cleanup(func() { outputFormat = old })
	args := []string{"worktree", "sweep", "--repo", work, "--worktrees-dir", filepath.Dir(work), "--worktrees-dir", filepath.Dir(second), "--no-pr-check"}
	cmd, flags, err := rootCmd.Find(args)
	if err != nil || cmd != worktreeSweepCmd {
		t.Fatalf("resolve command: %v", err)
	}
	if err := cmd.ParseFlags(flags); err != nil {
		t.Fatal(err)
	}
	var runErr error
	stdout := captureStdout(t, func() { runErr = cmd.RunE(cmd, cmd.Flags().Args()) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	var got ops.SweepResult
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("invalid preview: %v, %s", err, stdout)
	}
	if len(got.Worktrees) != 1 || got.Worktrees[0].Path != work || len(got.Removed) > 0 {
		t.Fatalf("preview included other work or removed files: %s", stdout)
	}
	for _, path := range []string{work, second} {
		if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
			t.Fatalf("lost checkout: %v", err)
		}
	}
	if err := cmd.Flags().Set("repo", filepath.Join(home, "absent")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err == nil {
		t.Fatal("an absent --repo must not fall back to scanning every repository")
	}
}

func TestSweepRepositoryAfterArchive_KeepsTheCallersWorktree(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	repo := gittest.InitRepo(t, filepath.Join(home, "src", "project"))
	add := func(name string) string {
		path := filepath.Join(home, "worktrees", "project", name)
		gittest.Run(t, repo, "worktree", "add", "-b", name, path)
		setLastUsed(t, path, time.Now().Add(-48*time.Hour))
		return path
	}
	caller, finished := add("caller"), add("finished")
	withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
	t.Chdir(caller)

	report := captureStream(t, &os.Stderr, func() { sweepRepositoryAfterArchive(repo) })
	if _, err := os.Stat(filepath.Join(caller, ".git")); err != nil || !strings.Contains(report, "self-worktree") {
		t.Errorf("caller was not protected as the current worktree (err=%v): %s", err, report)
	}
	if _, err := os.Stat(finished); !os.IsNotExist(err) {
		t.Errorf("unused sibling still present (err=%v): %s", err, report)
	}
}

// The real sweep, started where the archived session's worktree used to be.
func TestSweepRepositoryAfterArchive_WorksFromADeletedFolder(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	repo := gittest.InitRepo(t, filepath.Join(home, "src", "project"))
	gittest.Run(t, repo, "commit", "--allow-empty", "-m", "init")
	finished := filepath.Join(home, "worktrees", "project", "finished")
	gittest.Run(t, repo, "worktree", "add", "-b", "finished", finished)
	setLastUsed(t, finished, time.Now().Add(-48*time.Hour))
	withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
	inDeletedFolder(t)

	sweepRepositoryAfterArchive(repo)

	if _, err := os.Stat(finished); !os.IsNotExist(err) {
		t.Errorf("the finished worktree is still there (err=%v)", err)
	}
}

// A caller that reads the archive's output gets nothing but the archive's output.
func TestArchiveCleanupReportsBesideTheArchiveOutput(t *testing.T) {
	const kept = "/worktrees/project/kept"
	original, format := sweepWorktrees, outputFormat
	t.Cleanup(func() { sweepWorktrees, outputFormat = original, format })
	sweepWorktrees = func(ops.SweepOptions, ops.SweepDeps, *slog.Logger) (*ops.SweepResult, error) {
		return &ops.SweepResult{Worktrees: []ops.WorktreeStatus{{Path: kept, Class: ops.ClassDirty}}}, nil
	}
	withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
	repo := gittest.NewRepo(t)

	for _, outputFormat = range []string{"text", "json"} {
		var stdout string
		stderr := captureStream(t, &os.Stderr, func() {
			stdout = captureStdout(t, func() { sweepRepositoryAfterArchive(repo) })
		})

		if stdout != "" {
			t.Errorf("-o %s: stdout got %q", outputFormat, stdout)
		}
		if !strings.Contains(stderr, "DIRTY") || !strings.Contains(stderr, kept) || strings.Contains(stderr, "{") {
			t.Errorf("-o %s: stderr has no readable report of the kept worktree: %q", outputFormat, stderr)
		}
	}
}
