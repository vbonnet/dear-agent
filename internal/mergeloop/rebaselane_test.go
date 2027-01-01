package mergeloop

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

func behindPRs(nums ...int) []PR {
	prs := make([]PR, 0, len(nums))
	for _, n := range nums {
		prs = append(prs, PR{Number: n, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"})
	}
	return prs
}

// laneDriver is a driver over prs with a settable clock, the production
// cooldown, and the given number of update slots.
func laneDriver(t *testing.T, prs []PR, slots int) (*Driver, *Tracker, *fakeRebaser, *time.Time) {
	t.Helper()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	reb := &fakeRebaser{}
	d, tr := newTestDriver(t, prs, &Deps{Rebaser: reb, Clock: func() time.Time { return now }})
	d.RebaseCooldown = 30 * time.Minute
	d.RebaseFailureBackoff = 5 * time.Minute
	d.MaxUpdatesInFlight = slots
	return d, tr, reb, &now
}

func laneTick(t *testing.T, d *Driver) TickResult {
	t.Helper()
	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	return res
}

type interruptedUpdate struct{ cancel context.CancelFunc }

func (r interruptedUpdate) Rebase(ctx context.Context, _ string, pr int) error {
	if pr == 3 {
		r.cancel()
		return ctx.Err()
	}
	return nil
}

func TestInterruptedUpdateCanRetry(t *testing.T) {
	for name, prs := range map[string][]PR{
		"last":   behindPRs(1, 3),
		"middle": behindPRs(1, 3, 4),
	} {
		t.Run(name, func(t *testing.T) {
			d, tr, working, _ := laneDriver(t, prs, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			d.Deps.Rebaser = interruptedUpdate{cancel}
			if res, err := d.Tick(ctx); !errors.Is(err, context.Canceled) || res.Rebased != 1 {
				t.Errorf("interrupted tick rebased %d, error %v", res.Rebased, err)
			}
			// On restart the first update still occupies one slot. The
			// interrupted PR should get the other one without a backoff.
			restarted, err := LoadTracker(d.Repo, tr.path)
			if err != nil {
				t.Fatal(err)
			}
			if _, seen := restarted.records[4]; seen {
				t.Error("PR 4 has a record, but the interrupted pass never reached it")
			}
			d.Tracker, d.Deps.Rebaser = restarted, working
			laneTick(t, d)
			if !slices.Equal(working.calls, []int{3}) {
				t.Errorf("updates after restart = %v, want only PR 3", working.calls)
			}
		})
	}
}

// MLP-27: main moves once per merge, so bringing every behind PR up to date
// starts one CI run per PR and all but one of them is wasted.
func TestOnlyAsManyUpdatesAsSlots(t *testing.T) {
	d, _, reb, _ := laneDriver(t, behindPRs(9, 7, 5, 3), 2)
	logged := map[int]string{}
	d.Deps.Audit = func(ev AuditEvent) { logged[ev.PR] += ev.Action }

	res := laneTick(t, d)
	if want := []int{3, 5}; !slices.Equal(reb.calls, want) {
		t.Fatalf("updated %v, want the two oldest %v", reb.calls, want)
	}
	if res.Rebased != 2 || res.Skipped != 2 || res.Escalated != 0 || res.Stalled != 0 {
		t.Errorf("result = %+v, want 2 rebased, 2 skipped, nothing escalated or stalled", res)
	}

	want := map[int]string{3: "rebased", 5: "rebased", 7: "update_slot_held", 9: "update_slot_held"}
	if !maps.Equal(logged, want) {
		t.Errorf("logged %v, want %v", logged, want)
	}

	// Their CI is still running, so the slots stay taken.
	laneTick(t, d)
	if len(reb.calls) != 2 {
		t.Errorf("updated %v while both slots were taken", reb.calls)
	}
}

// MLP-28: a PR that keeps falling behind must not keep the slot for itself.
func TestSlotGoesToTheLeastRecentlyUpdated(t *testing.T) {
	d, _, reb, now := laneDriver(t, behindPRs(1, 2, 3), 1)
	for range 4 {
		laneTick(t, d)
		*now = now.Add(31 * time.Minute)
	}
	if want := []int{1, 2, 3, 1}; !slices.Equal(reb.calls, want) {
		t.Errorf("updates went to %v, want turns %v", reb.calls, want)
	}
}

// A merged PR leaves the tracker, so its slot is free at once.
func TestMergeFreesTheSlot(t *testing.T) {
	d, tr, reb, now := laneDriver(t, behindPRs(1, 2), 1)
	laneTick(t, d)
	tr.Forget(1)
	d.Deps.Lister = &fakeLister{prs: behindPRs(2)}
	*now = now.Add(time.Minute)
	laneTick(t, d)
	if want := []int{1, 2}; !slices.Equal(reb.calls, want) {
		t.Errorf("updated %v, want %v", reb.calls, want)
	}
}

// brokenRebaser fails to update one PR and updates the others.
type brokenRebaser struct {
	broken  int
	updated []int
}

func (r *brokenRebaser) Rebase(_ context.Context, _ string, pr int) error {
	if pr == r.broken {
		return errors.New("head moved")
	}
	r.updated = append(r.updated, pr)
	return nil
}

// A failed update started no CI run, so it must not hold a slot; the next PR
// takes it in the same pass, and the one after that waits.
func TestFailedUpdateHoldsNoSlot(t *testing.T) {
	d, _, _, _ := laneDriver(t, behindPRs(1, 2, 3), 1)
	reb := &brokenRebaser{broken: 1}
	d.Deps.Rebaser = reb
	res := laneTick(t, d)
	if want := []int{2}; !slices.Equal(reb.updated, want) || res.Rebased != 1 || res.Skipped != 1 {
		t.Errorf("updated %v (result %+v), want %v and one PR waiting", reb.updated, res, want)
	}
}

// A PR waiting out its failure backoff has no CI run either, so it must not
// hold the slot on later passes.
func TestBackoffHoldsNoSlot(t *testing.T) {
	d, _, _, now := laneDriver(t, behindPRs(1), 1)
	reb := &brokenRebaser{broken: 1}
	d.Deps.Rebaser = reb
	laneTick(t, d)

	d.Deps.Lister = &fakeLister{prs: behindPRs(1, 2)}
	*now = now.Add(time.Minute)
	if res := laneTick(t, d); !slices.Equal(reb.updated, []int{2}) || res.Skipped != 1 {
		t.Errorf("updated %v (result %+v), want PR 2 updated while PR 1 backs off", reb.updated, res)
	}
}

// MLP-27: waiting for a slot is deliberate, however long it lasts.
func TestWaitingForASlotIsNotAStall(t *testing.T) {
	d, tr, reb, now := laneDriver(t, behindPRs(1, 2), 1)
	d.StallThreshold = time.Hour
	d.RebaseCooldown = 6 * time.Hour
	laneTick(t, d)

	// PR 1 is up to date and its CI is still running, so it keeps the slot and
	// only PR 2 could stall.
	current := PR{Number: 1, MergeStateStatus: "BLOCKED", Mergeable: "MERGEABLE", Checks: []Check{reqCheck("ci", CheckPending)}}
	d.Deps.Lister = &fakeLister{prs: append(behindPRs(2), current)}
	*now = now.Add(2 * time.Hour)
	res := laneTick(t, d)
	if reason := tr.Get(2, *now).EscalationReason; reason != "" || res.Stalled != 0 {
		t.Errorf("stalled=%d, PR 2 escalated for %q while it waited its turn", res.Stalled, reason)
	}
	if want := []int{1}; !slices.Equal(reb.calls, want) {
		t.Errorf("updated %v, want PR 2 to wait for PR 1's CI", reb.calls)
	}
}

// A draft or human-only PR never takes a slot from one the loop can merge.
func TestSlotsIgnorePRsTheLoopWouldNotUpdate(t *testing.T) {
	prs := []PR{
		{Number: 1, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE", IsDraft: true},
		{Number: 2, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE", Labels: []string{"needs-human"}},
		{Number: 3, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"},
	}
	d, _, reb, _ := laneDriver(t, prs, 1)
	laneTick(t, d)
	if want := []int{3}; !slices.Equal(reb.calls, want) {
		t.Errorf("updated %v, want %v", reb.calls, want)
	}
}

func TestZeroSlotsMeansNoLimit(t *testing.T) {
	d, _, reb, _ := laneDriver(t, behindPRs(4, 3, 2, 1), 0)
	laneTick(t, d)
	if len(reb.calls) != 4 {
		t.Errorf("updated %v, want all four", reb.calls)
	}
}

// MLP-27, MLP-28: a merge moves the base, so an update made in the same pass is
// wasted. Only turning the limit off allows it. A merge that was requested but
// never confirmed can still land, so it holds the updates too.
func TestMergeGoesBeforeUpdates(t *testing.T) {
	for _, tc := range []struct {
		slots    int
		mergeErr error
		merged   int
		updated  []int
		held     bool
	}{
		{slots: 2, merged: 1, updated: nil, held: true},
		{slots: 2, mergeErr: errors.New("merge confirmation timed out"), merged: 0, updated: nil, held: true},
		{slots: 0, merged: 1, updated: []int{1}, held: false},
	} {
		green := PR{Number: 8, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE", Checks: []Check{reqCheck("ci", CheckPass)}}
		d, _, reb, _ := laneDriver(t, append(behindPRs(1), green), tc.slots)
		var audited []AuditEvent
		d.Deps.Merger = &fakeMerger{err: tc.mergeErr}
		d.Deps.Audit = func(ev AuditEvent) { audited = append(audited, ev) }
		res := laneTick(t, d)
		if res.Merged != tc.merged || !slices.Equal(reb.calls, tc.updated) {
			t.Errorf("slots=%d, merge error %v: merged=%d updated=%v, want %d and %v",
				tc.slots, tc.mergeErr, res.Merged, reb.calls, tc.merged, tc.updated)
		}
		held := slices.ContainsFunc(audited, func(ev AuditEvent) bool { return ev.PR == 1 && ev.Action == "update_slot_held" })
		if held != tc.held {
			t.Errorf("slots=%d, merge error %v: PR 1 logged as held = %v, want %v (%v)",
				tc.slots, tc.mergeErr, held, tc.held, auditActions(audited))
		}
	}
}

type slowUpdate struct{ now *time.Time }

func (s slowUpdate) Rebase(context.Context, string, int) error {
	*s.now = s.now.Add(2 * time.Minute)
	return nil
}

func TestUpdateSlotRunsFromCompletion(t *testing.T) {
	d, _, next, now := laneDriver(t, behindPRs(1, 2), 1)
	d.Deps.Rebaser = slowUpdate{now}
	if got := laneTick(t, d).Rebased; got != 1 {
		t.Fatalf("first pass updated %d PRs", got)
	}
	d.Deps.Rebaser = next
	*now = now.Add(29 * time.Minute)
	if got := laneTick(t, d).Rebased; got != 0 {
		t.Fatalf("updated %v only 29 minutes after completion", next.calls)
	}
	*now = now.Add(time.Minute)
	laneTick(t, d)
	if !slices.Equal(next.calls, []int{2}) {
		t.Fatalf("updates after cooldown = %v, want [2]", next.calls)
	}
}
