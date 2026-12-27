package mergeloop

import (
	"context"
	"errors"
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

// MLP-27: main moves once per merge, so bringing every behind PR up to date
// starts one CI run per PR and all but one of them is wasted.
func TestOnlyAsManyUpdatesAsSlots(t *testing.T) {
	d, _, reb, _ := laneDriver(t, behindPRs(9, 7, 5, 3), 2)

	res := laneTick(t, d)
	if want := []int{3, 5}; !slices.Equal(reb.calls, want) {
		t.Fatalf("updated %v, want the two oldest %v", reb.calls, want)
	}
	if res.Rebased != 2 || res.Skipped != 2 || res.Escalated != 0 || res.Stalled != 0 {
		t.Errorf("result = %+v, want 2 rebased, 2 skipped, nothing escalated or stalled", res)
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

// A failed update started no CI run, so it must not hold a slot while it backs
// off; the next PR takes the turn.
func TestFailedUpdateHoldsNoSlot(t *testing.T) {
	d, _, reb, now := laneDriver(t, behindPRs(1, 2), 1)
	reb.err = errors.New("head moved")
	laneTick(t, d)
	reb.err = nil
	*now = now.Add(time.Minute)
	laneTick(t, d)
	if want := []int{1, 2}; !slices.Equal(reb.calls, want) {
		t.Errorf("updated %v, want %v", reb.calls, want)
	}
}

// MLP-27: waiting for a slot is deliberate, however long it lasts.
func TestWaitingForASlotIsNotAStall(t *testing.T) {
	d, tr, _, now := laneDriver(t, behindPRs(1, 2), 1)
	d.StallThreshold = time.Hour
	d.RebaseCooldown = 6 * time.Hour
	laneTick(t, d)
	*now = now.Add(2 * time.Hour)
	laneTick(t, d)
	if reason := tr.Get(2, *now).EscalationReason; reason != "" {
		t.Errorf("PR 2 was escalated while it waited its turn: %s", reason)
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

// MLP-28: a merge moves the base, so an update made in the same pass is wasted.
func TestMergeGoesBeforeUpdates(t *testing.T) {
	green := PR{Number: 8, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE", Checks: []Check{reqCheck("ci", CheckPass)}}
	prs := append(behindPRs(1), green)
	d, _, reb, _ := laneDriver(t, prs, 2)
	merger := &fakeMerger{}
	d.Deps.Merger = merger
	res := laneTick(t, d)
	if res.Merged != 1 || len(reb.calls) != 0 {
		t.Errorf("merged=%d updated=%v, want the merge alone", res.Merged, reb.calls)
	}
}
