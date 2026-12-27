package mergeloop

import (
	"context"
	"errors"
	"testing"
	"time"
)

// MLP-18: a failed rebase starts no CI run, so it must not start the CI-sized
// cooldown or count as progress. It backs off on its own short, doubling,
// capped schedule, and a success clears that schedule.
func TestFailedRebaseBacksOffWithoutCooldown(t *testing.T) {
	prs := []PR{{Number: 1, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"}}
	reb := &fakeRebaser{err: errors.New("GitHub refused: head moved")}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	d, tr := newTestDriver(t, prs, &Deps{Rebaser: reb, Clock: func() time.Time { return now }})
	d.RebaseCooldown = 30 * time.Minute
	d.RebaseFailureBackoff = 5 * time.Minute

	tick := func(label string) TickResult {
		t.Helper()
		res, err := d.Tick(context.Background())
		if err != nil {
			t.Fatalf("Tick (%s): %v", label, err)
		}
		return res
	}

	tick("first failure")
	rec := tr.Get(1, now)
	if !rec.LastRebaseAt.IsZero() {
		t.Fatalf("a failed rebase stamped LastRebaseAt = %v; it must not start the CI cooldown", rec.LastRebaseAt)
	}
	if !rec.LastActionAt.IsZero() {
		t.Fatalf("a failed rebase stamped LastActionAt = %v; a failure is not progress", rec.LastActionAt)
	}
	if rec.RebaseFailures != 1 {
		t.Fatalf("RebaseFailures = %d, want 1", rec.RebaseFailures)
	}

	// Inside the 5-minute failure backoff: no retry.
	now = now.Add(4 * time.Minute)
	if res := tick("within backoff"); res.Skipped != 1 || len(reb.calls) != 1 {
		t.Fatalf("within backoff: skipped=%d calls=%d, want 1 and 1", res.Skipped, len(reb.calls))
	}

	// After 5 minutes (well inside the 30-minute CI cooldown): retried.
	now = now.Add(2 * time.Minute)
	tick("after first backoff")
	if len(reb.calls) != 2 {
		t.Fatalf("calls after first backoff = %d, want 2", len(reb.calls))
	}

	// Second consecutive failure doubles the wait to 10 minutes.
	now = now.Add(9 * time.Minute)
	tick("within doubled backoff")
	if len(reb.calls) != 2 {
		t.Fatalf("calls within doubled backoff = %d, want still 2", len(reb.calls))
	}

	// A success clears the failure schedule and starts the CI cooldown.
	reb.err = nil
	now = now.Add(2 * time.Minute)
	if res := tick("success"); res.Rebased != 1 {
		t.Fatalf("success tick Rebased = %d, want 1", res.Rebased)
	}
	rec = tr.Get(1, now)
	if rec.RebaseFailures != 0 || rec.LastRebaseAt.IsZero() {
		t.Fatalf("after success: failures=%d lastRebase=%v, want 0 and set", rec.RebaseFailures, rec.LastRebaseAt)
	}
}

func TestRebaseFailureWaitIsCapped(t *testing.T) {
	d := &Driver{RebaseFailureBackoff: 5 * time.Minute}
	for failures, want := range map[int]time.Duration{
		0: 0, 1: 5 * time.Minute, 2: 10 * time.Minute, 3: 20 * time.Minute,
		4: 40 * time.Minute, 5: 40 * time.Minute, 50: 40 * time.Minute,
	} {
		if got := d.rebaseFailureWait(&PRRecord{RebaseFailures: failures}); got != want {
			t.Errorf("failures=%d wait=%s, want %s", failures, got, want)
		}
	}
	if got := (&Driver{}).rebaseFailureWait(&PRRecord{RebaseFailures: 3}); got != 0 {
		t.Errorf("zero backoff wait = %s, want 0 (disabled)", got)
	}
}
