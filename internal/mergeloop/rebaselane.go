package mergeloop

import (
	"cmp"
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
func (d *Driver) orderForUpdates(prs []PR, now time.Time) []PR {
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
			d.Tracker.Get(a.Number, now).LastRebaseAt.Compare(d.Tracker.Get(b.Number, now).LastRebaseAt),
			cmp.Compare(a.Number, b.Number),
		)
	})
	return ordered
}

// updatesInFlight counts the open PRs this loop updated within the rebase
// cooldown, the time their CI run needs. The bound keeps a check that never
// finishes from holding a slot forever.
func (d *Driver) updatesInFlight(prs []PR, now time.Time) int {
	n := 0
	for _, pr := range prs {
		if d.rebaseCoolingDown(d.Tracker.Get(pr.Number, now), now) {
			n++
		}
	}
	return n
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
