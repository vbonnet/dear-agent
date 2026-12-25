package mergeloop

import (
	"context"
	"strings"
	"testing"
	"time"
)

func pendingPR(num int) PR {
	return PR{Number: num, MergeStateStatus: "BLOCKED", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPending)}}
}

// TestMLP19_LongPendingEscalatesOnce pins MLP-19. A PR whose required check
// never finishes stays in CI_PENDING, which is not a stall, so before this
// bound nothing was ever escalated for it.
func TestMLP19_LongPendingEscalatesOnce(t *testing.T) {
	lister := &fakeLister{prs: []PR{pendingPR(31)}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var evs []AuditEvent
	d, tr := newTestDriver(t, nil, &Deps{
		Lister: lister,
		Clock:  func() time.Time { return now },
		Audit:  func(e AuditEvent) { evs = append(evs, e) },
	})
	d.CIPendingThreshold = 2 * time.Hour

	tick := func(label string) TickResult {
		t.Helper()
		res, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		return res
	}

	if res := tick("first"); res.Escalated != 0 {
		t.Fatalf("a fresh wait must not escalate, got Escalated=%d", res.Escalated)
	}
	now = now.Add(90 * time.Minute)
	if res := tick("under threshold"); res.Escalated != 0 {
		t.Fatalf("a wait under the threshold must not escalate, got Escalated=%d", res.Escalated)
	}

	now = now.Add(time.Hour)
	if res := tick("over threshold"); res.Escalated != 1 {
		t.Fatalf("a wait over the threshold must escalate once, got Escalated=%d", res.Escalated)
	}
	rec := tr.Get(31, now)
	if rec.EscalationKind != pendingEscalationKind {
		t.Fatalf("EscalationKind = %q, want %q", rec.EscalationKind, pendingEscalationKind)
	}
	if !strings.Contains(rec.EscalationReason, "required CI still running") {
		t.Errorf("reason %q should carry the classifier's reason", rec.EscalationReason)
	}
	if !hasAction(evs, "ci_pending_stalled") {
		t.Errorf("want a ci_pending_stalled audit event, got %v", auditActions(evs))
	}

	now = now.Add(30 * time.Minute)
	if res := tick("still pending"); res.Escalated != 0 {
		t.Errorf("an unchanged wait must not escalate again, got Escalated=%d", res.Escalated)
	}

	// CI finishes and the PR goes green: the pending escalation clears and a
	// later wait starts a fresh clock.
	lister.prs = []PR{{Number: 31, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	d.Deps.Merger = &fakeMerger{}
	d.Deps.Threads = &fakeThreadResolver{}
	now = now.Add(10 * time.Minute)
	tick("green")
	if r := tr.Get(31, now); r.EscalationKind == pendingEscalationKind || !r.PendingSinceAt.IsZero() {
		t.Errorf("leaving CI_PENDING must clear the wait and its escalation, got kind=%q since=%v",
			r.EscalationKind, r.PendingSinceAt)
	}
}

// TestMLP19_PendingKeepsOtherEscalation: a PR already escalated by another
// source keeps that specific reason while it waits.
func TestMLP19_PendingKeepsOtherEscalation(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	d, tr := newTestDriver(t, []PR{pendingPR(32)}, &Deps{Clock: func() time.Time { return now }})
	d.CIPendingThreshold = time.Hour
	tr.RecordEscalation(32, "gate refused: thread T1", "merge_blocked_findings", now)

	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Escalated != 0 {
		t.Errorf("must not escalate over another source's record, got Escalated=%d", res.Escalated)
	}
	if got := tr.Get(32, now).EscalationReason; got != "gate refused: thread T1" {
		t.Errorf("EscalationReason = %q, want the original reason kept", got)
	}
}

// TestMLP19_ZeroThresholdDisables keeps the old behaviour available.
func TestMLP19_ZeroThresholdDisables(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	d, _ := newTestDriver(t, []PR{pendingPR(33)}, &Deps{Clock: func() time.Time { return now }})
	for range 3 {
		if res, err := d.Tick(context.Background()); err != nil || res.Escalated != 0 {
			t.Fatalf("threshold 0 must never escalate a pending PR: res=%+v err=%v", res, err)
		}
		now = now.Add(24 * time.Hour)
	}
}
