package mergeloop

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

// DefaultMaxUpdatesInFlight is the default for Driver.MaxUpdatesInFlight. Two
// rather than one, so a PR whose checks fail does not idle the queue until its
// cooldown ends.
const DefaultMaxUpdatesInFlight = 2

// orderForUpdates puts PRs that are current with the base first, in the order
// given, then the ones behind it, least recently updated first and oldest
// first among equals (MLP-28). Merging goes first because a merge moves the
// base and would waste an update made in the same pass.
func (d *Driver) orderForUpdates(prs []PR) []PR {
	ordered := slices.Clone(prs)
	slices.SortStableFunc(ordered, func(a, b PR) int {
		aBehind, bBehind := a.MergeStateStatus == "BEHIND", b.MergeStateStatus == "BEHIND"
		switch {
		case !aBehind && !bBehind:
			return 0
		case aBehind != bBehind:
			if bBehind {
				return -1
			}
			return 1
		}
		return cmp.Or(
			d.Tracker.peek(a.Number).LastRebaseAt.Compare(d.Tracker.peek(b.Number).LastRebaseAt),
			cmp.Compare(a.Number, b.Number),
		)
	})
	return ordered
}

const (
	watching = "watching"
	waiting  = "waiting"
	released = "released"
	finished = "finished"
)

// Use the resulting SHA when the provider supplies it. Older wrappers and
// asynchronous REST updates give us only a bounded reservation for the PR.
func (d *Driver) update(ctx context.Context, pr PR) error {
	var head string
	var err error
	if r, ok := d.Deps.Rebaser.(interface {
		RebaseHead(context.Context, string, int) (string, error)
	}); ok {
		head, err = r.RebaseHead(ctx, d.Repo, pr.Number)
	} else {
		err = d.Deps.Rebaser.Rebase(ctx, d.Repo, pr.Number)
	}
	if err == nil {
		t := d.Tracker
		t.mu.Lock()
		r := t.records[pr.Number]
		r.UpdateState, r.UpdateHead, r.UpdateFrom, r.UpdateBase = watching, head, pr.HeadSHA, pr.BaseRefName
		t.mu.Unlock()
	}
	return err
}

// Observe every reservation before spending any slots. Keep the rebase
// timestamp for ordering and the per-PR cooldown after the slot is gone.
func (d *Driver) planUpdates(prs []PR, now time.Time, res *TickResult) {
	if d.MaxUpdatesInFlight <= 0 {
		return
	}
	open := make(map[int]PR, len(prs))
	for _, pr := range prs {
		open[pr.Number] = pr
	}
	bound := max(d.RebaseCooldown, 2*time.Hour)
	var expired []int
	t := d.Tracker
	t.mu.Lock()
	for n, r := range t.records {
		if r.LastRebaseAt.IsZero() || r.UpdateState == finished {
			continue
		}
		// A future timestamp must not extend the wait indefinitely.
		if r.LastRebaseAt.After(now) {
			r.LastRebaseAt = now
		}
		before := r.UpdateState
		r.UpdateState = r.slotState(open[n], now.Sub(r.LastRebaseAt), d.RebaseCooldown, bound)
		switch r.UpdateState {
		case watching, waiting:
			res.updatesInFlight++
		case released:
			if before != released && !d.DryRun {
				expired = append(expired, n)
			}
		}
	}
	t.mu.Unlock()
	slices.Sort(expired)
	for _, n := range expired {
		d.audit(AuditEvent{PR: n, Action: "update_slot_released", Detail: fmt.Sprintf("released update slot at the %s limit, required CI still unconfirmed", bound)})
	}
}

func (r *PRRecord) slotState(pr PR, age, cooldown, bound time.Duration) string {
	if pr.Number == 0 || pr.IsDraft || pr.MergeStateStatus == "DRAFT" ||
		(r.UpdateBase != "" && pr.BaseRefName != r.UpdateBase) ||
		(r.UpdateState == "" && age >= bound) || r.replaced(pr.HeadSHA) {
		return finished
	}
	if r.pendingUpdate(pr) {
		if age >= bound || r.UpdateState == released {
			return released
		}
		return waiting
	}
	if age < cooldown {
		return watching
	}
	return finished
}

func (r *PRRecord) replaced(head string) bool {
	return head != "" && head != r.UpdateFrom && r.UpdateHead != "" && head != r.UpdateHead
}

func (r *PRRecord) pendingUpdate(pr PR) bool {
	// GitHub can still show the old head and its successful checks.
	if pr.HeadSHA == "" && (r.UpdateHead != "" || r.UpdateFrom != "") {
		return true
	}
	if pr.HeadSHA != "" && pr.HeadSHA == r.UpdateFrom && pr.HeadSHA != r.UpdateHead {
		return true
	}
	if pr.HeadSHA != "" {
		r.UpdateHead, r.UpdateFrom = pr.HeadSHA, ""
	}
	// A successful projection returns a non-nil slice, even for an empty policy.
	return (pr.HeadSHA != "" && pr.Checks == nil) || pr.CheckProjectionError != "" || slices.ContainsFunc(pr.Checks, func(c Check) bool {
		return c.Required && c.Verdict == CheckPending
	})
}

// updateSlotHeld reports whether a behind PR must wait its turn, and why.
//
// Under a strict up-to-date rule a merge puts every other PR behind, so of all
// the PRs updated together only the first to merge keeps its CI run. The rest
// are repeated, and while they run they queue for the same few macOS runners
// as the one that could merge.
func (d *Driver) updateSlotHeld(res *TickResult) (bool, string) {
	switch {
	case d.MaxUpdatesInFlight <= 0:
		return false, ""
	case res.MergeAttempts > 0:
		return true, "a merge this pass is about to move the base"
	case res.updatesInFlight >= d.MaxUpdatesInFlight:
		return true, fmt.Sprintf("%d of %d update slots taken", res.updatesInFlight, d.MaxUpdatesInFlight)
	}
	return false, ""
}
