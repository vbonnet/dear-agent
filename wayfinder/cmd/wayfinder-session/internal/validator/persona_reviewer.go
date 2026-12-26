package validator

import (
	"context"
	"fmt"
	"os"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// personaReviewer runs one persona's review of a deliverable and returns its
// vote. An error wrapping reviewpersona.ErrNoCredentials means the review
// could not start for want of credentials; any other error is a review that
// broke.
type personaReviewer func(persona, artifactName, content, phaseName string) (*Vote, error)

// newPersonaReviewer reviews through the shared persona registry and the
// given backends. The Claude Code CLI runs under the gate's bounded-command
// rules (WFVALID-21 to WFVALID-24); the API backend is bounded by the same
// timeout through its context.
func newPersonaReviewer(backends []reviewpersona.Backend) personaReviewer {
	runner := reviewpersona.Runner{
		Backends: backends,
		RunCLI:   boundedCLI,
		Model:    os.Getenv(reviewpersona.ModelEnv),
	}
	return reviewWith(runner)
}

func reviewWith(runner reviewpersona.Runner) personaReviewer {
	return func(persona, artifactName, content, phaseName string) (*Vote, error) {
		p, err := reviewpersona.Lookup(persona)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), personaReviewTimeout)
		defer cancel()
		review, err := runner.Review(ctx, p, phaseName, artifactName, content)
		if err != nil {
			return nil, err
		}
		vote := deriveVote(toPersonaReview(review), persona, phaseName)
		vote.CanBlock = p.CanBlock
		vote.Backend = string(review.Backend)
		return vote, nil
	}
}

func toPersonaReview(r reviewpersona.Review) personaReview {
	out := personaReview{Name: r.Persona, Summary: r.Summary}
	for _, f := range r.Findings {
		out.Findings = append(out.Findings, personaFinding{
			Severity:    f.Severity,
			Message:     f.Message,
			Suggestions: f.Suggestions,
		})
	}
	return out
}

// boundedCLI runs the Claude Code CLI as a bounded gate command from the
// temporary directory, so the repository's own agent instructions do not load
// into the review.
func boundedCLI(_ context.Context, args, env []string) (string, error) {
	res := boundedexec.Command{
		Dir:     os.TempDir(),
		Label:   "persona review",
		Name:    "claude",
		Args:    args,
		Env:     env,
		Timeout: personaReviewTimeout,
		Quiet:   true,
	}.Run()
	if res.TimedOut {
		return res.Output, fmt.Errorf("persona review timed out after %s", personaReviewTimeout)
	}
	if res.Truncated {
		return res.Output, fmt.Errorf("persona review output exceeded %d bytes", boundedexec.MaxOutputBytes)
	}
	return res.Output, res.Err
}
