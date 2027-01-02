package mergeloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PRLister fetches open PRs for a repo, normalized for classification.
type PRLister interface {
	// ListOpen returns up to maxOpen+1 open PRs (so the caller can detect that
	// the open count exceeds a backpressure cap of maxOpen).
	ListOpen(ctx context.Context, repo string, maxOpen int) ([]PR, error)
}

// Rebaser brings a PR's branch up to date with its base (mechanical).
type Rebaser interface {
	Rebase(ctx context.Context, repo string, pr int) error
}

// Merger performs the gated, irreversible squash-merge. The real implementation
// delegates to the vetted safe-merge wrapper (ADR-029, AGENTS.md principle 9).
// A non-nil error that is "not ready yet" (soak/bot/threads) is reported via
// ErrNotReady so the loop treats it as wait-and-retry, not a hard failure.
type Merger interface {
	// It merges only pr.HeadSHA, the commit this pass classified and whose
	// reviews it checked: a push in between has passed none of that.
	Merge(ctx context.Context, repo string, pr PR) error
}

// AgentSpawner launches and tracks scoped agent sessions that edit code.
type AgentSpawner interface {
	// ActiveSession reports whether an agent is already driving this PR.
	ActiveSession(ctx context.Context, repo string, pr int) (bool, error)
	// Spawn launches an agent for the request and returns the session name.
	// It returns ErrSpawnUnavailable when the agent substrate cannot run
	// (e.g. missing auth) so the loop can defer rather than block.
	Spawn(ctx context.Context, req AgentRequest) (string, error)
}

// ThreadResolver resolves review threads on a PR. In unattended dark-factory
// mode, bot review threads (e.g. from gemini-code-assist) block the merge
// gate because the repo enforces required_conversation_resolution. This
// interface lets the mergeloop resolve them before attempting the merge.
type ThreadResolver interface {
	// ResolveBotThreads resolves unresolved review threads authored by known
	// bot accounts on the given PR, EXCEPT those carrying a blocking or
	// unrecognised severity marker. Human-authored threads are never touched.
	ResolveBotThreads(ctx context.Context, repo string, pr int) (ThreadResolution, error)

	// BlockingFindings re-reads the PR's review threads and returns every bot
	// finding that must stop a merge. It is the independent half of the
	// ce-lr7j fix: it runs at merge time, queries GitHub afresh, and does not
	// trust whatever ResolveBotThreads decided earlier in the same tick. A
	// severity classifier that mis-reads a future badge format therefore still
	// cannot land a blocking finding, because the merge is refused here.
	BlockingFindings(ctx context.Context, repo string, pr int) ([]BlockingFinding, error)
}

// ThreadResolution reports what one ResolveBotThreads pass did.
type ThreadResolution struct {
	// Resolved counts threads auto-resolved because every comment was an
	// allowlisted bot AND carried a recognised advisory severity marker.
	Resolved int
	// Withheld counts bot threads deliberately left unresolved because at
	// least one comment was blocking-severity or carried no marker this code
	// recognises. Withholding is the safe outcome: the thread stays open and
	// GitHub's required_review_thread_resolution keeps blocking the merge.
	Withheld int
}

// BlockingFinding is one review thread that must prevent a merge.
type BlockingFinding struct {
	ThreadID string
	Author   string
	Severity ThreadSeverity
	Excerpt  string
}

// AgentKind distinguishes the two code-editing tasks the loop delegates.
type AgentKind string

const (
	// AgentFixCI — diagnose and fix a failing required check, then push.
	AgentFixCI AgentKind = "fix-ci"
	// AgentResolveConflict — resolve merge conflicts against the base, push.
	AgentResolveConflict AgentKind = "resolve-conflict"
)

// AgentRequest is a scoped, self-contained instruction for a spawned agent.
type AgentRequest struct {
	Repo        string
	PRNumber    int
	Branch      string
	Kind        AgentKind
	SessionName string // e.g. "mergeloop/pr-432"
	FailureSig  string // short signature of the failure being fixed
	Prompt      string // full DoD-bearing prompt
}

// ErrNotReady signals a merge could not proceed for a soft, transient reason
// (soak window, bot review, unresolved threads). The loop retries next tick.
var ErrNotReady = fmt.Errorf("merge not ready yet")

// ErrMergeNotStarted marks a merge error that is known to have happened before
// the provider was asked to merge, such as a requested branch update. It keeps
// its normal handling; it only lets another PR merge in the same tick.
var ErrMergeNotStarted = fmt.Errorf("merge not started")

// ErrSpawnUnavailable signals the agent substrate is unavailable (e.g. auth).
var ErrSpawnUnavailable = fmt.Errorf("agent spawn unavailable")

// AuditEvent is one JSONL line in the merge-loop audit log.
type AuditEvent struct {
	Timestamp string `json:"timestamp"`
	Repo      string `json:"repo"`
	PR        int    `json:"pr,omitempty"`
	State     State  `json:"state,omitempty"`
	Action    string `json:"action"`
	Detail    string `json:"detail,omitempty"`
}

// Deps bundles the injected collaborators. Clock and Audit default to sane
// implementations when nil; Metrics and ThreadResolver are nil-safe.
type Deps struct {
	Lister  PRLister
	Rebaser Rebaser
	Merger  Merger
	Spawner AgentSpawner
	Threads ThreadResolver // nil = no thread resolution before merge
	Reviews ReviewGate     // nil = the merge does not wait for reviews
	Clock   func() time.Time
	Audit   func(AuditEvent)
	Metrics *Metrics
}

// DefaultRebaseCooldown is the default minimum delay between two rebases of the
// same PR. Required checks can take longer.
const DefaultRebaseCooldown = 30 * time.Minute

// DefaultRebaseFailureBackoff is the default wait before retrying a rebase
// that failed. It doubles per consecutive failure, capped at
// maxRebaseFailureBackoffFactor times this value.
const DefaultRebaseFailureBackoff = 5 * time.Minute

const maxRebaseFailureBackoffFactor = 8

// DefaultMaxMergesPerTick keeps each merge observable on main before the next
// one lands. Under strict up-to-date checks the other PRs go behind anyway.
const DefaultMaxMergesPerTick = 1

// Driver drives one repo's open PRs toward MERGED.
type Driver struct {
	Repo           string
	Policy         Policy
	Tracker        *Tracker
	Deps           Deps
	Cap            int           // backpressure: skip the tick above this many open PRs
	StallThreshold time.Duration // a PR actionable with no action for longer is "stalled"

	// RebaseCooldown is the minimum time between two rebases of the same PR.
	//
	// Under a strict required-status-checks policy every PR must be up to date
	// with its base to merge, so a busy main leaves most PRs BEHIND. Advancing a
	// branch pushes a new head, which invalidates the whole check matrix and
	// restarts a full CI run. When the loop re-rebases a PR sooner than CI takes
	// to finish, the PR is reset before it can ever present a green, up-to-date
	// check set, and it can never merge no matter how many ticks run.
	//
	// Zero disables the timer. The update limit also observes required CI.
	RebaseCooldown time.Duration

	// RebaseFailureBackoff is the wait before retrying a rebase that failed.
	// A failed rebase started no CI run, so it must not trigger the CI-sized
	// RebaseCooldown; it gets its own short, doubling, capped backoff so a
	// deterministic failure cannot be retried every tick. Zero disables it.
	RebaseFailureBackoff time.Duration

	// MaxUpdatesInFlight caps how many behind PRs are brought up to date at a
	// time. A pending run can hold its slot beyond the cooldown (MLP-27).
	// Zero disables the cap and the hold after a merge in the same pass.
	MaxUpdatesInFlight int

	// CIPendingThreshold bounds how long a PR may wait in CI_PENDING before a
	// human is told. Pending is deliberately not a stall (the loop has nothing
	// to do), but a required check that never starts, or never finishes, keeps
	// a PR pending forever with nothing escalated. Zero disables the bound.
	CIPendingThreshold time.Duration

	// DryRun means classify and report, writing nothing durable. The refusal
	// paths still audit and still count, because observing what WOULD happen is
	// the entire point, but they must not persist an escalation or emit the
	// escalation metric: a dry run against the live repository on 2026-09-13
	// wrote seven escalations an operator never asked for, and the next real
	// tick would have inherited them.
	DryRun bool

	// Pause is the operator kill switch, consulted before every tick and again
	// right before each merge. When it is engaged, or cannot be read, the tick
	// performs no further action. Nil never pauses.
	Pause PauseSource

	// MaxMergesPerTick caps how many merges the loop may start per tick. Zero
	// means no cap.
	MaxMergesPerTick int
}

// TickResult summarizes one pass.
type TickResult struct {
	OpenPRs int
	Merged  int
	// MergeAttempts counts merges handed to the merger this pass, confirmed
	// or not. The per-tick cap counts these, because a merge whose
	// confirmation timed out may still have been accepted by GitHub.
	MergeAttempts int
	Rebased       int
	AgentsSpawn   int
	Escalated     int
	Stalled       int
	Skipped       int
	Actions       map[State]int
	// Paused is set when a kill switch stopped the tick: before any action, or
	// partway, right before a merge. The counts above are what was done first.
	Paused      bool
	PauseReason string

	// updatesInFlight counts the update slots taken so far this pass.
	updatesInFlight int
}

func (d *Driver) now() time.Time {
	if d.Deps.Clock != nil {
		return d.Deps.Clock()
	}
	return time.Now()
}

func (d *Driver) audit(ev AuditEvent) {
	ev.Timestamp = d.now().UTC().Format(time.RFC3339)
	ev.Repo = d.Repo
	if d.Deps.Audit != nil {
		d.Deps.Audit(ev)
		return
	}
	appendAudit(ev)
}

// Tick performs one idempotent pass over all open PRs. It never returns an
// error for an individual PR's failure — those are audited and the loop
// continues. Caller cancellation stops the pass and returns the context
// error after saving completed actions. Listing failures also end the pass.
func (d *Driver) Tick(ctx context.Context) (TickResult, error) {
	ctx, endSpan := d.Deps.Metrics.StartTickSpan(ctx, d.Repo)
	defer endSpan()

	// A dry run persists nothing AND carries nothing forward. Withholding the
	// save keeps it off disk, but `run --dry-run` reuses this tracker on its
	// next tick: a simulated rebase would start a cooldown for a rebase that
	// never happened, a simulated merge would Forget the record, and a
	// simulated spawn would spend attempt budget. Every dry-run tick must
	// report against the real state, so the in-memory tracker is restored on
	// every return path.
	if d.DryRun {
		snap := d.Tracker.snapshot()
		defer d.Tracker.restore(snap)
	}

	res := TickResult{Actions: map[State]int{}}
	if d.stopIfPaused(ctx, AuditEvent{}, &res) {
		return res, nil
	}
	maxOpen := d.Cap
	if maxOpen <= 0 {
		maxOpen = DefaultCap
	}
	prs, err := d.Deps.Lister.ListOpen(ctx, d.Repo, maxOpen)
	if err != nil {
		return res, fmt.Errorf("listing open PRs: %w", err)
	}
	res.OpenPRs = len(prs)

	if len(prs) > maxOpen {
		d.audit(AuditEvent{Action: "backpressure",
			Detail: fmt.Sprintf("%d open PRs exceed cap %d", len(prs), maxOpen)})
		return res, nil
	}

	now := d.now()
	d.planUpdates(prs, now, &res)
	for _, pr := range d.orderForUpdates(prs) {
		if ctx.Err() != nil {
			break // Persist completed updates before returning the cancellation.
		}
		st := d.drivePR(ctx, pr, &res)
		res.Actions[st]++
		if res.Paused {
			break // Leave the rest alone, but still save what this pass did.
		}
	}

	d.metrics().recordTick(ctx, res)
	// A dry run persists NOTHING. The tick mutates its in-memory tracker
	// exactly as a real one would, because that is how it computes what it
	// WOULD do, but none of it reaches disk.
	//
	// This is the structural form of two review findings. Guarding
	// recordEscalation left NoteActionable writing; guarding that left the
	// merge path writing, and a dry run against the live repository still
	// DELETED a tracker record, because the dry-run merger reports success and
	// doMerge then calls RecordAction, recordMerge and Forget. Enumerating
	// call sites kept missing one; withholding the save cannot.
	if d.DryRun {
		return res, ctx.Err()
	}
	if err := d.Tracker.Save(); err != nil {
		d.audit(AuditEvent{Action: "state_save_error", Detail: err.Error()})
	}
	return res, ctx.Err()
}

// drivePR classifies one PR and performs at most one action. It returns the
// classified state.
func (d *Driver) drivePR(ctx context.Context, pr PR, res *TickResult) State {
	now := d.now()
	rec := d.Tracker.Get(pr.Number, now)

	// An inventory error is not "no agent": it is carried to the spawn path,
	// which defers instead of risking a duplicate worker. Rebase and merge do
	// not depend on it and proceed as before.
	agentActive := false
	var inventoryErr error
	if d.Deps.Spawner != nil {
		active, err := d.Deps.Spawner.ActiveSession(ctx, d.Repo, pr.Number)
		if err != nil {
			inventoryErr = err
		} else {
			agentActive = active
		}
	}

	// Reset the agent-attempt budget when the failure signature has changed
	// since we last spawned, or clear the failure episode when CI has passed.
	// Projection errors do not establish a current failure signature. Preserve
	// the existing attempt budget through provider outages and ordinary pending
	// reruns; reset it when CI passes or when an actual failing check set proves
	// that a different failure is now actionable.
	if pr.CheckProjectionError == "" {
		if pr.requiredVerdict() == CheckPass {
			d.Tracker.ResetAttemptsIfPassing(pr.Number)
		} else if pr.requiredVerdict() == CheckFail {
			d.Tracker.ResetAttemptsIfSigChanged(pr.Number, failureSignature(pr))
		}
	}

	cls := d.Policy.Classify(pr, rec.AgentAttempts, agentActive)
	// Freeing capacity for another PR must not restart this run.
	if d.MaxUpdatesInFlight > 0 && (rec.UpdateState == waiting || rec.UpdateState == released) &&
		(cls.State == StateBehind || cls.State == StateGreen) {
		cls = Classification{StateCIPending, "waiting for checks on the updated head"}
	}

	// Start (or stop) the stall clock BEFORE evaluating it, so a PR that has
	// only just become actionable is measured from now rather than from
	// whenever it was first seen as a draft.
	//
	// Not in a dry run: Tick persists the tracker, so an observational pass
	// would start a real stall timer on an actionable PR, or erase an existing
	// one on a draft and delay a later escalation. A dry run must not move the
	// clock it is only reporting on.
	d.Tracker.NoteActionable(pr.Number, actionableState(cls.State), now)
	pendingSince := d.notePending(pr.Number, cls.State, now)

	// Stall detection is EVALUATED here, against the record as it stands before
	// this tick acts, but it is not reported until after the action. A PR that
	// had been deferred past the threshold, on the very tick safe-merge finally
	// became ready, was escalated to a human and then merged seconds later:
	// the tick reported merged=1 and escalated=1 together, and someone was
	// paged about work that had just landed. Inactivity that resolves itself is
	// not a stall worth escalating.
	stalled := d.isStalled(cls.State, rec, now)
	stallDetail := ""
	if stalled {
		stallDetail = fmt.Sprintf("no action since %s", stallSince(rec).Format(time.RFC3339))
	}
	// Progress is any forward motion this tick, not a merge alone. Gating on
	// res.Merged alone meant a behind PR that this very tick rebased, or one
	// whose repair agent this tick spawned, was still escalated as stalled.
	progressBefore := res.Merged + res.Rebased + res.AgentsSpawn
	// An action that escalated has already recorded WHY, with the thread ID
	// and excerpt or the provider error. Emitting a stall on top of it double
	// counts the escalation and overwrites that specific reason with a
	// generic one, which is strictly less actionable for whoever is paged.
	escalatedBefore := res.Escalated

	state, refusalActive := d.act(ctx, pr, cls, now, res, inventoryErr)
	if ctx.Err() != nil {
		return state
	}
	d.checkPendingAge(ctx, pr, cls, pendingSince, now, res)

	progressed := res.Merged+res.Rebased+res.AgentsSpawn != progressBefore
	if progressed {
		// The PR is moving again, so a stall escalated on an earlier tick no
		// longer holds. Leaving it in place kept a human escalation on the
		// record through the agent-in-flight and CI-pending ticks that follow.
		// Only the stall is cleared; another source's escalation is its own.
		d.Tracker.ClearEscalation(pr.Number, "stalled")
	}

	// refusalActive: a gate refusal that is still in force this tick, even one
	// deduplicated against an earlier tick and therefore not counted in
	// res.Escalated, has already recorded the specific reason. Reporting a
	// stall over it overwrote that reason, and the next tick re-recorded the
	// refusal, so the two alternated on every tick indefinitely.
	if stalled && !progressed && !refusalActive && res.Escalated == escalatedBefore {
		res.Stalled++
		d.metrics().recordStall(ctx, pr.Number, cls.State)
		d.audit(AuditEvent{PR: pr.Number, State: cls.State, Action: "stall_detected", Detail: stallDetail})
		// A stall must leave a DURABLE record, not only an audit line and a
		// counter. Letting the stall clock run is what makes a permanently
		// deferred PR detectable; persisting the escalation is what makes it
		// actionable by a human.
		// Same dedup as the gate-refusal path: an unchanged stall is not a
		// fresh escalation, and re-recording it would advance EscalatedAt and
		// emit another human_escalation every interval.
		reason := fmt.Sprintf("stalled in %s: %s", cls.State, stallDetail)
		if d.Tracker.Get(pr.Number, now).EscalationReason != reason {
			d.recordEscalation(ctx, pr.Number, reason, "stalled", now)
			res.Escalated++
		}
	}
	return state
}

// act performs the one action this PR's classified state calls for. The bool
// reports that the merge gate refused this tick, whether or not that refusal
// was a fresh escalation or a duplicate of one already on record.
//
// inventoryErr is a failure to read the agent-session inventory this tick; a
// spawn is deferred while it is set.
func (d *Driver) act(ctx context.Context, pr PR, cls Classification, now time.Time, res *TickResult, inventoryErr error) (State, bool) {
	switch cls.State {
	case StateDraft, StateAgentInFlight, StateCIPending:
		res.Skipped++
		return cls.State, false

	case StateBlockedPolicy:
		res.Escalated++
		d.escalate(ctx, pr, cls, now)
		return cls.State, false

	case StateAbandoned:
		res.Escalated++
		d.escalate(ctx, pr, cls, now)
		return cls.State, false

	case StateBehind:
		return cls.State, d.doRebase(ctx, pr, now, res)

	case StateConflicted:
		d.doSpawn(ctx, pr, AgentResolveConflict, "conflict", now, res, inventoryErr)
		return cls.State, false

	case StateCIFailing:
		d.doSpawn(ctx, pr, AgentFixCI, failureSignature(pr), now, res, inventoryErr)
		return cls.State, false

	case StateGreen:
		// A capped PR is held, not escalated: a later tick merges it.
		// Reporting the hold as an active refusal keeps the stall detector
		// from paging anyone about a deliberate wait.
		if d.MaxMergesPerTick > 0 && res.MergeAttempts >= d.MaxMergesPerTick {
			res.Skipped++
			d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merge_cap_held",
				Detail: fmt.Sprintf("per-tick merge cap %d reached", d.MaxMergesPerTick)})
			return cls.State, true
		}
		if d.reviewsHeld(ctx, pr) || ctx.Err() != nil {
			res.Skipped++
			return cls.State, false
		}
		d.resolveBotThreads(ctx, pr)
		return cls.State, d.doMerge(ctx, pr, now, res)
	}
	return cls.State, false
}

// metrics returns the telemetry sink, or nil in a dry run. Metrics is nil-safe
// on every method, so this one accessor makes an observational pass emit
// nothing rather than requiring each call site to remember.
func (d *Driver) metrics() *Metrics {
	if d.DryRun {
		return nil
	}
	return d.Deps.Metrics
}

// stallSince is the instant the stall clock for this PR runs from: the last
// action if the loop has ever acted, and otherwise when the PR last became
// ACTIONABLE.
//
// A fallback matters because "never acted on" is the WORST case, not an exempt
// one. Treating a zero LastActionAt as not-stalled let an actionable PR the
// loop never touched escape detection entirely, including a green PR whose
// merge safe-merge defers on every tick, which by design records no action.
//
// The fallback is the actionable anchor and NOT FirstSeenAt, because time the
// loop was not allowed to act must not be counted against it. A PR that sat as
// a draft, or behind slow CI, for longer than the threshold would otherwise
// report as stalled the instant it turned green. A zero return means there is
// no honest clock to read.
func stallSince(rec *PRRecord) time.Time {
	// The LATER of the two anchors wins, and that ordering is the whole point.
	//
	// Preferring LastActionAt outright meant a PR the loop HAD acted on, which
	// then sat as a draft or behind slow CI past the threshold, was reported
	// and durably escalated as stalled the instant it became actionable again,
	// even though the fresh actionable clock had only just started. Clearing
	// ActionableSinceAt on the non-actionable transition did not help, because
	// the stale action anchor still outranked it.
	//
	// Taking the maximum is safe: ActionableSinceAt only advances when the PR
	// ENTERS an actionable state, and LastActionAt only advances while it is
	// already actionable, so neither can mask real inactivity.
	if rec.LastActionAt.After(rec.ActionableSinceAt) {
		return rec.LastActionAt
	}
	return rec.ActionableSinceAt
}

// actionableState reports whether the loop can currently do something about a
// PR in this state. It is the same set isStalled measures.
func actionableState(st State) bool {
	switch st {
	case StateBehind, StateConflicted, StateCIFailing, StateGreen:
		return true
	case StateDraft, StateAbandoned, StateBlockedPolicy, StateAgentInFlight, StateCIPending:
		return false
	}
	return false
}

func (d *Driver) isStalled(st State, rec *PRRecord, now time.Time) bool {
	since := stallSince(rec)
	if d.StallThreshold <= 0 || since.IsZero() {
		return false
	}
	if !actionableState(st) {
		return false
	}
	return now.Sub(since) > d.StallThreshold
}

// rebaseCoolingDown reports whether this PR was rebased recently enough that
// the CI run that rebase started has probably not finished yet. Rebasing again
// now would discard that in-flight run and start the wait over.
func (d *Driver) rebaseCoolingDown(rec *PRRecord, now time.Time) bool {
	if d.RebaseCooldown <= 0 || rec == nil {
		return false
	}
	if rec.LastRebaseAt.IsZero() {
		return false
	}
	return now.Sub(rec.LastRebaseAt) < d.RebaseCooldown
}

// rebaseFailureWait is the backoff owed after rec's consecutive rebase
// failures: RebaseFailureBackoff doubled per further failure, capped.
func (d *Driver) rebaseFailureWait(rec *PRRecord) time.Duration {
	if d.RebaseFailureBackoff <= 0 || rec == nil || rec.RebaseFailures <= 0 {
		return 0
	}
	wait := d.RebaseFailureBackoff
	limit := d.RebaseFailureBackoff * maxRebaseFailureBackoffFactor
	for i := 1; i < rec.RebaseFailures && wait < limit; i++ {
		wait *= 2
	}
	return min(wait, limit)
}

// doRebase brings a behind PR up to date. It returns true when the PR waits for
// an update slot, a deliberate hold the stall detector must not report.
func (d *Driver) doRebase(ctx context.Context, pr PR, now time.Time, res *TickResult) bool {
	if d.Deps.Rebaser == nil {
		return false
	}
	rec := d.Tracker.Get(pr.Number, now)
	if d.rebaseCoolingDown(rec, now) {
		res.Skipped++
		d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "rebase_cooldown",
			Detail: fmt.Sprintf("rebased less than %s ago; letting CI settle", d.RebaseCooldown)})
		return false
	}
	if wait := d.rebaseFailureWait(rec); wait > 0 && now.Sub(rec.LastRebaseFailAt) < wait {
		res.Skipped++
		d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "rebase_backoff",
			Detail: fmt.Sprintf("%d consecutive rebase failure(s); retrying %s after the last", rec.RebaseFailures, wait)})
		return false
	}
	if held, why := d.updateSlotHeld(res); held {
		res.Skipped++
		d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "update_slot_held", Detail: why})
		return true
	}
	err := d.update(ctx, pr)
	if err != nil {
		if ctx.Err() != nil {
			d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "rebase_interrupted", Detail: ctx.Err().Error()})
			return false
		}
		// A failed rebase is not progress: it starts no CI run, so it neither
		// starts the CI cooldown nor resets the stall clock.
		d.Tracker.RecordRebaseFailure(pr.Number, now)
		d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "rebase_error", Detail: err.Error()})
		return false
	}
	d.Tracker.RecordAction(pr.Number, StateBehind, d.now())
	res.Rebased++
	res.updatesInFlight++
	d.audit(AuditEvent{PR: pr.Number, State: StateBehind, Action: "rebased"})
	return false
}

func (d *Driver) resolveBotThreads(ctx context.Context, pr PR) {
	if d.Deps.Threads == nil {
		return
	}
	out, err := d.Deps.Threads.ResolveBotThreads(ctx, d.Repo, pr.Number)
	if err != nil {
		// The resolver returns a populated ThreadResolution alongside the
		// error, so withheld evidence exists even on this path. Dropping it
		// here would delete the only record that a blocking finding was seen
		// and left alone, which is exactly the silence ce-lr7j exists to end.
		if out.Withheld > 0 {
			d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "bot_threads_withheld",
				Detail: fmt.Sprintf("left %d bot review thread(s) unresolved: blocking or unrecognised severity", out.Withheld)})
		}
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "thread_resolve_error", Detail: err.Error()})
		return
	}
	if out.Resolved > 0 {
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "bot_threads_resolved",
			Detail: fmt.Sprintf("resolved %d advisory bot review thread(s)", out.Resolved)})
	}
	// ce-lr7j DoD item 6: withholding must be observable. Silence here is what
	// let 30 P1 findings pass unnoticed.
	if out.Withheld > 0 {
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "bot_threads_withheld",
			Detail: fmt.Sprintf("left %d bot review thread(s) unresolved: blocking or unrecognised severity", out.Withheld)})
	}
}

// blockingFindingsGate is the independent at-merge-time review-thread check. It
// returns true when the merge may proceed.
//
// Fail closed in both directions: findings present means no merge, and a gate
// that cannot be evaluated also means no merge. An unreachable gate must never
// be read as "no findings" — that is the fail-open shape this whole bead exists
// to remove.
// gateRefusal explains why blockingFindingsGate refused, so the escalation
// state and telemetry can tell review feedback apart from a provider outage.
// Pointing an operator at "unaddressed bot findings" during a GraphQL failure
// sends them looking for threads that do not exist.
type gateRefusal struct {
	reason string // durable escalation reason
	kind   string // metric/telemetry discriminator
}

func (d *Driver) blockingFindingsGate(ctx context.Context, pr PR) (bool, gateRefusal) {
	if d.Deps.Threads == nil {
		// No resolver wired means nothing auto-resolved anything, so GitHub's
		// own required_review_thread_resolution is still the live gate.
		return true, gateRefusal{}
	}
	findings, err := d.Deps.Threads.BlockingFindings(ctx, d.Repo, pr.Number)
	if err != nil {
		detail := "refusing merge: cannot evaluate review-thread gate: " + err.Error()
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "thread_gate_error",
			Detail: detail})
		return false, gateRefusal{reason: detail, kind: "thread_gate_error"}
	}
	if len(findings) > 0 {
		detail := describeFindings(findings)
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merge_blocked_findings",
			Detail: detail})
		return false, gateRefusal{reason: detail, kind: "merge_blocked_findings"}
	}
	return true, gateRefusal{}
}

// describeFindings renders findings for the audit trail, most severe first.
func describeFindings(findings []BlockingFinding) string {
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		parts = append(parts, fmt.Sprintf("%s/%s [%s]: %s", f.Author, f.Severity, f.ThreadID, f.Excerpt))
	}
	return fmt.Sprintf("%d unaddressed bot finding(s) block this merge: %s",
		len(findings), strings.Join(parts, "; "))
}

// doMerge runs the independent gate and, if it passes and the kill switch is
// still off, the merge. It returns true when either held the merge, so the
// caller knows a refusal is in force.
func (d *Driver) doMerge(ctx context.Context, pr PR, now time.Time, res *TickResult) bool {
	if d.Deps.Merger == nil {
		return false
	}
	// Independent of whatever resolveBotThreads decided a moment ago.
	ok, refusal := d.blockingFindingsGate(ctx, pr)
	if ok {
		// The refusal is gone. Clear the durable record so a finding that
		// returns later with an identical reason escalates again instead of
		// being suppressed as a duplicate of the one that was resolved.
		d.Tracker.ClearEscalation(pr.Number, "merge_blocked_findings", "thread_gate_error")
	}
	if !ok {
		// Deliberately NOT RecordAction. Recording an action here refreshes
		// LastActionAt on every tick, which permanently suppresses the stall
		// detector: the PR would sit green-but-unmergeable forever and the
		// only trace would be a repeated audit line nobody reads. A blocked
		// finding is a durable escalation, so it is recorded as one and the
		// stall clock keeps running.
		// Record only when the refusal is NEW or materially changed. The same
		// finding is re-read every tick, and re-recording it overwrote
		// EscalatedAt and emitted another human_escalation each interval, so a
		// finding stuck for hours looked freshly escalated every time and lost
		// the original timestamp that said how long it had been stuck.
		if d.Tracker.Get(pr.Number, now).EscalationReason != refusal.reason {
			d.recordEscalation(ctx, pr.Number, refusal.reason, refusal.kind, now)
			res.Escalated++
		}
		return true
	}
	// The pass can be minutes old by now, and a merge is the one action here
	// that nobody can take back, so an operator who has engaged the switch
	// since the pass began must still win.
	if d.stopIfPaused(ctx, AuditEvent{PR: pr.Number, State: StateGreen}, res) {
		res.Skipped++
		return true
	}
	res.MergeAttempts++
	err := d.Deps.Merger.Merge(ctx, d.Repo, pr)
	if err != nil {
		// "Not ready" (soak/bot/threads) is a wait, not a failure.
		if isNotReady(err) {
			// safe-merge refused before asking GitHub to merge, so nothing
			// was started and another PR may merge in this tick. Any other
			// error may follow an accepted merge, so it uses up the tick.
			res.MergeAttempts--
			// Deliberately NOT RecordAction. A deferral is the ABSENCE of
			// progress: safe-merge's own gates still hold the merge, and the
			// loop changed nothing. Recording it as an action refreshed
			// LastActionAt on every tick and so permanently suppressed the
			// stall detector.
			//
			// The live shape (ce-lr7j review): a bot leaves an unresolved
			// thread whose badge this parser does not recognise. The resolver
			// withholds it, blockingFindingsGate lets it through because
			// GitHub's required_review_thread_resolution is still the live
			// gate while the thread is unresolved, and safe-merge then refuses
			// forever. Without this the PR sits green-but-unmergeable with no
			// escalation and no telemetry — the exact silence this bead ends.
			d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merge_deferred", Detail: err.Error()})
			return false
		}
		if errors.Is(err, ErrMergeNotStarted) {
			res.MergeAttempts--
		}
		d.Tracker.RecordAction(pr.Number, StateGreen, now)
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merge_error", Detail: err.Error()})
		return false
	}
	d.Tracker.RecordAction(pr.Number, StateGreen, now)
	res.Merged++
	d.metrics().recordMerge(ctx, pr.Number, now.Sub(d.Tracker.Get(pr.Number, now).FirstSeenAt))
	d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merged"})
	d.Tracker.Forget(pr.Number)
	return false
}

func (d *Driver) doSpawn(ctx context.Context, pr PR, kind AgentKind, failSig string, now time.Time, res *TickResult, inventoryErr error) {
	if d.Deps.Spawner == nil {
		return
	}
	if inventoryErr != nil {
		// Unknown inventory: an agent may already be driving this PR.
		d.deferSpawn(ctx, pr, fmt.Errorf("agent session inventory unavailable: %w", inventoryErr), now, res)
		return
	}
	req := AgentRequest{
		Repo:        d.Repo,
		PRNumber:    pr.Number,
		Branch:      pr.HeadRefName,
		Kind:        kind,
		SessionName: SessionName(pr.Number),
		FailureSig:  failSig,
		Prompt:      BuildPrompt(d.Repo, pr, kind),
	}
	session, err := d.Deps.Spawner.Spawn(ctx, req)
	if err != nil {
		if isSpawnUnavailable(err) {
			d.deferSpawn(ctx, pr, err, now, res)
			return
		}
		d.audit(AuditEvent{PR: pr.Number, Action: "spawn_error", Detail: err.Error()})
		return
	}
	d.Tracker.RecordAgentSpawn(pr.Number, failSig, session, now)
	res.AgentsSpawn++
	d.metrics().recordAgentSpawn(ctx, pr.Number, string(kind))
	d.audit(AuditEvent{PR: pr.Number, Action: "agent_spawned",
		Detail: fmt.Sprintf("kind=%s session=%s sig=%s", kind, session, failSig)})
}

// recordEscalation persists an escalation and emits its metric, unless this is
// a dry run. Auditing and counting stay unconditional: a dry run is supposed to
// show what the loop WOULD do, and hiding the refusal would defeat that.
// deferSpawn is defer-don't-block: record a handoff, escalate, keep going.
func (d *Driver) deferSpawn(ctx context.Context, pr PR, err error, now time.Time, res *TickResult) {
	d.recordEscalation(ctx, pr.Number, "agent substrate unavailable: "+err.Error(), "spawn_unavailable", now)
	res.Escalated++
	d.audit(AuditEvent{PR: pr.Number, Action: "spawn_deferred", Detail: err.Error()})
}

func (d *Driver) recordEscalation(ctx context.Context, pr int, reason, kind string, now time.Time) {
	d.Tracker.RecordEscalation(pr, reason, kind, now)
	d.metrics().recordEscalation(ctx, pr, kind)
}

func (d *Driver) escalate(ctx context.Context, pr PR, cls Classification, now time.Time) {
	d.recordEscalation(ctx, pr.Number, cls.Reason, string(cls.State), now)
	d.audit(AuditEvent{PR: pr.Number, State: cls.State, Action: "escalated", Detail: cls.Reason})
}

// SessionName is the deterministic AGM session name for a PR's agent, used both
// to spawn and to detect an in-flight agent.
func SessionName(pr int) string { return fmt.Sprintf("mergeloop/pr-%d", pr) }

// failureSignature is a short, stable key for the current failure so repeated
// identical failures count toward the attempt cap but a changed failure resets
// it. It is the sorted set of failing required check names.
func failureSignature(pr PR) string {
	var names []string
	for _, c := range pr.requiredChecks() {
		if c.Verdict == CheckFail {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return "unknown"
	}
	// Simple insertion sort to avoid importing sort for a tiny slice.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j-1] > names[j]; j-- {
			names[j-1], names[j] = names[j], names[j-1]
		}
	}
	return strings.Join(names, ",")
}

func isNotReady(err error) bool         { return errors.Is(err, ErrNotReady) }
func isSpawnUnavailable(err error) bool { return errors.Is(err, ErrSpawnUnavailable) }

// appendAudit writes one JSONL line to the merge-loop audit log, mirroring the
// safe-merge audit convention.
func appendAudit(ev AuditEvent) {
	if ev.Action == "update_slot_released" {
		fmt.Fprintf(os.Stderr, "mergeloop %s PR #%d %s: %s\n", ev.Repo, ev.PR, ev.Action, ev.Detail)
	}
	dir := StateDir()
	if d := os.Getenv("MERGELOOP_AUDIT_DIR"); d != "" {
		dir = d
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "mergeloop-audit.jsonl"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if data, err := json.Marshal(ev); err == nil {
		if _, werr := f.Write(append(data, '\n')); werr != nil {
			_ = f.Close()
			return
		}
	}
	// Explicitly check the Close error on this writable handle rather than
	// deferring an error-ignoring close: a failed Close can mask data loss
	// (flushed buffers, delayed write errors). Nothing is actionable for a
	// best-effort audit log beyond returning, but the error must be observed.
	if cerr := f.Close(); cerr != nil {
		return
	}
}
