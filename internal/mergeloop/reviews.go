package mergeloop

import (
	"context"
	"strings"
)

// ReviewGate answers whether the code a pull request would merge is the code
// its reviewers saw. A pull request that only gained commits from its base
// keeps its reviews; one whose own change differs does not.
type ReviewGate interface {
	// MissingReviews names each review the merge policy asks for that does not
	// cover the pull request's current code. Empty means the merge may proceed.
	MissingReviews(ctx context.Context, repo string, pr PR) ([]string, error)
}

// reviewsHeld reports whether the merge has to wait for a review. An answer
// that cannot be read holds the merge: "unknown" must never read as "reviewed".
//
// It records no action, so the stall clock keeps running and a ready pull
// request that nobody reviews is reported as stalled instead of waiting unseen.
func (d *Driver) reviewsHeld(ctx context.Context, pr PR) bool {
	if d.Deps.Reviews == nil {
		return false
	}
	missing, err := d.Deps.Reviews.MissingReviews(ctx, d.Repo, pr)
	if err != nil {
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "review_gate_error", Detail: err.Error()})
		return true
	}
	if len(missing) > 0 {
		d.audit(AuditEvent{PR: pr.Number, State: StateGreen, Action: "merge_held_reviews",
			Detail: "no clean review of the current code from: " + strings.Join(missing, ", ")})
		return true
	}
	return false
}
