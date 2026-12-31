package validator

import (
	"os"
	"testing"
)

// TestMain clears the review backend variables, so a developer who exports
// WAYFINDER_REVIEW_BACKEND=claude-cli neither fails these tests nor starts
// real claude calls from a gated phase. Tests that need a backend set it
// with t.Setenv.
func TestMain(m *testing.M) {
	for _, name := range []string{ReviewBackendEnv, ReviewModelEnv, ReviewEffortEnv} {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}
