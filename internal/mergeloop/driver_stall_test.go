package mergeloop

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestNoFalseStallAfterSuccessfulRebase pins the review finding that stall
// escalation was gated on res.Merged alone.
//
// A merge is not the only way a tick makes progress. A behind PR whose rebase
// cooldown has expired is rebased by this very tick, which is real forward
// motion, but the stall branch compared only the merge counter and therefore
// escalated the PR to a human anyway. The same false page fires when the tick's
// progress was spawning a repair agent. Escalation must be judged on whether
// this tick acted, not on whether it merged.
func TestNoFalseStallAfterSuccessfulRebase(t *testing.T) {
	prs := []PR{{Number: 11, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	reb := &fakeRebaser{}
	var evs []AuditEvent
	d, _ := newTestDriver(t, prs, &Deps{
		Rebaser: reb,
		Clock:   func() time.Time { return now },
		Audit:   func(e AuditEvent) { evs = append(evs, e) },
	})
	d.StallThreshold = time.Hour
	d.RebaseCooldown = 30 * time.Minute

	// Tick one rebases and anchors the clock.
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if len(reb.calls) != 1 {
		t.Fatalf("precondition: want 1 rebase on the first tick, got %d", len(reb.calls))
	}

	// Past both the stall threshold and the rebase cooldown, so this tick is
	// stalled on entry yet rebases successfully before the stall is reported.
	evs = nil
	now = now.Add(70 * time.Minute)
	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if res.Rebased != 1 {
		t.Fatalf("precondition: want the second tick to rebase, got Rebased=%d", res.Rebased)
	}
	if hasAction(evs, "stall_detected") {
		t.Errorf("a tick that successfully rebased must not also escalate the PR as stalled, got %v",
			auditActions(evs))
	}
	if res.Stalled != 0 {
		t.Errorf("Stalled = %d, want 0: the tick made progress", res.Stalled)
	}
}

// TestNoSecondEscalationAfterGateRefusal pins the review finding that a green
// PR refused by the blocking-findings gate was escalated twice on one tick.
//
// doMerge records the refusal and increments Escalated with the useful detail
// (the thread ID and excerpt, or the provider error). The stall branch then saw
// no merge/rebase/spawn progress and recorded a SECOND escalation, emitting two
// human-escalation metrics for one PR and overwriting that specific reason with
// a generic stall string. An action that already escalated has said why.
func TestNoSecondEscalationAfterGateRefusal(t *testing.T) {
	prs := []PR{{Number: 21, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var evs []AuditEvent
	d, tr := newTestDriver(t, prs, &Deps{
		Merger: &fakeMerger{},
		// Refuse every merge at the independent gate, the way a real blocking
		// finding does, using the seam the gate already reads.
		Threads: &fakeThreadResolver{blocking: []BlockingFinding{{
			Author: "chatgpt-codex-connector", Severity: SeverityBlocking,
			ThreadID: "PRRT_example", Excerpt: "a blocking finding",
		}}},
		Clock: func() time.Time { return now },
		Audit: func(e AuditEvent) { evs = append(evs, e) },
	})
	d.StallThreshold = time.Hour

	var res TickResult
	for range 6 {
		r, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("tick: %v", err)
		}
		res = r
		now = now.Add(20 * time.Minute)
	}

	if res.Escalated > 1 {
		t.Errorf("Escalated = %d on one tick, want at most 1: the gate refusal already escalated",
			res.Escalated)
	}
	if res.Stalled != 0 {
		t.Errorf("Stalled = %d, want 0: the tick already escalated with a specific reason", res.Stalled)
	}
	if rec := tr.Get(21, now); strings.HasPrefix(rec.EscalationReason, "stalled in") {
		t.Errorf("EscalationReason = %q: a generic stall reason overwrote the gate refusal detail",
			rec.EscalationReason)
	}
}

// TestPersistentGateRefusalEscalatesOnce pins the review finding that an
// unchanged blocking finding re-escalated on every daemon tick.
//
// Each tick overwrote EscalatedAt, incremented Escalated and emitted another
// human_escalation metric, so a finding that had sat untouched for hours looked
// like a brand new escalation every interval and lost the original time that
// said how long it had actually been stuck.
func TestPersistentGateRefusalEscalatesOnce(t *testing.T) {
	prs := []PR{{Number: 31, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	d, tr := newTestDriver(t, prs, &Deps{
		Merger: &fakeMerger{},
		Threads: &fakeThreadResolver{blocking: []BlockingFinding{{
			Author: "chatgpt-codex-connector", Severity: SeverityBlocking,
			ThreadID: "PRRT_same", Excerpt: "the same unchanged finding",
		}}},
		Clock: func() time.Time { return now },
		Audit: func(AuditEvent) {},
	})

	firstTick := now
	total := 0
	for range 4 {
		r, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("tick: %v", err)
		}
		total += r.Escalated
		now = now.Add(10 * time.Minute)
	}

	if total != 1 {
		t.Errorf("escalations across 4 ticks = %d, want 1: the finding never changed", total)
	}
	if at := tr.Get(31, now).EscalatedAt; !at.Equal(firstTick) {
		t.Errorf("EscalatedAt = %v, want the first escalation %v: the original time is the useful one",
			at, firstTick)
	}
}

// TestStallEscalatesOnceAndResetsAfterRecovery pins two review findings on the
// escalation paths.
//
// The stall branch recorded the same escalation every tick, so an unchanged
// stall looked freshly escalated each interval, the same defect already fixed
// on the gate-refusal path. And deduplicating on the reason alone never
// cleared once the gate recovered, so a finding that returned with an
// identical reason was suppressed as a duplicate of a resolved one.
func TestStallEscalatesOnceAndResetsAfterRecovery(t *testing.T) {
	prs := []PR{{Number: 41, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	mg := &fakeMerger{err: fmt.Errorf("unresolved review threads: %w", ErrNotReady)}
	d, tr := newTestDriver(t, prs, &Deps{
		Merger: mg, Threads: &fakeThreadResolver{},
		Clock: func() time.Time { return now },
		Audit: func(AuditEvent) {},
	})
	d.StallThreshold = time.Hour

	total := 0
	for range 8 {
		r, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("tick: %v", err)
		}
		total += r.Escalated
		now = now.Add(20 * time.Minute)
	}
	if total != 1 {
		t.Errorf("stall escalations across 8 ticks = %d, want 1: the stall never changed", total)
	}

	// The PR merges, which clears the durable escalation, so a later identical
	// reason must be able to escalate again rather than read as a duplicate.
	if rec := tr.Get(41, now); rec.EscalationReason != "" {
		mg.err = nil
		if _, err := d.Tick(context.Background()); err != nil {
			t.Fatalf("recovery tick: %v", err)
		}
		if got := tr.Get(41, now).EscalationReason; got != "" {
			t.Errorf("EscalationReason = %q after recovery, want cleared so a "+
				"returning finding is not suppressed as a duplicate", got)
		}
	}
}

// TestDeduplicatedGateRefusalSuppressesStall pins the ce-lr7j review finding
// that a persistent gate refusal and the stall escalation alternated forever.
//
// Once the refusal was deduplicated, doMerge no longer incremented Escalated,
// so after the stall threshold the stall branch overwrote the specific thread
// ID and excerpt with a generic stall reason. The next tick saw a different
// stored reason, re-recorded the refusal, and the two reasons, timestamps and
// human-escalation metrics then flipped on every tick. A refusal that is still
// active this tick has already said why the PR is not moving.
func TestDeduplicatedGateRefusalSuppressesStall(t *testing.T) {
	prs := []PR{{Number: 51, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	d, tr := newTestDriver(t, prs, &Deps{
		Merger: &fakeMerger{},
		Threads: &fakeThreadResolver{blocking: []BlockingFinding{{
			Author: "chatgpt-codex-connector", Severity: SeverityBlocking,
			ThreadID: "PRRT_persist", Excerpt: "a finding nobody has addressed",
		}}},
		Clock: func() time.Time { return now },
		Audit: func(AuditEvent) {},
	})
	d.StallThreshold = time.Hour

	total := 0
	for i := range 10 {
		r, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		total += r.Escalated
		if r.Stalled != 0 {
			t.Errorf("tick %d: Stalled = %d, want 0 while the gate refusal is active", i, r.Stalled)
		}
		if rec := tr.Get(51, now); rec.EscalationKind != "merge_blocked_findings" {
			t.Errorf("tick %d: EscalationKind = %q (%q), want the gate refusal kept",
				i, rec.EscalationKind, rec.EscalationReason)
		}
		now = now.Add(20 * time.Minute)
	}
	if total != 1 {
		t.Errorf("escalations across 10 ticks = %d, want 1: the refusal never changed", total)
	}
}

// TestProgressClearsPriorStallEscalation pins the ce-lr7j review finding that
// a recovered stall stayed durably escalated.
//
// The progress check stopped a NEW stall being reported on a tick that rebased
// or spawned an agent, but the stall recorded on an earlier tick was never
// cleared, so the agent-in-flight and CI-pending ticks that follow kept
// presenting a human escalation for a PR that was moving again.
func TestProgressClearsPriorStallEscalation(t *testing.T) {
	prs := []PR{{Number: 61, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	lister := &fakeLister{prs: prs}
	d, tr := newTestDriver(t, prs, &Deps{
		Lister:  lister,
		Rebaser: &fakeRebaser{},
		Merger:  &fakeMerger{err: fmt.Errorf("soak window: %w", ErrNotReady)},
		Threads: &fakeThreadResolver{},
		Clock:   func() time.Time { return now },
		Audit:   func(AuditEvent) {},
	})
	d.StallThreshold = time.Hour

	for range 5 {
		if _, err := d.Tick(context.Background()); err != nil {
			t.Fatalf("tick: %v", err)
		}
		now = now.Add(20 * time.Minute)
	}
	if kind := tr.Get(61, now).EscalationKind; kind != "stalled" {
		t.Fatalf("precondition: want a stall escalation, got kind %q", kind)
	}

	// main moves on; this tick rebases the PR, which is forward motion.
	lister.prs = []PR{{Number: 61, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}}
	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("rebase tick: %v", err)
	}
	if res.Rebased != 1 {
		t.Fatalf("precondition: want the tick to rebase, got Rebased=%d", res.Rebased)
	}
	if rec := tr.Get(61, now); rec.EscalationReason != "" {
		t.Errorf("EscalationReason = %q after the PR made progress, want the stall cleared",
			rec.EscalationReason)
	}
}
