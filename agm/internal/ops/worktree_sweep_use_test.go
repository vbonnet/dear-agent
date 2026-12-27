package ops

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var sweepNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// mergedWorktrees returns deps in which every named worktree is clean and
// merged, so that only evidence of use can keep it.
func mergedWorktrees(names ...string) *fakeSweepDeps {
	f := &fakeSweepDeps{ancestor: map[string]bool{}, activity: map[string]time.Time{}}
	for i, n := range names {
		p := filepath.Join("/wt/repo", n)
		f.discovered = append(f.discovered, DiscoveredWorktree{Path: p, Repo: "repo", Branch: n})
		f.ancestor[n] = true
		f.activity[p] = sweepNow.Add(-time.Duration(100-i) * time.Hour)
	}
	return f
}

func executeOpts() SweepOptions {
	return SweepOptions{
		Execute: true, ActiveSessionsKnown: true, CheckPR: true,
		MinIdle: 6 * time.Hour, Now: func() time.Time { return sweepNow },
	}
}

func classOf(t *testing.T, res *SweepResult, path string) (Classification, string) {
	t.Helper()
	for _, w := range res.Worktrees {
		if w.Path == path {
			return w.Class, w.Reason
		}
	}
	t.Fatalf("%s is not in the report", path)
	return "", ""
}

// A session of an app that agm did not start is in no session store. Its fresh
// worktree is clean and level with the base, exactly like a merged one.
func TestSweep_KeepsWorktreesThatAreInUseWithoutASessionRecord(t *testing.T) {
	const wt = "/wt/repo/fresh"
	tests := []struct {
		name       string
		arrange    func(*fakeSweepDeps)
		wantClass  Classification
		wantReason string
	}{
		{
			name:       "created an hour ago",
			arrange:    func(f *fakeSweepDeps) { f.activity[wt] = sweepNow.Add(-time.Hour) },
			wantClass:  ClassActive,
			wantReason: "recently-used",
		},
		{
			name:       "a process works in a subdirectory",
			arrange:    func(f *fakeSweepDeps) { f.processDirs = []string{"/", wt + "/pkg/sub"} },
			wantClass:  ClassActive,
			wantReason: "process-running",
		},
		{
			name:       "its last use cannot be read",
			arrange:    func(f *fakeSweepDeps) { f.activityErr = map[string]error{wt: errors.New("unreadable")} },
			wantClass:  ClassUnknown,
			wantReason: "activity-check-failed",
		},
		{
			name: "another worktree lives inside it",
			arrange: func(f *fakeSweepDeps) {
				f.discovered = append(f.discovered, DiscoveredWorktree{Path: wt + "/inner", Repo: "repo", Branch: "inner"})
			},
			wantClass:  ClassUnknown,
			wantReason: "holds-another-worktree",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := mergedWorktrees("fresh")
			tc.arrange(f)
			res, err := Sweep(executeOpts(), f, nil)
			if err != nil {
				t.Fatal(err)
			}
			if class, reason := classOf(t, res, wt); class != tc.wantClass || reason != tc.wantReason {
				t.Errorf("got %s/%s, want %s/%s", class, reason, tc.wantClass, tc.wantReason)
			}
			if slices.Contains(f.removed, wt) || slices.Contains(f.delBranch, "fresh") {
				t.Errorf("a worktree in use was removed: worktrees %v, branches %v", f.removed, f.delBranch)
			}
		})
	}
}

// A sibling whose name merely starts the same is not inside the worktree.
func TestSweep_ProcessInASiblingDoesNotKeepAWorktree(t *testing.T) {
	f := mergedWorktrees("fix")
	f.processDirs = []string{"/wt/repo/fix-two"}
	if _, err := Sweep(executeOpts(), f, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.removed, "/wt/repo/fix") {
		t.Error("the idle worktree was kept because of a process next to it")
	}
}

func TestSweep_ExecuteRefusesWhenProcessesCannotBeListed(t *testing.T) {
	f := mergedWorktrees("a")
	f.processErr = errors.New("lsof: not permitted")
	if _, err := Sweep(executeOpts(), f, nil); !errors.Is(err, ErrProcessScanFailed) {
		t.Fatalf("err = %v, want ErrProcessScanFailed", err)
	}
	if len(f.removed) != 0 {
		t.Errorf("removed %v without knowing what is in use", f.removed)
	}

	dry := executeOpts()
	dry.Execute = false
	res, err := Sweep(dry, f, nil)
	if err != nil || len(res.Worktrees) != 1 {
		t.Fatalf("dry run = %+v, %v; want it to classify", res, err)
	}
}

// Callers run the sweep under a time limit. One that decides everything before
// it removes anything is killed with nothing done, every time.
func TestSweep_RemovesEachWorktreeBeforeLookingAtTheNext(t *testing.T) {
	f := mergedWorktrees("oldest", "older", "old")
	var classifiedAtFirstRemoval int
	f.onRemove = func(string) {
		if classifiedAtFirstRemoval == 0 {
			classifiedAtFirstRemoval = len(f.isDirtyN)
		}
	}
	if _, err := Sweep(executeOpts(), f, nil); err != nil {
		t.Fatal(err)
	}
	if classifiedAtFirstRemoval != 1 {
		t.Errorf("%d worktrees were classified before the first removal, want 1", classifiedAtFirstRemoval)
	}
	want := []string{"/wt/repo/oldest", "/wt/repo/older", "/wt/repo/old"}
	if !slices.Equal(f.removed, want) {
		t.Errorf("removed in order %v, want longest unused first %v", f.removed, want)
	}
}

func TestSweep_StopsAtItsTimeLimitAndReportsTheRest(t *testing.T) {
	f := mergedWorktrees("oldest", "older", "old")
	opts := executeOpts()
	now := sweepNow
	opts.Now = func() time.Time { return now }
	opts.MaxDuration = time.Minute
	f.onRemove = func(string) { now = now.Add(2 * time.Minute) }

	res, err := Sweep(opts, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.removed, []string{"/wt/repo/oldest"}) {
		t.Errorf("removed %v, want only the first one", f.removed)
	}
	for _, p := range []string{"/wt/repo/older", "/wt/repo/old"} {
		if class, reason := classOf(t, res, p); class != ClassUnknown || reason != "not-checked-time-limit" {
			t.Errorf("%s = %s/%s, want it reported as not checked", p, class, reason)
		}
	}
}

func TestSweep_KeepsCommitsMadeAfterThePullRequestMerged(t *testing.T) {
	f := mergedWorktrees("landed", "went-on")
	f.ancestor = nil
	f.prState = map[string]string{"landed": "MERGED", "went-on": "MERGED"}
	f.prKnown = map[string]bool{"landed": true, "went-on": true}
	f.beyondPR = map[string]bool{"went-on": true}
	f.unpushed = map[string]bool{"went-on": true}

	res, err := Sweep(executeOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.removed, []string{"/wt/repo/landed"}) || !slices.Equal(f.delBranch, []string{"landed"}) {
		t.Errorf("removed %v and deleted %v, want only the branch that fully landed", f.removed, f.delBranch)
	}
	if class, reason := classOf(t, res, "/wt/repo/went-on"); class != ClassOrphaned || reason != "commits-after-merged-pr" {
		t.Errorf("went-on = %s/%s", class, reason)
	}
}

// aliasedFolder makes a folder and a symlink to it, and returns the symlink and
// the folder's physical path.
func aliasedFolder(t *testing.T) (alias, physical string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical = filepath.Join(dir, "physical")
	if err := os.MkdirAll(filepath.Join(physical, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias = filepath.Join(dir, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	return alias, physical
}

// A worktree can be registered through a symlink. What uses it is still found
// where it physically is.
func TestSweep_SeesUseThroughASymlink(t *testing.T) {
	alias, physical := aliasedFolder(t)
	tests := []struct {
		name       string
		arrange    func(*fakeSweepDeps)
		wantReason string
	}{
		{"a process works in it", func(f *fakeSweepDeps) {
			f.processDirs = []string{filepath.Join(physical, "pkg")}
		}, "process-running"},
		{"another worktree lives inside it", func(f *fakeSweepDeps) {
			f.discovered = append(f.discovered, DiscoveredWorktree{Path: filepath.Join(physical, "inner"), Repo: "repo", Branch: "inner"})
		}, "holds-another-worktree"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := mergedWorktrees("x")
			f.discovered[0].Path = alias
			f.activity[alias] = sweepNow.Add(-100 * time.Hour)
			tc.arrange(f)

			res, err := Sweep(executeOpts(), f, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, reason := classOf(t, res, alias); reason != tc.wantReason {
				t.Errorf("reason = %s, want %s", reason, tc.wantReason)
			}
		})
	}
}

// Somebody who locks a worktree while the sweep runs wants to keep it.
func TestSweep_KeepsAWorktreeLockedMeanwhile(t *testing.T) {
	f := mergedWorktrees("x")
	const wt = "/wt/repo/x"
	f.removeErr = map[string]error{wt: errors.New("cannot remove a locked working tree, lock reason: keep")}

	res, err := Sweep(executeOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.unlocked) != 0 {
		t.Errorf("unlocked %v", f.unlocked)
	}
	if !strings.Contains(res.Failed[wt], "lock reason: keep") {
		t.Errorf("failure = %q, want git's own reason", res.Failed[wt])
	}
}

// Whatever the idle time is, a sweep that cannot read the last use does not know.
func TestSweep_KeepsAnUnreadableLastUseWithoutAnIdleTime(t *testing.T) {
	const wt = "/wt/repo/done"
	f := mergedWorktrees("done")
	f.activityErr = map[string]error{wt: errors.New("unreadable")}
	opts := executeOpts()
	opts.MinIdle = 0

	res, err := Sweep(opts, f, nil)
	if err != nil {
		t.Fatal(err)
	}

	if class, reason := classOf(t, res, wt); class != ClassUnknown || reason != "activity-check-failed" {
		t.Errorf("got %s/%s", class, reason)
	}
	if len(f.removed) > 0 {
		t.Errorf("removed %v", f.removed)
	}
}

func TestSweep_DoesNotCallABranchOrphanedWhenItsPullRequestCannotBeCompared(t *testing.T) {
	f := mergedWorktrees("done")
	f.ancestor = nil
	f.prState = map[string]string{"done": "MERGED"}
	f.prKnown = map[string]bool{"done": true}
	f.beyondPRErr = map[string]error{"done": errors.New("offline")}

	res, err := Sweep(executeOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}

	if class, reason := classOf(t, res, "/wt/repo/done"); class != ClassUnknown || reason != "merged-pr-head-unverified" {
		t.Errorf("got %s/%s", class, reason)
	}
}
