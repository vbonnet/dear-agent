package mergeloop

import (
	"context"
	"errors"
	"testing"
)

type fakeReviewGate struct {
	missing []string
	err     error
}

func (f fakeReviewGate) MissingReviews(context.Context, string, PR) ([]string, error) {
	return f.missing, f.err
}

func TestMergeWaitsForReviews(t *testing.T) {
	for name, tc := range map[string]struct {
		gate   ReviewGate
		merges int
		action string
	}{
		"no gate configured":          {nil, 1, "merged"},
		"both reviews cover the code": {fakeReviewGate{}, 1, "merged"},
		"one review is missing":       {fakeReviewGate{missing: []string{"Gemini"}}, 0, "merge_held_reviews"},
		"reviews can't be read":       {fakeReviewGate{err: errors.New("offline")}, 0, "review_gate_error"},
	} {
		t.Run(name, func(t *testing.T) {
			pr := greenPR(7)
			pr.HeadSHA = "reviewed"
			merger, threads := &fakeMerger{}, &fakeThreadResolver{}
			var audit []AuditEvent
			d, tr := newTestDriver(t, []PR{pr}, &Deps{
				Merger: merger, Threads: threads, Reviews: tc.gate,
				Audit: func(e AuditEvent) { audit = append(audit, e) },
			})
			res, err := d.Tick(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if res.Merged != tc.merges || len(merger.calls) != tc.merges {
				t.Errorf("merged %d, merge calls %v, want %d", res.Merged, merger.calls, tc.merges)
			}
			if tc.merges == 1 && merger.heads[0] != pr.HeadSHA {
				t.Errorf("merged head %q, want the reviewed %q", merger.heads[0], pr.HeadSHA)
			}
			if !hasAction(audit, tc.action) {
				t.Errorf("audit %v lacks %q", auditActions(audit), tc.action)
			}
			if tc.merges == 0 {
				if len(threads.calls) != 0 {
					t.Error("a held pull request must keep its threads as they are")
				}
				if !tr.Get(7, d.now()).LastActionAt.IsZero() {
					t.Error("waiting is not progress: the stall clock has to keep running")
				}
			}
		})
	}
}
