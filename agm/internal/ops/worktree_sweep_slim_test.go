package ops

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func slimOpts() SweepOptions {
	opts := executeOpts()
	opts.SlimAfter = 24 * time.Hour
	return opts
}

// unfinishedWorktree returns deps with one worktree that a sweep keeps, because
// its branch is not merged, and that nothing has used for three days.
func unfinishedWorktree(path string) *fakeSweepDeps {
	return &fakeSweepDeps{
		discovered: []DiscoveredWorktree{{Path: path, Repo: "repo", Branch: "feature"}},
		activity:   map[string]time.Time{path: sweepNow.Add(-72 * time.Hour)},
		unpushed:   map[string]bool{"feature": true},
	}
}

// Worktrees that hold unfinished work can't go, and they are most of the disk.
// Nearly all of that is files that git can bring back.
func TestSweep_SlimsWhatItKeeps(t *testing.T) {
	const wt = "/wt/repo/unfinished"
	tests := []struct {
		name    string
		arrange func(*fakeSweepDeps, *SweepOptions)
		want    bool
	}{
		{"unpushed commits", func(*fakeSweepDeps, *SweepOptions) {}, true},
		{"uncommitted changes", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.dirty = map[string]bool{wt: true}
			f.lastEdit = map[string]time.Time{wt: sweepNow.Add(-48 * time.Hour)}
		}, true},
		{"detached checkout", func(f *fakeSweepDeps, _ *SweepOptions) { f.discovered[0].Branch = "" }, true},
		{"lock of a session that is gone", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.discovered[0].Locked, f.discovered[0].LockReason = true, "session:gone"
		}, true},

		{"no slim age", func(_ *fakeSweepDeps, o *SweepOptions) { o.SlimAfter = 0 }, false},
		{"committed in since", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.activity[wt] = sweepNow.Add(-23 * time.Hour)
		}, false},
		{"last use unknown, with the idle check off", func(f *fakeSweepDeps, o *SweepOptions) {
			f.activityErr = map[string]error{wt: errors.New("no HEAD log")}
			o.MinIdle = 0
		}, false},
		{"last use missing without an error", func(f *fakeSweepDeps, o *SweepOptions) {
			f.activity[wt] = time.Time{}
			o.MinIdle = 0
		}, false},
		{"edited since", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.dirty = map[string]bool{wt: true}
			f.lastEdit = map[string]time.Time{wt: sweepNow.Add(-23 * time.Hour)}
		}, false},
		{"a process works in a detached checkout", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.discovered[0].Branch = ""
			f.processDirs = []string{wt + "/cmd"}
		}, false},
		{"a live session", func(_ *fakeSweepDeps, o *SweepOptions) {
			o.ActiveSessions = map[string]bool{"feature": true}
		}, false},
		{"a session that waits for an answer", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.awaiting = map[string]bool{wt: true}
		}, false},
		{"a lock that asks to keep it", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.discovered[0].Locked, f.discovered[0].LockReason = true, "keep: review"
		}, false},
		{"locked with a note", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.discovered[0].Locked, f.discovered[0].LockReason = true, "active review of the rollout"
		}, false},
		{"slim already, or a deletion in the way", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.cannotSlim = map[string]bool{wt: true}
		}, false},
		{"its edits can't be read", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.lastEditErr = map[string]error{wt: errors.New("unreadable")}
		}, false},
		{"its state can't be read", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.canSlimErr = map[string]error{wt: errors.New("unreadable")}
		}, false},
		{"merged, so it goes as a whole", func(f *fakeSweepDeps, _ *SweepOptions) {
			f.ancestor = map[string]bool{"feature": true}
		}, false},
		{"merged, in a sweep that only slims", func(f *fakeSweepDeps, o *SweepOptions) {
			f.ancestor = map[string]bool{"feature": true}
			o.SlimOnly = true
		}, true},
		{"merged and just created, in a sweep that only slims", func(f *fakeSweepDeps, o *SweepOptions) {
			f.ancestor = map[string]bool{"feature": true}
			f.activity[wt] = sweepNow.Add(-7 * time.Hour)
			o.SlimOnly = true
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, execute := range []bool{true, false} {
				f, opts := unfinishedWorktree(wt), slimOpts()
				opts.Execute = execute
				tc.arrange(f, &opts)
				res, err := Sweep(opts, f, nil)
				if err != nil {
					t.Fatal(err)
				}
				var planned, done []string
				if tc.want {
					planned = []string{wt}
				}
				if execute {
					done = planned
				}
				if !slices.Equal(res.Slimmed, planned) {
					t.Errorf("execute=%v: reported as slimmed: %v, want %v", execute, res.Slimmed, planned)
				}
				if opts.SlimOnly && len(res.Removed)+len(f.removed) != 0 {
					t.Errorf("execute=%v: a sweep that only slims removed %v", execute, res.Removed)
				}
				if !slices.Equal(f.slimmed, done) {
					t.Errorf("execute=%v: slimmed: %v, want %v", execute, f.slimmed, done)
				}
			}
		})
	}
}

// A worktree that keeps its size because it could not be inspected must not look
// like one that had nothing to give back.
func TestSweep_ReportsWhatItCouldNotInspectForSlimming(t *testing.T) {
	const wt = "/wt/repo/unfinished"
	unreadable := map[string]error{wt: errors.New("unreadable")}
	for name, arrange := range map[string]func(*fakeSweepDeps){
		"its edits": func(f *fakeSweepDeps) { f.lastEditErr = unreadable },
		"its state": func(f *fakeSweepDeps) { f.canSlimErr = unreadable },
	} {
		f := unfinishedWorktree(wt)
		arrange(f)
		res, err := Sweep(slimOpts(), f, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Failed[wt] != "slim: unreadable" || len(res.Slimmed)+len(f.slimmed) != 0 {
			t.Errorf("%s: failed = %v, slimmed = %v", name, res.Failed, f.slimmed)
		}
	}
}

// A sweep runs after every pull, and reading the state of a large worktree takes
// a while. One that is slim already must not cost that every time.
func TestSweep_DoesNotReadTheFilesOfASlimWorktree(t *testing.T) {
	const wt = "/wt/repo/unfinished"
	f := unfinishedWorktree(wt)
	f.cannotSlim = map[string]bool{wt: true}
	if _, err := Sweep(slimOpts(), f, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.editsRead) != 0 {
		t.Errorf("looked for edits in %v", f.editsRead)
	}
}

func TestSweep_ReportsAWorktreeThatCouldNotBeSlimmed(t *testing.T) {
	const wt = "/wt/repo/unfinished"
	f := unfinishedWorktree(wt)
	f.slimErr = map[string]error{wt: errors.New("index.lock exists")}
	res, err := Sweep(slimOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Slimmed) != 0 || res.Failed[wt] != "slim: index.lock exists" {
		t.Errorf("slimmed = %v, failed = %v", res.Slimmed, res.Failed)
	}
}

// A session store that can't be read stops every removal. It is no reason to let
// the disk fill up.
func TestSweep_SlimsWithoutTheSessionStore(t *testing.T) {
	const wt = "/wt/repo/unfinished"
	opts := slimOpts()
	opts.ActiveSessionsKnown = false
	if _, err := Sweep(opts, unfinishedWorktree(wt), nil); !errors.Is(err, ErrActiveSessionsUnknown) {
		t.Errorf("a sweep that may remove worktrees: err = %v, want ErrActiveSessionsUnknown", err)
	}
	opts.SlimOnly = true
	f := unfinishedWorktree(wt)
	if _, err := Sweep(opts, f, nil); err != nil || !slices.Equal(f.slimmed, []string{wt}) {
		t.Errorf("a sweep that only slims: slimmed %v, err = %v", f.slimmed, err)
	}
	f = unfinishedWorktree(wt)
	f.processErr = errors.New("no lsof")
	if _, err := Sweep(opts, f, nil); !errors.Is(err, ErrProcessScanFailed) || len(f.slimmed) != 0 {
		t.Errorf("without a process list: slimmed %v, err = %v", f.slimmed, err)
	}
}

// The next sweep leaves a slim worktree alone, and its work is still there.
func TestSweep_RealWorktreeIsSlimmedOnce(t *testing.T) {
	root := t.TempDir()
	repo, wt := filepath.Join(root, "src"), filepath.Join(root, "worktrees", "repo", "unfinished")
	git(t, root, "init", "-b", "main", repo)
	tracked := filepath.Join("pkg", "tracked.go")
	for _, dir := range []string{repo} {
		if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tracked), []byte("package pkg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-m", "init")
	git(t, repo, "worktree", "add", "-b", "unfinished", wt)
	note := filepath.Join(wt, "pkg", "note.md")
	if err := os.WriteFile(note, []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := NewRealSweepDeps()
	opts := slimOpts()
	opts.WorktreesBase, opts.CheckPR = filepath.Join(root, "worktrees"), false
	opts.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	for i, want := range [][]string{{wt}, nil} {
		res, err := Sweep(opts, deps, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Slimmed) != len(want) || len(res.Removed) != 0 || len(res.Failed) != 0 {
			t.Errorf("sweep %d: slimmed %v, removed %v, failed %v, want slimmed %v", i+1, res.Slimmed, res.Removed, res.Failed, want)
		}
		if _, err := os.Stat(filepath.Join(wt, tracked)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("sweep %d: the committed file is still on the disk: %v", i+1, err)
		}
		if content, err := os.ReadFile(note); err != nil || string(content) != "work\n" {
			t.Errorf("sweep %d: the untracked file holds %q, %v", i+1, content, err)
		}
	}
	git(t, wt, "sparse-checkout", "disable")
	if _, err := os.Stat(filepath.Join(wt, tracked)); err != nil {
		t.Errorf("the committed file did not come back: %v", err)
	}
}
