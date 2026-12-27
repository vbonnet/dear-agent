package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/agent"
	gitpkg "github.com/vbonnet/dear-agent/agm/internal/git"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

// worktreeCmd is the parent for cross-repo worktree maintenance. Unlike
// `agm session reap-worktrees` (on-Stop, single-repo, fires only when a
// session exits cleanly) and `agm admin cleanup-worktrees` (Dolt-tracked
// worktrees only), this group operates by filesystem discovery across every
// repo under ~/worktrees — the backfill path the on-Stop reaper structurally
// cannot cover (pre-existing / killed-session / non-AGM husks).
var worktreeCmd = &cobra.Command{
	Use:   "worktree",
	Short: "Cross-repo git worktree maintenance",
	Long: `Worktree commands operate on the actual worktrees on disk, across every
repo and every harness — independent of session manifests or the on-Stop reaper.

Examples:
  agm worktree sweep            # classify everything (read-only)
  agm worktree sweep --execute  # also reap provably-merged husks`,
	Args: cobra.ArbitraryArgs,
	RunE: groupRunE,
}

var worktreeSweepCmd = &cobra.Command{
	Use:   "sweep",
	Short: "Classify all worktrees and reap the provably-merged ones",
	Long: `Scans the git worktrees that sessions of any harness leave behind,
classifies each, and — only with --execute — removes the ones that are provably
MERGED and clean, deleting their orphaned local branch.

It cleans ~/worktrees, the worktrees sessions add to $CODEX_HOME/worktrees, and
.claude/worktrees and .gemini/worktrees in the repositories found there and in
~/src. The Codex app removes the ones it makes for its own chats. --worktrees-dir
replaces all of these. Worktrees registered anywhere else are listed and never
touched.

This is the backfill the #120 on-Stop reaper cannot do: it runs over the
whole pre-existing population regardless of which session (if any) created a
worktree or whether that session ever fired its Stop hook.

Each worktree is classified as exactly one of:

  ACTIVE         something may still use it: a live AGM/tmux session, a
                 running process of any harness, use within --min-idle, a
                 nested sandbox, or this sweep itself — untouched
  AWAITING_INPUT the session transcript ends with the assistant waiting on
                 the user (AskUserQuestion, or a trailing question) — kept
                 even if it looks merged, so the user can return and answer
  MERGED         branch is an ancestor of the base ref OR its PR is MERGED,
                 and the tree is clean — reaped by --execute, which first saves
                 ignored files other than build output
  DIRTY          uncommitted or untracked changes — never touched
  ORPHANED       clean but not provably merged: a husk (no PR / open PR /
                 closed-unmerged / unpushed commits). Kept; 'unpushed-commits'
                 is real data-loss risk and is surfaced loudly
  STALE          only with --stale-after: unmerged, but unused for that long
                 and its work can be saved — --execute saves it in the
                 repository, then removes the folder and keeps the branch
  UNKNOWN        safety could not be established (probe failed / detached
                 HEAD), or it holds files that cannot be saved, like an ignored
                 .env — kept, fail-safe

The merge test is squash-safe: it never uses ahead/behind (which a
squash-merge inflates to "ahead>0", the bug that lets husks accumulate). It
proves a merge only via ancestor-of-base OR an authoritative 'gh' PR state of
MERGED whose head contains everything on the branch. Worktrees sharing an identical HEAD commit subject within a repo are
flagged as a fan-out duplicate group (report-only).

Dry-run is the default; nothing is removed without --execute. Even with
--execute only MERGED and STALE worktrees are removed — everything else is
reported and left exactly as found (allowlist semantics). Worktrees are removed one by one as
they are classified, longest unused first, so an interrupted sweep keeps the
space it already freed.

Work saved from a STALE worktree is one commit on top of its HEAD, under
refs/agm/parked/ in the same repository. It is never pushed by itself. List and
restore it with git:

  git for-each-ref refs/agm/parked
  git worktree add --detach <folder> <ref>

A worktree stays when its work cannot be saved: another repository inside, an
ignored file that may hold secrets, an unresolved merge, or too much data.

Examples:
  agm worktree sweep
  agm worktree sweep --stale-after 336h
  agm worktree sweep --execute
  agm worktree sweep --no-pr-check
  agm worktree sweep -o json > audit.json
  agm worktree sweep --worktrees-dir ~/worktrees --execute
  agm worktree sweep --orphan-only   # daily audit: branches with commits above main but no PR`,
	Args: cobra.NoArgs,
	RunE: runWorktreeSweep,
}

var (
	sweepExecute      bool
	sweepWorktreesDir []string
	sweepNoPRCheck    bool
	sweepOrphanOnly   bool
	sweepMinIdle      time.Duration
	sweepMaxDuration  time.Duration
	sweepStaleAfter   time.Duration
	sweepRepository   string
)

const (
	// defaultSweepMinIdle outlasts a pause in a working session while still
	// letting a day's finished worktrees go the same day.
	defaultSweepMinIdle = 6 * time.Hour
	// defaultSweepMaxDuration stays inside the disk watchdog's ten-minute
	// limit, so that an unattended sweep reports instead of being killed.
	defaultSweepMaxDuration = 8 * time.Minute
)

func init() {
	rootCmd.AddCommand(worktreeCmd)
	worktreeCmd.AddCommand(worktreeSweepCmd)
	worktreeSweepCmd.Flags().BoolVar(&sweepExecute, "execute", false,
		"Actually remove provably-merged worktrees (default: dry-run only)")
	worktreeSweepCmd.Flags().StringArrayVar(&sweepWorktreesDir, "worktrees-dir", nil,
		"Clean only this directory of worktrees; repeatable (default: where every harness puts them)")
	worktreeSweepCmd.Flags().StringVar(&sweepRepository, "repo", "",
		"Clean only the repository that this checkout or worktree belongs to")
	worktreeSweepCmd.Flags().BoolVar(&sweepNoPRCheck, "no-pr-check", false,
		"Disable the gh PR-state oracle; squash-merged husks kept conservatively")
	worktreeSweepCmd.Flags().BoolVar(&sweepOrphanOnly, "orphan-only", false,
		"Print only orphan branches (commits above main merge-base, no open or merged PR)")
	worktreeSweepCmd.Flags().DurationVar(&sweepMinIdle, "min-idle", defaultSweepMinIdle,
		"Keep worktrees created, checked out or committed in more recently than this (0 disables)")
	worktreeSweepCmd.Flags().DurationVar(&sweepStaleAfter, "stale-after", 0,
		"Also reap unmerged worktrees unused for this long, after saving their work (0 keeps them all)")
	worktreeSweepCmd.Flags().DurationVar(&sweepMaxDuration, "max-duration", defaultSweepMaxDuration,
		"With --execute, stop starting on worktrees after this long and report the rest (0 disables)")
}

// The regular lookup preserves tmux fallback for dry-run reporting. Execute
// must use the authoritative store: a live API-only session has no tmux pane.
var (
	sweepActiveSessions           = getActiveSessions
	sweepExecutableActiveSessions = getActiveSessionsFromDolt
	sweepWorktrees                = ops.Sweep
)

// sweepRequest is one run of the sweep. Other commands start one with a request of
// their own, because the flags of `agm worktree sweep` are shared by the process:
// setting --execute there would turn a later dry run into a deletion.
type sweepRequest struct {
	folders     []string // instead of the default locations
	repository  string   // any path in it; "" for every repository
	execute     bool
	noPRCheck   bool
	orphanOnly  bool
	asJSON      bool
	minIdle     time.Duration
	maxDuration time.Duration
	staleAfter  time.Duration
}

func runWorktreeSweep(cmd *cobra.Command, _ []string) error {
	return sweepRequest{
		folders: sweepWorktreesDir, repository: sweepRepository,
		execute: sweepExecute, noPRCheck: sweepNoPRCheck, orphanOnly: sweepOrphanOnly,
		asJSON:  outputFormat == "json",
		minIdle: sweepMinIdle, maxDuration: sweepMaxDuration, staleAfter: sweepStaleAfter,
	}.run(cmd.OutOrStdout())
}

func (r sweepRequest) run(out io.Writer) error {
	// The post-merge hook starts this, and git gives hooks a repository to work on.
	if err := gitpkg.ForgetInheritedRepository(); err != nil {
		return err
	}
	ctx := context.Background()

	where := agent.WorktreeLocations{Folders: r.folders}
	if len(r.folders) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate the home directory: %w", err)
		}
		where = agent.AllWorktreeLocations(home)
	}

	repository := ""
	if r.repository != "" {
		var err error
		if repository, err = gitpkg.MainWorktreePath(r.repository); err != nil {
			return fmt.Errorf("resolve --repo: %w", err)
		}
	}

	// Active-session set: dry-run reporting may fall back to tmux, but --execute
	// must use Dolt's authoritative lifecycle records. A failed lookup is fatal
	// for --execute: fewer ACTIVE matches is not "more
	// conservative" for a command that deletes — it is exactly how two live
	// worktrees were reaped during the 2026-07-10 audit (ce-3knl.1). The
	// merge/dirty guards do not compensate, because a live worktree sitting
	// clean at origin/main classifies as MERGED (ce-3ch7).
	lookup := sweepActiveSessions
	if r.execute {
		lookup = sweepExecutableActiveSessions
	}
	active, err := lookup(ctx)
	activeKnown := err == nil
	if err != nil {
		if r.execute {
			return fmt.Errorf("could not query active sessions (%w): refusing to execute a "+
				"sweep that cannot prove which worktrees are live — re-run without --execute "+
				"to classify only", err)
		}
		fmt.Fprintf(os.Stderr,
			"Warning: could not query active sessions (%v); dry-run classification only, "+
				"--execute would refuse to run\n", err)
	}

	// Resolve self from the cwd's repo (the swept folders are not git repos
	// themselves, so currentWorktreeTopLevel must look up the repo containing the
	// cwd) so a sweep run from inside a worktree never reaps itself.
	selfRepo := ""
	if wd, wdErr := os.Getwd(); wdErr == nil {
		selfRepo = wd
	}

	opts := ops.SweepOptions{
		Where:               where,
		Repository:          repository,
		Execute:             r.execute,
		CheckPR:             !r.noPRCheck,
		ActiveSessions:      active,
		ActiveSessionsKnown: activeKnown,
		SelfPath:            currentWorktreeTopLevel(selfRepo),
		MinIdle:             r.minIdle,
		MaxDuration:         r.maxDuration,
		StaleAfter:          r.staleAfter,
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	res, err := sweepWorktrees(opts, ops.NewRealSweepDeps(), logger)
	if err != nil {
		return fmt.Errorf("sweep failed: %w", err)
	}

	if r.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	printSweepReport(out, res, r.execute, r.orphanOnly)
	return nil
}

func printSweepReport(out io.Writer, res *ops.SweepResult, execute, orphanOnly bool) {
	if orphanOnly {
		printOrphanBranchReport(out, res)
		return
	}
	if len(res.Worktrees) == 0 {
		_, _ = fmt.Fprintln(out, "No worktrees found.")
		return
	}
	printWorktreeTable(out, res)
	printReapedSection(out, res, execute)
	printOrphanSection(out, res)
	printFailedSection(out, res)
}

func printWorktreeTable(out io.Writer, res *ops.SweepResult) {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "CLASS\tREPO\tBRANCH\tAGE\tPR\tREASON\tPATH")
	for _, s := range res.Worktrees {
		branch := s.Branch
		if branch == "" {
			branch = "(detached)"
		}
		reason := s.Reason
		if s.CannotPark != "" {
			reason += " [" + s.CannotPark + "]"
		}
		if s.DupCount > 1 {
			reason = fmt.Sprintf("%s [dup x%d]", reason, s.DupCount)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			s.Class, s.Repo, branch, age(s.LastCommit), prCol(s.PRState), reason, s.Path)
	}
	_ = w.Flush()

	counts := res.Counts()
	classOrder := []ops.Classification{
		ops.ClassActive, ops.ClassAwaitingInput, ops.ClassMerged, ops.ClassStale,
		ops.ClassDirty, ops.ClassOrphaned, ops.ClassUnknown,
	}
	_, _ = fmt.Fprintf(out, "\n%d worktree(s):", len(res.Worktrees))
	for _, c := range classOrder {
		if n := counts[c]; n > 0 {
			_, _ = fmt.Fprintf(out, " %s=%d", c, n)
		}
	}
	_, _ = fmt.Fprintln(out)
}

func printReapedSection(out io.Writer, res *ops.SweepResult, execute bool) {
	if len(res.Removed) == 0 {
		_, _ = fmt.Fprintln(out, "\nNothing is provably reapable.")
		return
	}
	sort.Strings(res.Removed)
	verb := "Would reap"
	if execute {
		verb = "Reaped"
	}
	class := map[string]ops.WorktreeStatus{}
	for _, w := range res.Worktrees {
		class[w.Path] = w
	}
	_, _ = fmt.Fprintf(out, "\n%s %d worktree(s):\n", verb, len(res.Removed))
	for _, p := range res.Removed {
		w := class[p]
		_, _ = fmt.Fprintf(out, "  %s  (%s)\n", p, reapedNote(w, execute))
	}
	if !execute {
		_, _ = fmt.Fprintln(out, "\nRe-run with --execute to remove the worktrees above.")
	}
}

// reapedNote says where the work of a removed worktree is now.
func reapedNote(w ops.WorktreeStatus, execute bool) string {
	switch {
	case w.ParkedRef != "":
		return string(w.Class) + ", saved in " + w.ParkedRef
	case w.Class != ops.ClassStale:
		return string(w.Class)
	case !execute:
		return "STALE, its work is saved first"
	case w.Branch != "":
		return "STALE, kept in branch " + w.Branch
	default:
		return "STALE, already in the base branch"
	}
}

func printFailedSection(out io.Writer, res *ops.SweepResult) {
	if len(res.Failed) == 0 {
		return
	}
	paths := make([]string, 0, len(res.Failed))
	for p := range res.Failed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	_, _ = fmt.Fprintf(out, "\n%d removal(s) failed:\n", len(paths))
	for _, p := range paths {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", p, res.Failed[p])
	}
}

// printOrphanSection prints the orphan-branch subsection inside the normal
// sweep report. It is a no-op when no orphan branches are detected.
func printOrphanSection(out io.Writer, res *ops.SweepResult) {
	var orphans []ops.WorktreeStatus
	for _, s := range res.Worktrees {
		if s.IsOrphanBranch {
			orphans = append(orphans, s)
		}
	}
	if len(orphans) == 0 {
		return
	}
	_, _ = fmt.Fprintf(out, "\n%d orphan branch(es) — commits above main, no open or merged PR:\n", len(orphans))
	for _, s := range orphans {
		_, _ = fmt.Fprintf(out, "  %s  branch=%s  commits_above_main=%d  path=%s\n",
			s.Repo, s.Branch, s.CommitsAboveMergeBase, s.Path)
	}
	_, _ = fmt.Fprintln(out, "  → open a PR or run `agm worktree sweep --execute` to remove")
}

// printOrphanBranchReport is the --orphan-only mode: prints ONLY orphan-branch
// worktrees, one per line (suitable for piping into daily audit scripts).
func printOrphanBranchReport(out io.Writer, res *ops.SweepResult) {
	found := false
	for _, s := range res.Worktrees {
		if !s.IsOrphanBranch {
			continue
		}
		found = true
		_, _ = fmt.Fprintf(out, "ORPHAN  repo=%-20s  branch=%-40s  commits=%d  path=%s\n",
			s.Repo, s.Branch, s.CommitsAboveMergeBase, s.Path)
	}
	if !found {
		_, _ = fmt.Fprintln(out, "No orphan branches found.")
	}
}

func age(t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func prCol(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
