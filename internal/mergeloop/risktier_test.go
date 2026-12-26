package mergeloop

import (
	"strings"
	"testing"
)

// TestTierForPathsMatchesClassify pins the scale to the merge line: a change
// is critical exactly when its paths alone keep the merge loop from merging it.
func TestTierForPathsMatchesClassify(t *testing.T) {
	cases := map[string]struct {
		paths []string
		want  RiskTier
	}{
		"nothing changed":     {nil, TierRoutine},
		"ordinary code":       {[]string{"engram/cmd/engram/main.go", "README.md"}, TierRoutine},
		"the merge loop":      {[]string{"README.md", "internal/mergeloop/classify.go"}, TierCritical},
		"agent instructions":  {[]string{"AGENTS.md"}, TierCritical},
		"renamed out of auth": {[]string{"pkg/auth/token.go", "pkg/plain/token.go"}, TierCritical},
	}
	p := NewPolicy()
	for name, tc := range cases {
		tier, reason := p.TierForPaths(tc.paths)
		if tier != tc.want {
			t.Errorf("%s: tier = %q, want %q", name, tier, tc.want)
		}
		if critical := tier == TierCritical; critical != strings.Contains(reason, "touches sensitive path") {
			t.Errorf("%s: tier %q came with reason %q", name, tier, reason)
		}
		state := p.Classify(PR{Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN", ChangedFiles: tc.paths}, 0, false).State
		if (state == StateBlockedPolicy) != (tier == TierCritical) {
			t.Errorf("%s: classified %s but tier %q", name, state, tier)
		}
	}
}
