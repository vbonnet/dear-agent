package steps

import (
	"context"
	"testing"
)

// A passing sibling or subtest cannot stand in for a missing top-level case.
func TestProjectionGuardrailRequiresAnExactPass(t *testing.T) {
	for _, tc := range []struct {
		line     string
		wantPass bool
	}{
		{"--- PASS: TestRollback (0.01s)", true},
		{"--- PASS: TestRollbackKeepsFiles (0.01s)", false},
		{"    --- PASS: TestRollback/child (0.01s)", false},
		{"--- SKIP: TestRollback (0.01s)", false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			state := &testSupportRouteState{authProjectionOutput: tc.line + "\n"}
			ctx := context.WithValue(t.Context(), testSupportRouteStateKey{}, state)
			err := requireAuthProjectionTests(ctx, "TestRollback")
			if (err == nil) != tc.wantPass {
				t.Errorf("accepted=%t, want %t for %q", err == nil, tc.wantPass, tc.line)
			}
		})
	}
}
