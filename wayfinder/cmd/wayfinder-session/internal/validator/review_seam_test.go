package validator

import (
	"os"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

// TestMain turns persona reviews off for the whole package, so no test
// reaches a real model or the Claude Code CLI on the developer's PATH. Tests
// that exercise the review path install their own backends and reviewer.
func TestMain(m *testing.M) {
	_ = os.Setenv(reviewpersona.BackendEnv, "none")
	os.Exit(m.Run())
}

// withReview installs fake backends and a fake reviewer for one test.
func withReview(t *testing.T, backends []reviewpersona.Backend, err error, reviewer personaReviewer) {
	t.Helper()
	oldResolve, oldNew := resolveReviewBackends, newReviewer
	t.Cleanup(func() { resolveReviewBackends, newReviewer = oldResolve, oldNew })
	resolveReviewBackends = func() (reviewpersona.Selection, error) {
		return reviewpersona.Selection{Backends: backends}, err
	}
	newReviewer = func(reviewpersona.Selection) personaReviewer { return reviewer }
}
