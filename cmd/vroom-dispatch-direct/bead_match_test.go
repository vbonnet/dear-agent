package main

import "testing"

// A worker branch carries the session-normalized id, and safe-pr stamps
// "Closes <id>" in the body. Both must count, and a parent bead must never be
// matched by its child's branch.
// VDD-31
func TestPRCoversBead(t *testing.T) {
	tests := []struct {
		name string
		pr   pullRequest
		id   string
		want bool
	}{
		{"child bead by normalized worker branch", pullRequest{HeadRefName: "workers/ce-6as-10/change", Title: "fix thing"}, "ce-6as.10", true},
		{"parent not matched by child worker branch", pullRequest{HeadRefName: "workers/ce-6as-10/change", Title: "fix thing"}, "ce-6as", false},
		{"bead by body Closes line", pullRequest{HeadRefName: "fix/thing", Title: "fix thing", Body: "Summary\n\nCloses ce-xyz.3\n"}, "ce-xyz.3", true},
		{"parent not matched by child Closes line", pullRequest{HeadRefName: "fix/thing", Title: "fix thing", Body: "Closes ce-xyz.3"}, "ce-xyz", false},
		{"body mention without Closes does not count", pullRequest{HeadRefName: "fix/thing", Title: "fix thing", Body: "see ce-xyz for context"}, "ce-xyz", false},
		{"plain bead branch still matches", pullRequest{HeadRefName: "workers/ce-bi19/change"}, "ce-bi19", true},
		{"descriptive branch still matches", pullRequest{HeadRefName: "fix/ce-bi19-retro"}, "ce-bi19", true},
		{"title still matches", pullRequest{HeadRefName: "x", Title: "feat: thing (ce-5z0o)"}, "ce-5z0o", true},
		{"unrelated", pullRequest{HeadRefName: "x", Title: "y", Body: "z"}, "ce-zzzz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := prCoversBead(tt.pr, tt.id); got != tt.want {
				t.Errorf("prCoversBead(%+v, %q) = %v, want %v", tt.pr, tt.id, got, tt.want)
			}
		})
	}
}

func TestFindMergedEvidence_ChildAndParent(t *testing.T) {
	merged := []pullRequest{{Number: 9, HeadRefName: "workers/ce-xyz-3/change", Title: "fix thing", Body: "Closes ce-xyz.3"}}
	if _, ok := findMergedEvidence("ce-xyz.3", merged); !ok {
		t.Error("the child bead's own merged PR should be found")
	}
	if _, ok := findMergedEvidence("ce-xyz", merged); ok {
		t.Error("the parent must not be closed by its child's merged PR")
	}
}
