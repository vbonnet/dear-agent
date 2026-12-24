package commands

import (
	"os"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/validator"
)

// TestMain clears the review backend variables, so a developer who exports
// WAYFINDER_REVIEW_BACKEND=claude-cli neither fails these tests nor starts
// real claude calls when a test completes a gated phase.
func TestMain(m *testing.M) {
	for _, name := range []string{validator.ReviewBackendEnv, validator.ReviewModelEnv, validator.ReviewEffortEnv} {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}
