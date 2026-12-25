package mergeloop

import (
	"context"
	"fmt"
	"time"
)

// DefaultCIPendingThreshold is the default bound on one uninterrupted
// CI_PENDING wait before it is escalated. It is well above a normal full CI
// run, so only a check that never starts or never finishes reaches it.
const DefaultCIPendingThreshold = 2 * time.Hour

// pendingEscalationKind owns escalations raised for an over-long CI wait, so
// leaving CI_PENDING clears only those and never another source's record.
const pendingEscalationKind = "ci_pending_stalled"

// notePending moves the pending clock for this tick and, when the PR has left
// CI_PENDING, clears any pending escalation recorded on an earlier tick. It
// returns when the current wait began, or zero when the PR is not pending.
func (d *Driver) notePending(num int, st State, now time.Time) time.Time {
	pending := st == StateCIPending
	since := d.Tracker.NotePending(num, pending, now)
	if !pending {
		d.Tracker.ClearEscalation(num, pendingEscalationKind)
	}
	return since
}

// checkPendingAge escalates a PR that has waited in CI_PENDING longer than
// CIPendingThreshold (MLP-19). A required check that a matching sibling hides
// from missing-check recovery, or one stuck queued, otherwise leaves the PR
// pending with no audit, no metric and no human told. The escalation is
// recorded once per wait rather than every tick.
func (d *Driver) checkPendingAge(ctx context.Context, pr PR, cls Classification, since, now time.Time, res *TickResult) {
	if cls.State != StateCIPending || d.CIPendingThreshold <= 0 || since.IsZero() {
		return
	}
	waited := now.Sub(since)
	if waited <= d.CIPendingThreshold {
		return
	}
	// One record per wait: the first escalation of this wait stands until the
	// PR leaves CI_PENDING. A record from another source (a policy block, a
	// gate refusal) already has a human looking at this PR, and overwriting
	// its specific reason with a generic one would lose it.
	if d.Tracker.Get(pr.Number, now).EscalationReason != "" {
		return
	}
	reason := fmt.Sprintf("CI pending since %s, over %s: %s",
		since.Format(time.RFC3339), d.CIPendingThreshold, cls.Reason)
	res.Escalated++
	d.recordEscalation(ctx, pr.Number, reason, pendingEscalationKind, now)
	d.audit(AuditEvent{PR: pr.Number, State: cls.State, Action: "ci_pending_stalled", Detail: reason})
}
