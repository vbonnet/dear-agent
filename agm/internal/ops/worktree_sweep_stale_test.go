package ops

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

const fortnight = 14 * 24 * time.Hour

func staleOpts() SweepOptions {
	opts := executeOpts()
	opts.StaleAfter = fortnight
	return opts
}

// unfinished returns deps with one worktree in each state the merge proof has
// nothing to say about, all unused for a month.
func unfinished() *fakeSweepDeps {
	f := &fakeSweepDeps{
		dirty:    map[string]bool{"/wt/repo/dirty": true},
		unpushed: map[string]bool{"unpushed": true},
		activity: map[string]time.Time{},
		discovered: []DiscoveredWorktree{
			{Path: "/wt/repo/dirty", Repo: "repo", Branch: "dirty"},
			{Path: "/wt/repo/unpushed", Repo: "repo", Branch: "unpushed", Locked: true, LockReason: "added with --lock"},
			{Path: "/wt/repo/detached", Repo: "repo"},
		},
	}
	for _, dw := range f.discovered {
		f.activity[dw.Path] = sweepNow.Add(-30 * 24 * time.Hour)
	}
	return f
}

func TestSweep_StaleWorktreesGoOnceTheirWorkIsSaved(t *testing.T) {
	f := unfinished()
	res, err := Sweep(staleOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 3 || len(f.parked) != 3 {
		t.Fatalf("removed %v after saving %v, want all three", f.removed, f.parked)
	}
	if len(f.delBranch) != 0 {
		t.Errorf("branches %v were deleted; they hold the commits", f.delBranch)
	}
	want := map[string]bool{"/wt/repo/dirty": true, "/wt/repo/unpushed": false, "/wt/repo/detached": false}
	if !maps.Equal(f.removeArgs, want) {
		t.Errorf("removed with force: %v, want %v; git has to refuse if a clean one changed", f.removeArgs, want)
	}
	for _, w := range res.Worktrees {
		if w.Class != ClassStale || w.ParkedRef != f.parked[w.Path] {
			t.Errorf("%s = %s, ref %q; want STALE and where its work is", w.Path, w.Class, w.ParkedRef)
		}
	}
}

func TestSweep_KeepsUnmergedWorktreesByDefault(t *testing.T) {
	f := unfinished()
	if _, err := Sweep(executeOpts(), f, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 0 || len(f.parked) != 0 {
		t.Errorf("removed %v, saved %v; want nothing without StaleAfter", f.removed, f.parked)
	}
}

func TestSweep_StaleKeepsWhatIsNotSafeToRemove(t *testing.T) {
	const wt = "/wt/repo/dirty"
	tests := []struct {
		name      string
		arrange   func(*fakeSweepDeps)
		wantClass Classification
	}{
		{"a file was edited last week", func(f *fakeSweepDeps) {
			f.edited = map[string]time.Time{wt: sweepNow.Add(-7 * 24 * time.Hour)}
		}, ClassDirty},
		{"a session waits for an answer", func(f *fakeSweepDeps) {
			f.awaiting = map[string]bool{wt: true}
		}, ClassAwaitingInput},
		{"its work cannot be saved", func(f *fakeSweepDeps) {
			f.cannotPark = map[string]error{wt: errors.New("holds .env")}
		}, ClassUnknown},
		{"saving its work fails", func(f *fakeSweepDeps) {
			f.parkErr = map[string]error{wt: errors.New("disk full")}
		}, ClassStale},
		{"its lock asks to preserve it", func(f *fakeSweepDeps) {
			f.discovered[0].Locked, f.discovered[0].LockReason = true, "preserve: open question"
		}, ClassUnknown},
		{"a process works in it", func(f *fakeSweepDeps) {
			f.processDirs = []string{wt}
		}, ClassActive},
		{"it is detached and a process works in it", func(f *fakeSweepDeps) {
			f.discovered[0].Branch = ""
			f.processDirs = []string{wt + "/pkg"}
		}, ClassActive},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := unfinished()
			tc.arrange(f)
			res, err := Sweep(staleOpts(), f, nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(f.removed, wt) || slices.Contains(res.Removed, wt) {
				t.Error("it was removed")
			}
			if class, reason := classOf(t, res, wt); class != tc.wantClass {
				t.Errorf("class = %s (%s), want %s", class, reason, tc.wantClass)
			}
		})
	}
}

// The whole path against real git: every kind of unfinished worktree goes, and
// everything it held can be read back from the repository.
// A merge proves that the commits are safe and says nothing about files git
// ignores, which it would delete with the folder.
func TestSweep_MergedWorktreeWithUnsavableFilesStays(t *testing.T) {
	const wt = "/wt/repo/x"
	for _, execute := range []bool{false, true} {
		f := mergedWorktrees("x")
		f.cannotPark = map[string]error{wt: errors.New("holds .env")}
		opts := executeOpts()
		opts.Execute = execute

		res, err := Sweep(opts, f, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.removed) != 0 || len(res.Removed) != 0 || len(f.delBranch) != 0 {
			t.Errorf("execute=%v: removed %v, reported %v, branches %v", execute, f.removed, res.Removed, f.delBranch)
		}
		if w := res.Worktrees[0]; w.Class != ClassUnknown || w.CannotPark != "holds .env" {
			t.Errorf("execute=%v: %s, why %q; want the report to say what holds it", execute, w.Class, w.CannotPark)
		}
	}
}

func TestSweep_MergedWorktreeWithARecentlyEditedIgnoredFileStays(t *testing.T) {
	const wt = "/wt/repo/x"
	f := mergedWorktrees("x")
	f.edited = map[string]time.Time{wt: sweepNow.Add(-time.Hour)}
	res, err := Sweep(executeOpts(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if class, reason := classOf(t, res, wt); class != ClassActive || reason != "recently-used" || len(f.removed) != 0 {
		t.Errorf("got %s/%s, removed %v", class, reason, f.removed)
	}
}

// What git ignores in a merged worktree comes back from the reported ref, and
// the merged branch goes with the folder (OPS-151).
func TestSweep_MergedRealWorktreeKeepsItsIgnoredFiles(t *testing.T) {
	root := t.TempDir()
	repo, base := filepath.Join(root, "src"), filepath.Join(root, "worktrees")
	git(t, root, "init", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*.local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-m", "init")
	wt := filepath.Join(base, "repo", "merged")
	git(t, repo, "worktree", "add", "-b", "merged", wt)
	if err := os.WriteFile(filepath.Join(wt, "settings.local"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Sweep(SweepOptions{
		Where: agent.WorktreeLocations{Folders: []string{base}}, Execute: true, ActiveSessionsKnown: true, MinIdle: time.Hour,
		Now: func() time.Time { return time.Now().Add(24 * time.Hour) },
	}, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) || len(res.Worktrees) != 1 {
		t.Fatalf("the merged worktree is still there: %+v", res)
	}

	restored := filepath.Join(root, "restored")
	git(t, repo, "worktree", "add", "--detach", restored, res.Worktrees[0].ParkedRef)
	if got, err := os.ReadFile(filepath.Join(restored, "settings.local")); err != nil || string(got) != "mine" {
		t.Errorf("restored settings read %q, %v", got, err)
	}
	if err := gittest.Command(t, repo, "rev-parse", "--verify", "--quiet", "refs/heads/merged").Run(); err == nil {
		t.Error("the merged branch is still there")
	}
}

func TestSweep_StaleRealRepositoryLosesNothing(t *testing.T) {
	root := t.TempDir()
	repo, base := filepath.Join(root, "src"), filepath.Join(root, "worktrees")
	git(t, root, "init", "-b", "main", repo)
	git(t, repo, "commit", "--allow-empty", "-m", "init")
	out := func(args ...string) string {
		b, err := gittest.Command(t, repo, args...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	add := func(name string, args ...string) string {
		wt := filepath.Join(base, "repo", name)
		git(t, repo, append([]string{"worktree", "add"}, append(args, wt)...)...)
		return wt
	}
	write := func(path string) {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dirty := add("dirty", "--lock", "-b", "dirty")
	write(filepath.Join(dirty, "history.jsonl"))
	unpushed := add("unpushed", "-b", "unpushed")
	git(t, unpushed, "commit", "--allow-empty", "-m", "never pushed")
	detached := add("detached", "--detach")
	git(t, detached, "commit", "--allow-empty", "-m", "on no branch")
	review := add("review", "--detach")
	env := add("env", "-b", "env")
	write(filepath.Join(env, ".gitignore"))
	if err := os.WriteFile(filepath.Join(env, ".gitignore"), []byte(".env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(env, ".env"))

	opts := SweepOptions{
		Where: agent.WorktreeLocations{Folders: []string{base}}, Execute: true, ActiveSessionsKnown: true,
		MinIdle: time.Hour, StaleAfter: fortnight,
		Now: func() time.Time { return time.Now().Add(30 * 24 * time.Hour) },
	}
	res, err := Sweep(opts, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, wt := range []string{dirty, unpushed, detached, review} {
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %+v", filepath.Base(wt), res.Failed)
		}
	}
	if _, err := os.Stat(filepath.Join(env, ".env")); err != nil {
		t.Errorf("the worktree with ignored settings was removed: %v", err)
	}

	refs := map[string]string{}
	for _, w := range res.Worktrees {
		refs[filepath.Base(w.Path)] = w.ParkedRef
	}
	if got := out("show", refs["dirty"]+":history.jsonl"); got != "history.jsonl" {
		t.Errorf("uncommitted file reads %q", got)
	}
	if got := out("log", "-1", "--format=%s", refs["detached"]); got != "on no branch" {
		t.Errorf("detached commit reads %q", got)
	}
	if got := out("log", "-1", "--format=%s", "unpushed"); got != "never pushed" {
		t.Errorf("branch reads %q", got)
	}
	if refs["review"] != "" || refs["unpushed"] != "" {
		t.Errorf("refs were made for worktrees with nothing to save: %v", refs)
	}
	if n := len(strings.Fields(out("for-each-ref", "--format=%(refname)", "refs/agm/parked"))); n != 2 {
		t.Errorf("%d parked refs, want 2", n)
	}
}

// The folder stays as the sweep found it, and the report names both the refusal
// and the copy that was made.
func TestSweep_RefusedRemovalRestoresTheLockAndNamesTheCopy(t *testing.T) {
	const wt = "/wt/locked"
	f := &fakeSweepDeps{
		discovered: []DiscoveredWorktree{{Path: wt, Repo: "repo", Branch: "b", Locked: true, LockReason: "added with --lock"}},
		ancestor:   map[string]bool{"b": true},
		removeErr:  map[string]error{wt: errors.New("directory not empty")},
	}

	res, err := Sweep(SweepOptions{Execute: true, ActiveSessionsKnown: true}, f, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got, ok := f.relocked[wt]; !ok || got != "added with --lock" {
		t.Errorf("locks put back = %v, want the one with its reason", f.relocked)
	}
	failure := res.Failed[wt]
	for _, want := range []string{"directory not empty", "refs/agm/parked/locked"} {
		if !strings.Contains(failure, want) {
			t.Errorf("failure %q does not mention %q", failure, want)
		}
	}
	if len(res.Removed) != 0 || len(f.delBranch) != 0 {
		t.Errorf("removed %v and branches %v, want nothing", res.Removed, f.delBranch)
	}
}
