package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

func TestWorktreeSweepCmd_Metadata(t *testing.T) {
	if worktreeSweepCmd.Use != "sweep" {
		t.Errorf("Use = %q", worktreeSweepCmd.Use)
	}
	if worktreeSweepCmd.Short == "" || worktreeSweepCmd.RunE == nil {
		t.Error("Short and RunE must be set")
	}
	// sweep hangs off `agm worktree`, which hangs off root.
	foundSweep := false
	for _, c := range worktreeCmd.Commands() {
		if c == worktreeSweepCmd {
			foundSweep = true
		}
	}
	if !foundSweep {
		t.Error("sweep not registered under worktreeCmd")
	}
	foundGroup := false
	for _, c := range rootCmd.Commands() {
		if c == worktreeCmd {
			foundGroup = true
		}
	}
	if !foundGroup {
		t.Error("worktree group not registered under rootCmd")
	}
}

func TestWorktreeSweepCmd_DefaultsToDryRun(t *testing.T) {
	if sweepExecute {
		t.Error("sweep must default to dry-run (sweepExecute false)")
	}
}

func TestAge(t *testing.T) {
	now := time.Now()
	cases := []struct {
		in   time.Time
		want string
	}{
		{time.Time{}, "?"},
		{now.Add(-30 * time.Minute), "30m"},
		{now.Add(-5 * time.Hour), "5h"},
		{now.Add(-3 * 24 * time.Hour), "3d"},
	}
	for _, c := range cases {
		if got := age(c.in); got != c.want {
			t.Errorf("age(%v) = %q, want %q", c.in, got, c.want)
		}
	}
	if prCol("") != "-" || prCol("MERGED") != "MERGED" {
		t.Error("prCol formatting wrong")
	}
}

func TestPrintSweepReport(t *testing.T) {
	res := &ops.SweepResult{
		Worktrees: []ops.WorktreeStatus{
			{Path: "/w/m", Repo: "r", Branch: "claude/m", Class: ops.ClassMerged, Reason: "pr-merged", PRState: "MERGED"},
			{Path: "/w/d", Repo: "r", Branch: "claude/d", Class: ops.ClassDirty, Reason: "uncommitted-changes"},
			{Path: "/w/o1", Repo: "r", Branch: "claude/o1", Class: ops.ClassOrphaned, Reason: "no-pr", DupCount: 2},
		},
		Removed: []string{"/w/m"},
	}

	var b strings.Builder
	printSweepReport(&b, res, false, false)
	out := b.String()
	for _, want := range []string{
		"CLASS", "MERGED=1 DIRTY=1 ORPHANED=1",
		"Would reap 1", "/w/m", "[dup x2]",
		"Re-run with --execute",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run report missing %q:\n%s", want, out)
		}
	}

	var e strings.Builder
	printSweepReport(&e, res, true, false)
	if !strings.Contains(e.String(), "Reaped 1") {
		t.Errorf("execute report should say Reaped:\n%s", e.String())
	}
	if strings.Contains(e.String(), "Re-run with --execute") {
		t.Errorf("execute report must not nudge to --execute:\n%s", e.String())
	}

	var z strings.Builder
	printSweepReport(&z, &ops.SweepResult{}, false, false)
	if !strings.Contains(z.String(), "No worktrees found.") {
		t.Errorf("empty report wrong:\n%s", z.String())
	}
}

func TestPrintSweepReport_OrphanBranch(t *testing.T) {
	res := &ops.SweepResult{
		Worktrees: []ops.WorktreeStatus{
			{Path: "/w/m", Repo: "r", Branch: "claude/m", Class: ops.ClassMerged, Reason: "pr-merged", PRState: "MERGED"},
			{
				Path: "/w/ob", Repo: "r", Branch: "ce-task", Class: ops.ClassOrphaned, Reason: "no-pr",
				IsOrphanBranch: true, CommitsAboveMergeBase: 3,
			},
		},
		Removed: []string{"/w/m"},
	}

	var b strings.Builder
	printSweepReport(&b, res, false, false)
	out := b.String()
	for _, want := range []string{
		"orphan branch", "ce-task", "commits_above_main=3",
		"open a PR or run `agm worktree sweep --execute`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("orphan section missing %q:\n%s", want, out)
		}
	}

	// --orphan-only mode: only orphan lines
	var oo strings.Builder
	printSweepReport(&oo, res, false, true)
	oout := oo.String()
	if !strings.Contains(oout, "ORPHAN") || !strings.Contains(oout, "ce-task") {
		t.Errorf("orphan-only missing ORPHAN/ce-task:\n%s", oout)
	}
	if strings.Contains(oout, "claude/m") {
		t.Errorf("orphan-only must not list merged worktrees:\n%s", oout)
	}

	// --orphan-only with no orphans
	var no strings.Builder
	printSweepReport(&no, &ops.SweepResult{Worktrees: []ops.WorktreeStatus{
		{Path: "/w/m", Repo: "r", Branch: "claude/m", Class: ops.ClassMerged, Reason: "pr-merged"},
	}}, false, true)
	if !strings.Contains(no.String(), "No orphan branches found.") {
		t.Errorf("orphan-only with no orphans should report empty:\n%s", no.String())
	}
}

func TestPrintSweepReport_SlimmedWorktrees(t *testing.T) {
	res := &ops.SweepResult{
		Worktrees: []ops.WorktreeStatus{{Path: "/w/d", Repo: "r", Class: ops.ClassDirty, Reason: "uncommitted-changes"}},
		Slimmed:   []string{"/w/d"},
	}
	for execute, want := range map[bool]string{
		false: "Would take the committed files of 1 unused worktree(s) off the disk:\n  /w/d\n",
		true:  "Took the committed files of 1 unused worktree(s) off the disk:\n  /w/d\n",
	} {
		var b strings.Builder
		printSweepReport(&b, res, execute, false)
		for _, part := range []string{want, "git sparse-checkout disable"} {
			if !strings.Contains(b.String(), part) {
				t.Errorf("execute=%v: report missing %q:\n%s", execute, part, b.String())
			}
		}
	}
}

// An unattended sweep, such as the post-merge hook's, passes no flag for it.
func TestWorktreeSweep_SlimsAfterADayUnlessToldOtherwise(t *testing.T) {
	flag := worktreeSweepCmd.Flags().Lookup("slim-after")
	for _, tc := range []struct{ given, want string }{{flag.DefValue, "24h0m0s"}, {"0s", "0s"}, {"72h", "72h0m0s"}} {
		withSweepFlags(t, t.TempDir(), true, func(context.Context) (map[string]bool, error) { return nil, nil })
		if err := flag.Value.Set(tc.given); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sweepSlimAfter = defaultSweepSlimAfter })
		got := time.Duration(-1)
		previous := sweepWorktrees
		sweepWorktrees = func(opts ops.SweepOptions, _ ops.SweepDeps, _ *slog.Logger) (*ops.SweepResult, error) {
			got = opts.SlimAfter
			return &ops.SweepResult{}, nil
		}
		t.Cleanup(func() { sweepWorktrees = previous })
		if err := runWorktreeSweep(worktreeSweepCmd, nil); err != nil {
			t.Fatal(err)
		}
		if got.String() != tc.want {
			t.Errorf("--slim-after %s: slim age = %v, want %s", tc.given, got, tc.want)
		}
	}
}

// Without an age there is nothing to slim, and a sweep that silently did nothing
// would read as a clean disk.
func TestWorktreeSweep_SlimOnlyTakesTheDefaultAgeAndRefusesZero(t *testing.T) {
	withSweepFlags(t, t.TempDir(), true, func(context.Context) (map[string]bool, error) { return nil, nil })
	previous := sweepWorktrees
	t.Cleanup(func() { sweepWorktrees, sweepSlimOnly, sweepSlimAfter = previous, false, defaultSweepSlimAfter })
	var got *ops.SweepOptions
	sweepWorktrees = func(opts ops.SweepOptions, _ ops.SweepDeps, _ *slog.Logger) (*ops.SweepResult, error) {
		got = &opts
		return &ops.SweepResult{}, nil
	}
	sweepSlimOnly = true
	if err := worktreeSweepCmd.Flags().Set("slim-after", worktreeSweepCmd.Flags().Lookup("slim-after").DefValue); err != nil {
		t.Fatal(err)
	}
	if err := runWorktreeSweep(worktreeSweepCmd, nil); err != nil || got == nil || !got.SlimOnly || got.SlimAfter != 24*time.Hour {
		t.Errorf("without --slim-after: err = %v, options = %+v", err, got)
	}
	got, sweepSlimAfter = nil, 0
	err := runWorktreeSweep(worktreeSweepCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "--slim-after") || got != nil {
		t.Errorf("with a zero age: err = %v, swept = %v", err, got != nil)
	}
}

// The store that tells which sessions live guards removals. A sweep that removes
// nothing must not stop with it.
func TestWorktreeSweep_SlimOnlyGoesOnWithoutTheSessionStore(t *testing.T) {
	previous := sweepWorktrees
	t.Cleanup(func() { sweepWorktrees, sweepSlimOnly, sweepSlimAfter = previous, false, defaultSweepSlimAfter })
	for _, slimOnly := range []bool{true, false} {
		withSweepFlags(t, t.TempDir(), true, func(context.Context) (map[string]bool, error) {
			return nil, errors.New("no store")
		})
		swept := false
		sweepWorktrees = func(ops.SweepOptions, ops.SweepDeps, *slog.Logger) (*ops.SweepResult, error) {
			swept = true
			return &ops.SweepResult{}, nil
		}
		sweepSlimOnly, sweepSlimAfter = slimOnly, time.Hour
		if err := runWorktreeSweep(worktreeSweepCmd, nil); (err == nil) != slimOnly || swept != slimOnly {
			t.Errorf("slim-only=%v: swept = %v, err = %v", slimOnly, swept, err)
		}
	}
}

// withSweepFlags restores the package-level sweep flags and the live-set seam
// after a test mutates them, so ordering between tests stays irrelevant.
func withSweepFlags(t *testing.T, dir string, execute bool, lookup func(context.Context) (map[string]bool, error)) {
	withSweepLookups(t, dir, execute, lookup, lookup)
}

func withSweepLookups(t *testing.T, dir string, execute bool,
	lookup, executableLookup func(context.Context) (map[string]bool, error),
) {
	t.Helper()
	prevDir, prevExecute, prevLookup, prevExecutableLookup :=
		sweepWorktreesDir, sweepExecute, sweepActiveSessions, sweepExecutableActiveSessions
	t.Cleanup(func() {
		sweepWorktreesDir, sweepExecute, sweepActiveSessions, sweepExecutableActiveSessions =
			prevDir, prevExecute, prevLookup, prevExecutableLookup
	})
	sweepWorktreesDir, sweepExecute, sweepActiveSessions, sweepExecutableActiveSessions =
		dir, execute, lookup, executableLookup
}

func failingActiveSessions(context.Context) (map[string]bool, error) {
	return map[string]bool{}, errors.New("dolt unavailable and tmux fallback failed")
}

// TestWorktreeSweep_ExecuteFailsClosedOnActiveLookupFailure is the ce-3knl.1
// regression at the command layer. The lookup failure used to be a warning;
// the sweep then ran with an empty live set, which is precisely the state in
// which a live worktree at origin/main classifies as reapable.
func TestWorktreeSweep_ExecuteFailsClosedOnActiveLookupFailure(t *testing.T) {
	withSweepFlags(t, t.TempDir(), true, failingActiveSessions)

	err := runWorktreeSweep(worktreeSweepCmd, nil)
	if err == nil {
		t.Fatal("--execute must fail when the active-session lookup fails")
	}
	for _, want := range []string{"active sessions", "refusing to execute"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestWorktreeSweep_ExecuteRejectsTmuxOnlyLiveSet(t *testing.T) {
	tmuxOnly := func(context.Context) (map[string]bool, error) {
		return map[string]bool{"tmux-session": true}, nil
	}
	withSweepLookups(t, t.TempDir(), true, tmuxOnly, failingActiveSessions)

	err := runWorktreeSweep(worktreeSweepCmd, nil)
	if err == nil {
		t.Fatal("--execute must reject a tmux-only live-session lookup")
	}
	if !strings.Contains(err.Error(), "refusing to execute") {
		t.Errorf("error %q does not refuse execution", err)
	}
}

// TestWorktreeSweep_DryRunSurvivesActiveLookupFailure keeps the read-only
// path usable when Dolt and tmux are both unreachable.
func TestWorktreeSweep_DryRunSurvivesActiveLookupFailure(t *testing.T) {
	withSweepFlags(t, t.TempDir(), false, failingActiveSessions)

	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	if err := runWorktreeSweep(cmd, nil); err != nil {
		t.Fatalf("dry run must still classify: %v", err)
	}
}

// The limits only protect anything if the command passes them on, and a caller
// like the disk watchdog relies on the defaults (CLI-75).
func TestWorktreeSweep_PassesItsDefaultLimits(t *testing.T) {
	noSessions := func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }
	withSweepFlags(t, t.TempDir(), true, noSessions)
	var got ops.SweepOptions
	original := sweepWorktrees
	t.Cleanup(func() { sweepWorktrees = original })
	sweepWorktrees = func(opts ops.SweepOptions, _ ops.SweepDeps, _ *slog.Logger) (*ops.SweepResult, error) {
		got = opts
		return &ops.SweepResult{}, nil
	}

	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	if err := runWorktreeSweep(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if got.MinIdle != 6*time.Hour || got.MaxDuration != 8*time.Minute {
		t.Errorf("min idle %v, max duration %v; want 6h and 8m", got.MinIdle, got.MaxDuration)
	}
}
