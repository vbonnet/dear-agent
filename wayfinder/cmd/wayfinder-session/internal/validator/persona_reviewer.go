package validator

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// personaReviewer runs one persona's review of a deliverable and returns its
// vote. An error wrapping reviewpersona.ErrNoCredentials means the review
// could not start for want of credentials; any other error is a review that
// broke. The context carries the gate's cancellation and its total deadline.
type personaReviewer func(ctx context.Context, persona, artifactName, content, phaseName string) (*Vote, error)

// newPersonaReviewer reviews through the shared persona registry and the
// selected backends. The Claude Code CLI runs under the gate's bounded-command
// rules (WFVALID-21 to WFVALID-24); the API backend is bounded by the same
// deadline through its context.
func newPersonaReviewer(sel reviewpersona.Selection) personaReviewer {
	runner := reviewpersona.Runner{
		Backends: sel.Backends,
		Explicit: sel.Explicit,
		RunCLI:   boundedCLI,
		Model:    os.Getenv(reviewpersona.ModelEnv),
	}
	return reviewWith(runner)
}

func reviewWith(runner reviewpersona.Runner) personaReviewer {
	return func(ctx context.Context, persona, artifactName, content, phaseName string) (*Vote, error) {
		p, err := reviewpersona.Lookup(persona)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, personaReviewTimeout)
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
// into the review. The prompt goes on standard input. The command gets what
// is left of the context's deadline, never more than one persona's timeout,
// does not start once the context is done, and is killed with its process
// group if the context is cancelled while it runs.
func boundedCLI(ctx context.Context, args, env []string, stdin string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if env == nil {
		// The selected environment replaces the parent's, so an empty
		// selection must stay empty rather than inherit everything.
		env = []string{}
	}
	timeout := personaReviewTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if left := time.Until(deadline); left < timeout {
			timeout = left
		}
	}
	if timeout <= 0 {
		return "", context.DeadlineExceeded
	}
	res := boundedexec.Command{
		Dir:        os.TempDir(),
		Label:      "persona review",
		Name:       "claude",
		Args:       args,
		ReplaceEnv: env,
		Input:      stdin,
		Context:    ctx,
		Timeout:    timeout,
		Quiet:      true,
	}.Run()
	if res.TimedOut {
		return res.Output, fmt.Errorf("persona review timed out after %s: %w", timeout.Round(time.Second), context.DeadlineExceeded)
	}
	if res.Truncated {
		return res.Output, fmt.Errorf("persona review output exceeded %d bytes: %w", boundedexec.MaxOutputBytes, reviewpersona.ErrCLIOutputTruncated)
	}
	return res.Output, res.Err
}
