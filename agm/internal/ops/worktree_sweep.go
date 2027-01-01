package ops

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	gitpkg "github.com/vbonnet/dear-agent/agm/internal/git"
	"github.com/vbonnet/dear-agent/agm/internal/ops/wtpolicy"
)

// Classification is the verdict for one worktree. Exactly one of these is
// assigned per worktree, and ONLY ClassMerged is ever auto-removed in
// execute mode — every other class is reported and kept. This allowlist
// stance (delete only what positively proves reapable) is the lesson of the
// 2026-05-{01,15,17} sprawl retros: a denylist sweep eventually eats
// unmerged work.
type Classification string

const (
	// ClassActive means something may still be using it: a live AGM/tmux
	// session, a running process of any harness, recent activity, a running
	// session's nested sandbox sub-worktree, or the sweep itself.
	ClassActive Classification = "ACTIVE"
	// ClassMerged means provably landed — branch is an ancestor of the base
	// ref (fast-forward / merge-commit) OR its PR state is MERGED (squash).
	// The only reapable class.
	ClassMerged Classification = "MERGED"
	// ClassAwaitingInput means the session's transcript ends with the
	// assistant waiting on the user (an AskUserQuestion tool call, or a
	// trailing question / question phrase). Kept and surfaced even if it
	// would otherwise look merged/clean — the user must be able to return
	// and answer. Outranks the merge/dirty oracles.
	ClassAwaitingInput Classification = "AWAITING_INPUT"
	// ClassDirty means uncommitted or untracked changes are present. Never
	// reaped — a clean reap must never destroy work never committed.
	ClassDirty Classification = "DIRTY"
	// ClassOrphaned means clean, not active, but NOT provably merged — a
	// husk (no PR / open PR / closed-unmerged / unpushed commits). Kept and
	// surfaced; the Reason distinguishes the sub-cases (unpushed-commits is
	// real, unrecoverable data-loss risk).
	ClassOrphaned Classification = "ORPHANED"
	// ClassStale means nothing has used the worktree for a long time, and it is
	// not merged: it is dirty, unpushed, detached or never got a pull request.
	// It can still go, because its work is saved in the repository first. It is
	// assigned only when the caller sets SweepOptions.StaleAfter.
	ClassStale Classification = "STALE"
	// ClassUnknown means safety could not be positively established (status,
	// ancestor, base-ref, or main-repo probe failed; detached HEAD). Kept,
	// fail-safe.
	ClassUnknown Classification = "UNKNOWN"
)

// Reapable reports whether execute-mode is allowed to remove this class.
func (c Classification) Reapable() bool { return c == ClassMerged || c == ClassStale }

// DiscoveredWorktree is one linked worktree found beneath the sweep base.
type DiscoveredWorktree struct {
	Path       string // absolute worktree path
	Repo       string // owning repo (the <repo> segment of ~/worktrees/<repo>/<name>)
	Branch     string // checked-out branch ("" if detached)
	Locked     bool   // git worktree lock state
	LockReason string // lock reason, if locked
}

// WorktreeStatus is the fully-classified record for one worktree — the row
// the dry-run table and the JSON artifact are built from.
type WorktreeStatus struct {
	Path       string         `json:"path"`
	Repo       string         `json:"repo"`
	Branch     string         `json:"branch"`
	MainRepo   string         `json:"main_repo,omitempty"`
	LastCommit time.Time      `json:"last_commit,omitempty"`
	Subject    string         `json:"subject,omitempty"`
	Dirty      bool           `json:"dirty"`
	Pushed     bool           `json:"pushed"`
	PRState    string         `json:"pr_state,omitempty"`
	Class      Classification `json:"class"`
	Reason     string         `json:"reason"`
	Locked     bool           `json:"locked,omitempty"`
	LockReason string         `json:"lock_reason,omitempty"`
	// DupGroup is set when two or more worktrees in the same repo share an
	// identical HEAD commit subject (the parallel-agent fan-out
	// fingerprint). DupCount is that group's size. Report-only — dedup
	// never by itself authorizes a reap.
	DupGroup string `json:"dup_group,omitempty"`
	DupCount int    `json:"dup_count,omitempty"`
	// CommitsAboveMergeBase counts commits on branch above git merge-base
	// with the main base ref. Only populated for ClassOrphaned/no-pr.
	CommitsAboveMergeBase int `json:"commits_above_merge_base,omitempty"`
	// IsOrphanBranch is true when the branch has commits above the main
	// merge-base but no open or merged PR — abandoned in-flight work that
	// needs human attention.
	IsOrphanBranch bool `json:"is_orphan_branch,omitempty"`
	// ParkedRef names the ref that holds what the worktree had uncommitted,
	// ignored or detached. Empty when its branch already keeps everything. It is
	// set too when the folder could not be removed after the save.
	ParkedRef string `json:"parked_ref,omitempty"`
	// CannotPark says what in a merged or long-unused worktree cannot be saved,
	// which is why it was kept.
	CannotPark string `json:"cannot_park,omitempty"`
}

// SweepDeps abstracts every filesystem/git/gh interaction the sweep needs so
// the classification matrix can be unit-tested without a real repo. It
// mirrors cleanup.ReaperGitOps in spirit (allowlist, fail-safe), widened to
// the cross-repo, filesystem-discovered case the on-Stop reaper structurally
// cannot cover.
type SweepDeps interface {
	// Discover walks base (~/worktrees) and returns the linked,
	// git-registered worktrees beneath it (main checkouts excluded).
	Discover(base string) ([]DiscoveredWorktree, error)
	IsDirty(worktreePath string) (bool, error)
	LastCommit(worktreePath string) (when time.Time, subject string, err error)
	MainRepo(worktreePath string) (string, error)
	BaseRef(repoPath string) string
	IsAncestor(repoPath, branch, base string) (bool, error)
	// PRState returns "MERGED"/"OPEN"/"CLOSED" with known=false when it
	// cannot be positively established.
	PRState(repoPath, branch string) (state string, known bool)
	// HasCommitsBeyondPR reports whether branch holds commits its pull
	// request never contained; (true, err) when that cannot be established.
	HasCommitsBeyondPR(repoPath, branch string) (bool, error)
	HasUnpushedCommits(worktreePath, branch string) (bool, error)
	// LastActivity is when the worktree was last created, checked out or
	// committed in.
	LastActivity(worktreePath string) (time.Time, error)
	// UncommittedActivity is the newest modification time among the changed
	// and untracked files, or the zero time when there are none.
	UncommittedActivity(worktreePath string) (time.Time, error)
	// CheckParkable returns why ParkWorktree would refuse, without changing
	// anything.
	CheckParkable(worktreePath string) error
	// ParkWorktree saves the work that only this worktree holds and returns
	// the ref that keeps it, or "" when a branch already does.
	ParkWorktree(worktreePath, name string) (ref string, err error)
	// ProcessDirs lists the working directories of running processes.
	ProcessDirs() ([]string, error)
	// CommitsAboveMergeBase counts commits on branch above base
	// (git rev-list --count base..branch). Returns -1 on error — callers
	// treat a negative count as "has unmerged work" to stay fail-safe.
	CommitsAboveMergeBase(repoPath, branch, base string) (int, error)
	// AwaitingInput reports whether the session that ran in worktreePath
	// ended waiting on the user (detail is a short tag for the report).
	// Positive only — see wtpolicy.AwaitingInput for the fail-safe stance.
	AwaitingInput(worktreePath string) (awaiting bool, detail string)
	UnlockWorktree(repoPath, worktreePath string) error
	LockWorktree(repoPath, worktreePath, reason string) error
	RemoveWorktree(repoPath, worktreePath string, force bool) error
	DeleteBranch(repoPath, branch string, force bool) error
}

// Compile-time proof that SweepDeps is a superset of the safety surface
// shared with archive-ui, so the shared oracles cannot drift from it.
var _ wtpolicy.GitProbe = (SweepDeps)(nil)

// SweepOptions configures one sweep pass.
type SweepOptions struct {
	// WorktreesBase is the directory to scan (default ~/worktrees).
	WorktreesBase string
	// Execute removes ClassMerged worktrees. False (the zero value) is
	// dry-run: classify and report, mutate nothing.
	Execute bool
	// CheckPR enables the gh PR-state oracle (the squash-merge escape).
	// When false the sweep falls back to the strictly-local ancestor test,
	// so squash-merged husks are conservatively kept.
	CheckPR bool
	// ActiveSessions is the set of live session names AND/OR branches; a
	// worktree whose dir basename or branch is in this set is ACTIVE and
	// never touched. Supplied by the caller (the command layer queries
	// Dolt/tmux) so this package stays free of those deps.
	ActiveSessions map[string]bool
	// SelfPath, when set, is the worktree the sweep itself runs in — always
	// ACTIVE, never reaped (a fresh sweep worktree can look clean+merged).
	SelfPath string
	// ActiveSessionsKnown records whether ActiveSessions is the complete
	// live set or a guess left over from a failed lookup. An executing
	// sweep refuses to run when it is false: "fewer ACTIVE matches" is not
	// conservative for a command that deletes, it is the failure mode that
	// removed two live worktrees during the 2026-07-10 audit (ce-3knl.1).
	// Dry runs still classify, so an operator can see what the sweep would
	// have done before restoring the lookup.
	ActiveSessionsKnown bool
	// MinIdle keeps any worktree used more recently than this. The session
	// store cannot do that job alone: an app or CLI that agm did not start has
	// no record there, and its new worktree is clean and level with the base,
	// which reads as merged. Zero disables the check.
	MinIdle time.Duration
	// StaleAfter turns on ClassStale for worktrees unused for at least this
	// long. Zero leaves it off, and every unmerged worktree is kept forever.
	StaleAfter time.Duration
	// MaxDuration stops an executing sweep from starting on another worktree
	// after this long, so it reports what it did instead of being killed by its
	// caller. Zero means no limit.
	MaxDuration time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

func (o SweepOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// ErrProcessScanFailed is returned by Sweep when --execute is requested but the
// running processes cannot be listed.
var ErrProcessScanFailed = errors.New(
	"process scan failed: refusing to execute a sweep that cannot see which " +
		"worktrees are in use (re-run without --execute to classify only)")

// ErrActiveSessionsUnknown is returned by Sweep when --execute is requested
// without a trustworthy active-session set.
var ErrActiveSessionsUnknown = errors.New(
	"active-session discovery failed: refusing to execute a sweep that cannot " +
		"prove which worktrees are live (re-run without --execute to classify only)")

// SweepResult is the outcome of a pass.
type SweepResult struct {
	Worktrees []WorktreeStatus  `json:"worktrees"`
	Removed   []string          `json:"removed"`
	Failed    map[string]string `json:"failed,omitempty"`
}

// Counts tallies worktrees by class for the summary line.
func (r *SweepResult) Counts() map[Classification]int {
	m := map[Classification]int{}
	for _, w := range r.Worktrees {
		m[w.Class]++
	}
	return m
}

// nestedWorktreeMarker identifies a running session's sandbox sub-worktree
// (…/<name>/.worktrees/<uuid>); it belongs to a live parent and is ACTIVE.
const nestedWorktreeMarker = "/.worktrees/"

// Sweep discovers every worktree under opts.WorktreesBase, classifies each,
// and (only when opts.Execute) removes the ones that are provably MERGED and
// clean, deleting their now-orphaned local branch too. With opts.StaleAfter it
// also removes long-unused ones after saving their work; those keep their
// branch. It is best-effort and non-fatal: a failure on one worktree never aborts the others, and any
// worktree whose safety cannot be positively established is kept.
//
// Each worktree is removed as soon as it is classified, longest unused first.
// A sweep that is cut short therefore still frees space, and the next one has
// less to do.
func Sweep(opts SweepOptions, deps SweepDeps, logger *slog.Logger) (*SweepResult, error) {
	if logger == nil {
		logger = slog.Default()
	}
	// Fail closed before discovery: an executing sweep with an unknown live
	// set has no way to classify ACTIVE, so every live worktree would look
	// reapable.
	if opts.Execute && !opts.ActiveSessionsKnown {
		return nil, ErrActiveSessionsUnknown
	}
	res := &SweepResult{Failed: map[string]string{}}
	started := opts.now()

	discovered, err := deps.Discover(opts.WorktreesBase)
	if err != nil {
		return nil, err
	}
	use, err := gatherUse(deps, discovered)
	if err != nil {
		if opts.Execute {
			return nil, fmt.Errorf("%w: %w", ErrProcessScanFailed, err)
		}
		logger.Warn("sweep: cannot list running processes; classifying without them", "error", err)
	}

	selfPath := cleanPath(opts.SelfPath)
	for _, dw := range use.longestUnusedFirst(discovered) {
		if opts.Execute && opts.MaxDuration > 0 && opts.now().Sub(started) >= opts.MaxDuration {
			res.Worktrees = append(res.Worktrees, WorktreeStatus{
				Path: dw.Path, Repo: dw.Repo, Branch: dw.Branch,
				Locked: dw.Locked, LockReason: dw.LockReason,
				Class: ClassUnknown, Reason: "not-checked-time-limit",
			})
			continue
		}
		st := confirmReapable(opts, deps, staleOr(opts, deps, use, classify(opts, deps, dw, selfPath, use)))
		switch {
		case !st.Class.Reapable():
		case !opts.Execute:
			res.Removed = append(res.Removed, st.Path)
		default:
			if err := reap(&st, deps, logger); err != nil {
				res.Failed[st.Path] = err.Error()
				logger.Warn("sweep: remove failed; keeping", "path", st.Path, "error", err)
			} else {
				res.Removed = append(res.Removed, st.Path)
			}
		}
		res.Worktrees = append(res.Worktrees, st)
	}

	annotateDuplicates(res.Worktrees)
	sort.Strings(res.Removed)
	sort.Slice(res.Worktrees, func(i, j int) bool {
		if res.Worktrees[i].Repo != res.Worktrees[j].Repo {
			return res.Worktrees[i].Repo < res.Worktrees[j].Repo
		}
		return res.Worktrees[i].Path < res.Worktrees[j].Path
	})
	return res, nil
}

// reap removes one worktree that classify found reapable, then its branch. An
// error means the worktree is still there.
func reap(w *WorktreeStatus, deps SweepDeps, logger *slog.Logger) error {
	// Git removes ignored files without a word, so a merged worktree goes
	// through this too: its settings and notes are on no branch.
	ref, err := deps.ParkWorktree(w.Path, filepath.Base(w.Path))
	if err != nil {
		return fmt.Errorf("save its work first: %w", err)
	}
	w.ParkedRef = ref
	if w.Locked {
		if err := deps.UnlockWorktree(w.MainRepo, w.Path); err != nil {
			return withParkedRef(w, fmt.Errorf("unlock: %w", err))
		}
	}
	// Force is only for changes the sweep knew of and has just saved. In any
	// other worktree git's own refusal to drop changes stays in place. A lock
	// that is there now was taken after this sweep looked, so it is somebody's
	// and stays.
	if err := deps.RemoveWorktree(w.MainRepo, w.Path, w.Dirty); err != nil {
		return stillThere(w, deps, err)
	}
	if w.Class == ClassStale {
		logger.Info("sweep: removed after saving its work", "path", w.Path, "branch", w.Branch,
			"parked", w.ParkedRef, "via", w.Reason)
		return nil
	}
	// Worktree (the sprawl artifact) is gone. Delete the orphaned local
	// branch best-effort with -D: a squash-merged branch is one git
	// still considers unmerged, and a delete failure must not undo or
	// mask the (already safe) worktree removal.
	if err := deps.DeleteBranch(w.MainRepo, w.Branch, true); err != nil {
		logger.Warn("sweep: worktree removed but local branch delete failed (left dangling)",
			"path", w.Path, "branch", w.Branch, "error", err)
	}
	logger.Info("sweep: removed", "path", w.Path, "branch", w.Branch, "parked", w.ParkedRef, "via", w.Reason)
	return nil
}

// worktreeUse is the evidence that something still uses a worktree, gathered
// once per sweep and independent of any session store.
type worktreeUse struct {
	processDirs  []string
	lastActivity map[string]time.Time
	activityErr  map[string]error
	// holdsWorktree marks a worktree that has another one inside its folder.
	holdsWorktree map[string]bool
}

func gatherUse(deps SweepDeps, discovered []DiscoveredWorktree) (worktreeUse, error) {
	use := worktreeUse{
		lastActivity:  map[string]time.Time{},
		activityErr:   map[string]error{},
		holdsWorktree: map[string]bool{},
	}
	// Two worktrees can be registered through different symlinks.
	physical := make([]string, len(discovered))
	for i, dw := range discovered {
		physical[i] = canonicalPath(dw.Path)
	}
	for i, dw := range discovered {
		when, err := deps.LastActivity(dw.Path)
		if err != nil {
			use.activityErr[dw.Path] = err
		}
		use.lastActivity[dw.Path] = when
		for _, other := range physical {
			if other != physical[i] && underBase(other, physical[i]) {
				use.holdsWorktree[dw.Path] = true
			}
		}
	}
	dirs, err := deps.ProcessDirs()
	use.processDirs = dirs
	return use, err
}

func (u worktreeUse) longestUnusedFirst(discovered []DiscoveredWorktree) []DiscoveredWorktree {
	out := append([]DiscoveredWorktree(nil), discovered...)
	sort.SliceStable(out, func(i, j int) bool {
		return u.lastActivity[out[i].Path].Before(u.lastActivity[out[j].Path])
	})
	return out
}

// verdict returns a terminal class when the worktree is in use, or when that
// cannot be ruled out.
func (u worktreeUse) verdict(opts SweepOptions, path string) (Classification, string, bool) {
	// The system reports where a process physically is, while a worktree can be
	// registered through a symlink.
	physical := canonicalPath(path)
	for _, dir := range u.processDirs {
		if underBase(dir, path) || underBase(dir, physical) {
			return ClassActive, "process-running", true
		}
	}
	if u.holdsWorktree[path] {
		return ClassUnknown, "holds-another-worktree", true
	}
	if u.activityErr[path] != nil {
		return ClassUnknown, "activity-check-failed", true
	}
	if opts.MinIdle > 0 && opts.now().Sub(u.lastActivity[path]) < opts.MinIdle {
		return ClassActive, "recently-used", true
	}
	return "", "", false
}

// staleOr turns a worktree that would be kept for its unmerged work into
// ClassStale once nothing has touched it for opts.StaleAfter and that work can
// be saved.
//
// Without this such worktrees stay forever: a sweep that needs a merge as proof
// has nothing to say about a detached checkout, a folder with one stray file in
// it, or a branch nobody pushed, and those are what piles up.
func staleOr(opts SweepOptions, deps SweepDeps, use worktreeUse, st WorktreeStatus) WorktreeStatus {
	unfinished := st.Class == ClassDirty || st.Class == ClassOrphaned || st.Reason == detachedHead
	if opts.StaleAfter <= 0 || !unfinished || use.activityErr[st.Path] != nil {
		return st
	}
	last := use.lastActivity[st.Path]
	edited, err := deps.UncommittedActivity(st.Path)
	if err != nil {
		return st
	}
	if edited.After(last) {
		last = edited
	}
	if opts.now().Sub(last) < opts.StaleAfter {
		return st
	}
	// A detached worktree has not been through these checks yet.
	if awaiting, detail := deps.AwaitingInput(st.Path); awaiting {
		return setClass(st, ClassAwaitingInput, "awaiting-input:"+detail)
	}
	dirty, known := wtpolicy.Dirty(deps, st.Path)
	if !known {
		return setClass(st, ClassUnknown, "status-check-failed")
	}
	st.Dirty = dirty
	if st.MainRepo == "" {
		if st.MainRepo, err = deps.MainRepo(st.Path); err != nil {
			return setClass(st, ClassUnknown, "main-repo-unresolved")
		}
	}
	return setClass(st, ClassStale, st.Reason)
}

// stillThere puts back the lock of a worktree that git would not remove, and
// says where the copy of its work is. That copy stays: an earlier sweep may have
// made it.
func stillThere(w *WorktreeStatus, deps SweepDeps, err error) error {
	if w.Locked {
		if lockErr := deps.LockWorktree(w.MainRepo, w.Path, w.LockReason); lockErr != nil {
			err = fmt.Errorf("%w; its lock is gone: %w", err, lockErr)
		}
	}
	return withParkedRef(w, err)
}

func withParkedRef(w *WorktreeStatus, err error) error {
	if w.ParkedRef != "" {
		return fmt.Errorf("%w; its work is also saved as %s", err, w.ParkedRef)
	}
	return err
}

// confirmReapable looks at the files of a reapable worktree that git knows
// nothing about. It keeps one where such a file was edited recently, and one that
// holds something the sweep can neither save nor bring back, like an ignored .env
// file. It runs in a dry run too, so that the preview names what an execution
// would keep.
func confirmReapable(opts SweepOptions, deps SweepDeps, st WorktreeStatus) WorktreeStatus {
	if !st.Class.Reapable() {
		return st
	}
	if opts.MinIdle > 0 {
		edited, err := deps.UncommittedActivity(st.Path)
		if err != nil {
			return setClass(st, ClassUnknown, "activity-check-failed")
		}
		if !edited.IsZero() && opts.now().Sub(edited) < opts.MinIdle {
			return setClass(st, ClassActive, "recently-used")
		}
	}
	if err := deps.CheckParkable(st.Path); err != nil {
		st.CannotPark = err.Error()
		return setClass(st, ClassUnknown, "cannot-be-saved")
	}
	return st
}

func setClass(st WorktreeStatus, c Classification, reason string) WorktreeStatus {
	st.Class, st.Reason = c, reason
	return st
}

// isLockActive reports whether reason names an active session or a live process.
func isLockActive(activeSessions map[string]bool, reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" || reason == "added with --lock" {
		return false
	}
	if rest, ok := strings.CutPrefix(reason, "safe-pr-owned:"); ok {
		parts := strings.Split(rest, ":")
		if len(parts) > 0 {
			if pid, err := strconv.Atoi(parts[0]); err == nil && pid > 0 {
				return processExists(pid)
			}
		}
		return false
	}
	sessionID := reason
	if s, ok := strings.CutPrefix(reason, "session:"); ok {
		sessionID = s
	}
	if len(activeSessions) > 0 && activeSessions[sessionID] {
		return true
	}
	return false
}

// processExists reports whether a process with the given pid is alive.
func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// detachedHead is the reason given for a worktree that has no branch to reason
// about.
const detachedHead = "detached-head"

// ownershipClass returns a terminal class (and ok=true) when a worktree must
// not even be evaluated for merge because it is owned by something live or
// marked to be preserved. ok=false means "keep going".
func ownershipClass(opts SweepOptions, dw DiscoveredWorktree, selfPath string) (Classification, string, bool) {
	switch {
	case selfPath != "" && cleanPath(dw.Path) == selfPath:
		return ClassActive, "self-worktree", true
	case strings.Contains(dw.Path, nestedWorktreeMarker):
		return ClassActive, "nested-sandbox-worktree", true
	case opts.ActiveSessions[filepath.Base(dw.Path)]:
		return ClassActive, "live-session", true
	case dw.Branch != "" && opts.ActiveSessions[dw.Branch]:
		return ClassActive, "live-session", true
	case dw.Locked && isLockActive(opts.ActiveSessions, dw.LockReason):
		return ClassActive, "locked-active-session", true
	case dw.Locked && gitpkg.IsExplicitPreserve(dw.LockReason):
		return ClassUnknown, "locked-preserved:" + dw.LockReason, true
	}
	return "", "", false
}

// useOrOwnership returns a terminal class when the worktree belongs to something
// live, may be in use, or has no branch. The branch comes last: a detached
// worktree can go once it is stale, so its use has to be known first.
func useOrOwnership(opts SweepOptions, dw DiscoveredWorktree, selfPath string, use worktreeUse) (Classification, string, bool) {
	if c, reason, ok := ownershipClass(opts, dw, selfPath); ok {
		return c, reason, true
	}
	if c, reason, ok := use.verdict(opts, dw.Path); ok {
		return c, reason, true
	}
	if dw.Branch == "" {
		return ClassUnknown, detachedHead, true
	}
	return "", "", false
}

// huskReason names the husk sub-case for a clean, not-active, not-merged
// worktree. unpushed-commits (commits on no remote) is real, unrecoverable
// data-loss risk and outranks any PR state.
func huskReason(unpushed bool, prState string) string {
	switch {
	case unpushed:
		return "unpushed-commits"
	case prState == "OPEN":
		return "open-pr-unmerged"
	case prState == "CLOSED":
		return "pr-closed-unmerged"
	default:
		// No PR, or PR state could not be established: either way a
		// pushed-but-unmerged husk — kept, flagged for a human.
		return "no-pr"
	}
}

// classify decides one worktree's fate without mutating anything. Precedence
// is strictly fail-safe: every uncertain or unprovable state resolves to a
// kept class, and ClassMerged is reached ONLY through a positive
// ancestor-of-base or PR-MERGED proof on a clean tree.
func classify(opts SweepOptions, deps SweepDeps, dw DiscoveredWorktree, selfPath string, use worktreeUse) WorktreeStatus {
	st := WorktreeStatus{
		Path:       dw.Path,
		Repo:       dw.Repo,
		Branch:     dw.Branch,
		Locked:     dw.Locked,
		LockReason: dw.LockReason,
	}

	// Display-only; a failure here never changes the verdict.
	if when, subj, err := deps.LastCommit(dw.Path); err == nil {
		st.LastCommit, st.Subject = when, subj
	}

	if c, reason, ok := useOrOwnership(opts, dw, selfPath, use); ok {
		return setClass(st, c, reason)
	}

	// A session blocked on a pending question outranks every reap path:
	// its worktree must survive even when it otherwise looks merged and
	// clean, so the user can come back and answer. (Checked before the
	// merge/dirty oracles, exactly as the requirement specifies — see
	// wtpolicy.AwaitingInput for the heuristic and its fail-safe stance.)
	if awaiting, detail := deps.AwaitingInput(dw.Path); awaiting {
		return setClass(st, ClassAwaitingInput, "awaiting-input:"+detail)
	}

	// Dirty-check (shared with archive-ui via wtpolicy): unknown status is
	// treated as not-safe, distinctly labeled from a genuinely dirty tree.
	dirty, known := wtpolicy.Dirty(deps, dw.Path)
	if !known {
		return setClass(st, ClassUnknown, "status-check-failed")
	}
	st.Dirty = dirty
	if dirty {
		return setClass(st, ClassDirty, "uncommitted-changes")
	}

	mainRepo, err := deps.MainRepo(dw.Path)
	if err != nil {
		return setClass(st, ClassUnknown, "main-repo-unresolved")
	}
	st.MainRepo = mainRepo

	base := deps.BaseRef(mainRepo)
	if base == "" {
		return setClass(st, ClassUnknown, "base-ref-unresolved")
	}

	// Squash-safe merge oracle (shared with archive-ui via wtpolicy):
	// ancestor-of-base OR authoritative PR==MERGED, never ahead/behind.
	mv := wtpolicy.ProvablyMerged(deps, mainRepo, dw.Branch, base, opts.CheckPR)
	st.PRState = mv.PRState
	if failed := mv.FailedCheck(); failed != "" {
		return setClass(st, ClassUnknown, failed)
	}
	if mv.Merged {
		st.Pushed = true
		return setClass(st, ClassMerged, mv.Reason)
	}

	// Clean, not active, not provably merged ⇒ husk.
	unpushed, err := deps.HasUnpushedCommits(dw.Path, dw.Branch)
	if err != nil {
		return setClass(st, ClassUnknown, "push-check-failed")
	}
	st.Pushed = !unpushed
	result := setClass(st, ClassOrphaned, cmp.Or(mv.Reason, huskReason(unpushed, st.PRState)))

	// Enrich no-pr orphans: count commits above the merge-base to flag
	// branches with real in-flight work that was never opened as a PR.
	if result.Reason == "no-pr" {
		if count, countErr := deps.CommitsAboveMergeBase(mainRepo, dw.Branch, base); countErr == nil && count > 0 {
			result.CommitsAboveMergeBase = count
			result.IsOrphanBranch = true
		}
	}
	return result
}

// annotateDuplicates flags worktrees that share an identical HEAD commit
// subject within the same repo — the one-task-many-worktrees fan-out
// fingerprint from the retro. Report-only: it tags rows so a human (or a
// follow-up) can see the fan-out; it never changes a Class or authorizes a
// reap on its own.
func annotateDuplicates(wts []WorktreeStatus) {
	type key struct{ repo, subject string }
	groups := map[key][]int{}
	for i, w := range wts {
		if w.Subject == "" {
			continue
		}
		k := key{w.Repo, w.Subject}
		groups[k] = append(groups[k], i)
	}
	for k, idxs := range groups {
		if len(idxs) < 2 {
			continue
		}
		for _, i := range idxs {
			wts[i].DupGroup = k.subject
			wts[i].DupCount = len(idxs)
		}
	}
}

func cleanPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// canonicalPath resolves symlinks in path, and returns it cleaned when it cannot
// be resolved.
func canonicalPath(path string) string {
	path = cleanPath(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// underBase reports whether path is located at or beneath base.
func underBase(path, base string) bool {
	base = cleanPath(base)
	if base == "" {
		return true
	}
	rel, err := filepath.Rel(base, cleanPath(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// RealSweepDeps implements SweepDeps against the real filesystem + git CLI
// + gh. All git/gh logic delegates to the shared internal/git helpers so the
// sweep, the on-Stop reaper, and audit-resources cannot drift apart.
type RealSweepDeps struct {
	// pulls remembers each repository's pull requests for one sweep. The zero
	// value has none and asks gh per branch.
	pulls *pullRequestCache
}

// NewRealSweepDeps returns deps that look a repository's pull requests up once.
func NewRealSweepDeps() RealSweepDeps {
	return RealSweepDeps{pulls: &pullRequestCache{index: map[string]*gitpkg.PRIndex{}}}
}

type pullRequestCache struct{ index map[string]*gitpkg.PRIndex }

// pullRequest resolves branch through the repository's index, and asks gh about
// that one branch only when the index cannot answer.
func (d RealSweepDeps) pullRequest(repoPath, branch string) (gitpkg.PullRequestHead, bool) {
	if d.pulls == nil {
		return gitpkg.PullRequestForBranch(repoPath, branch)
	}
	idx, loaded := d.pulls.index[repoPath]
	if !loaded {
		var err error
		if idx, err = gitpkg.LoadPRIndex(repoPath); err != nil {
			slog.Warn("sweep: cannot list pull requests; asking per branch", "repo", repoPath, "error", err)
		}
		d.pulls.index[repoPath] = idx
	}
	if pr, ok := idx.Lookup(branch); ok {
		return pr, true
	}
	if idx != nil && idx.Complete {
		return gitpkg.PullRequestHead{}, false
	}
	return gitpkg.PullRequestForBranch(repoPath, branch)
}

// Discover walks base for ~/worktrees/<repo>/<name> dirs and resolves each
// repo's linked worktrees via git (main checkouts and anything not physically
// under base excluded). Worktree dirs that git no longer registers are
// skipped — those are `agm audit resources --fix` / prune territory, not the
// sweep's (it only acts on live registered worktrees).
func (RealSweepDeps) Discover(base string) ([]DiscoveredWorktree, error) {
	base = cleanPath(base)
	// git reports canonical (symlink-resolved) worktree paths, so the
	// underBase location allowlist only holds if base is resolved the same
	// way (~/worktrees, or macOS /var→/private/var, may be a symlink).
	if resolved, rerr := filepath.EvalSymlinks(base); rerr == nil {
		base = resolved
	}
	repoEntries, err := os.ReadDir(base)
	if err != nil {
		// Missing base ⇒ nothing to sweep, not an error.
		return nil, nil //nolint:nilerr // absence is the empty result, by design
	}

	var out []DiscoveredWorktree
	seen := map[string]bool{}
	for _, repoEnt := range repoEntries {
		if !repoEnt.IsDir() {
			continue
		}
		repoName := repoEnt.Name()
		repoDir := filepath.Join(base, repoName)

		// One ListWorktrees per repo dir is enough — it enumerates every
		// linked worktree of that repo. Probe via the first child that is
		// itself a git worktree.
		children, err := os.ReadDir(repoDir)
		if err != nil {
			continue
		}
		for _, ch := range children {
			if !ch.IsDir() {
				continue
			}
			probe := filepath.Join(repoDir, ch.Name())
			// Dot-prefixed children may be linked worktrees (which contain a
			// .git file) or standalone clones/husks (which contain a .git
			// directory or no git metadata). Only probe dot-prefixed children
			// if they are genuine linked worktrees.
			if strings.HasPrefix(ch.Name(), ".") {
				gitPath := filepath.Join(probe, ".git")
				fi, err := os.Stat(gitPath)
				if err != nil {
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					return nil, fmt.Errorf("stat %s: %w", gitPath, err)
				}
				if fi.IsDir() {
					continue
				}
			}
			resolvedProbe := probe
			if resolved, rerr := filepath.EvalSymlinks(probe); rerr == nil {
				resolvedProbe = resolved
			}
			if seen[resolvedProbe] {
				continue
			}
			wts, err := gitpkg.ListWorktrees(probe)
			if err != nil || wts == nil {
				continue
			}
			for _, wt := range wts {
				if wt.IsMain || seen[wt.Path] || !underBase(wt.Path, base) {
					continue
				}
				seen[wt.Path] = true
				out = append(out, DiscoveredWorktree{
					Path:       wt.Path,
					Repo:       repoName,
					Branch:     wt.Branch,
					Locked:     wt.Locked,
					LockReason: wt.LockReason,
				})
			}
		}
	}
	return out, nil
}

// IsDirty reports whether the worktree has uncommitted/untracked changes.
func (RealSweepDeps) IsDirty(worktreePath string) (bool, error) {
	return gitpkg.HasUncommittedChanges(worktreePath)
}

// LastCommit returns the worktree HEAD's committer date and subject.
func (RealSweepDeps) LastCommit(worktreePath string) (time.Time, string, error) {
	return gitpkg.LastCommitInfo(worktreePath)
}

// MainRepo returns the primary checkout the linked worktree belongs to.
func (RealSweepDeps) MainRepo(worktreePath string) (string, error) {
	return gitpkg.MainWorktreePath(worktreePath)
}

// BaseRef resolves the ref a branch's merged-ness is measured against.
func (RealSweepDeps) BaseRef(repoPath string) string {
	return gitpkg.ResolveBaseRef(repoPath)
}

// IsAncestor reports whether branch's tip is reachable from base.
func (RealSweepDeps) IsAncestor(repoPath, branch, base string) (bool, error) {
	return gitpkg.IsAncestor(repoPath, branch, base)
}

// PRState returns the gh PR state for branch (known=false ⇒ do not act).
func (d RealSweepDeps) PRState(repoPath, branch string) (string, bool) {
	pr, known := d.pullRequest(repoPath, branch)
	return pr.State, known
}

// HasCommitsBeyondPR reports whether branch has commits its PR never held.
func (d RealSweepDeps) HasCommitsBeyondPR(repoPath, branch string) (bool, error) {
	pr, known := d.pullRequest(repoPath, branch)
	if !known {
		return true, fmt.Errorf("no pull request known for branch %s", branch)
	}
	return gitpkg.HasCommitsBeyondPR(repoPath, branch, pr)
}

// LastActivity returns when the worktree was last created, checked out or
// committed in.
func (RealSweepDeps) LastActivity(worktreePath string) (time.Time, error) {
	return gitpkg.WorktreeActivity(worktreePath)
}

// UncommittedActivity returns when an uncommitted file last changed.
func (RealSweepDeps) UncommittedActivity(worktreePath string) (time.Time, error) {
	return gitpkg.UncommittedActivity(worktreePath)
}

// CheckParkable reports why a worktree's work could not be saved.
func (RealSweepDeps) CheckParkable(worktreePath string) error {
	return gitpkg.CheckParkable(worktreePath)
}

// ParkWorktree saves what only this worktree holds.
func (RealSweepDeps) ParkWorktree(worktreePath, name string) (string, error) {
	return gitpkg.ParkWorktree(worktreePath, name)
}

// ProcessDirs lists the working directories of running processes.
func (RealSweepDeps) ProcessDirs() ([]string, error) { return ProcessWorkingDirs() }

// HasUnpushedCommits reports whether branch has commits on no remote ref.
func (RealSweepDeps) HasUnpushedCommits(worktreePath, branch string) (bool, error) {
	return gitpkg.HasUnpushedCommits(worktreePath, branch)
}

// CommitsAboveMergeBase counts commits on branch above base via git rev-list.
func (RealSweepDeps) CommitsAboveMergeBase(repoPath, branch, base string) (int, error) {
	return gitpkg.CommitsAhead(repoPath, branch, base)
}

// AwaitingInput reports whether the worktree's Claude Code transcript ends
// with the assistant waiting on the user.
func (RealSweepDeps) AwaitingInput(worktreePath string) (bool, string) {
	return wtpolicy.AwaitingInput(worktreePath)
}

// LockWorktree locks a worktree via gitpkg.
func (RealSweepDeps) LockWorktree(repoPath, worktreePath, reason string) error {
	return gitpkg.LockWorktree(repoPath, worktreePath, reason)
}

// UnlockWorktree unlocks a locked worktree via gitpkg.
func (RealSweepDeps) UnlockWorktree(repoPath, worktreePath string) error {
	return gitpkg.UnlockWorktree(repoPath, worktreePath)
}

// RemoveWorktree removes the worktree (non-force lets git guard a dirty tree).
func (RealSweepDeps) RemoveWorktree(repoPath, worktreePath string, force bool) error {
	return gitpkg.RemoveWorktree(repoPath, worktreePath, force)
}

// DeleteBranch deletes the now-orphaned local branch of a reaped worktree.
func (RealSweepDeps) DeleteBranch(repoPath, branch string, force bool) error {
	return gitpkg.DeleteBranch(repoPath, branch, force)
}
