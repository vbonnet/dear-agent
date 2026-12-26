package safegit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

// The required-persona gate runs each persona listed under required_personas
// in .safe-merge.yml over the pull request's diff and blocks on what it says
// must be fixed. It asks who reviewed, never which model answered: the persona
// registry decides who may block, and any configured backend may do the work.
//
// Unlike expected_reviewers, which waits for a named bot to comment, this gate
// does the review itself, so there is nothing to wait for and no model name to
// keep up to date.

// personaMergeReviewTimeout bounds one persona's review of a diff.
const personaMergeReviewTimeout = 10 * time.Minute

// maxFindingRunes bounds each finding quoted in an error or the audit log.
const maxFindingRunes = 300

// personaReviewLog holds every finished review, one JSON object per line. It
// spares a pull request a second review of the same diff, and it is the record
// a retrospective reads to find blocks that were wrong.
const personaReviewLog = "persona-reviews.jsonl"

// ErrPersonaGate marks a merge refused by the required-persona gate, which runs
// before any merge request.
var ErrPersonaGate = errors.New("required-persona gate")

// errPersonaReviewDidNotRun marks a review that could not start or broke.
// Watch mode stops on it, because polling would ask a model again every
// interval until the timeout.
var errPersonaReviewDidNotRun = errors.New("a required persona review did not run")

// personaReviewRecord is one finished review.
type personaReviewRecord struct {
	Timestamp string `json:"timestamp"`
	Repo      string `json:"repo"`
	PR        int    `json:"pr"`
	// Digest identifies the persona's instructions and the exact diff, so
	// changing either one asks for a new review, and updating a branch from its
	// base does not.
	Digest string               `json:"digest"`
	Review reviewpersona.Review `json:"review"`
}

// personaReviewer reviews one artifact as one persona. Tests replace it so
// they never reach a model.
type personaReviewer func(ctx context.Context, p reviewpersona.Persona, artifactName, content string) (reviewpersona.Review, error)

var newMergeReviewer = func() (personaReviewer, error) {
	backends, err := reviewpersona.Resolve(reviewpersona.Env{Getenv: os.Getenv, LookPath: exec.LookPath})
	if err != nil {
		return nil, err
	}
	runner := reviewpersona.Runner{Backends: backends, Model: os.Getenv(reviewpersona.ModelEnv)}
	return func(ctx context.Context, p reviewpersona.Persona, artifactName, content string) (reviewpersona.Review, error) {
		return runner.Review(ctx, p, "merge", artifactName, content)
	}, nil
}

// checkRequiredPersonas returns nil only when every listed persona has reviewed
// the pull request's current diff and found nothing that must be fixed. A
// review that could not run, for want of a sign-in or because it broke, blocks:
// nothing after this gate would catch an unreviewed change.
func checkRequiredPersonas(ctx context.Context, prNum int, repo string, ids []string, now time.Time) error {
	diff, err := runCommand(exec.CommandContext(ctx, "gh", "pr", "diff", fmt.Sprint(prNum), "--repo", repo))
	if err != nil {
		return fmt.Errorf("reading the diff to review: %w", err)
	}
	if strings.TrimSpace(string(diff)) == "" {
		return errors.New("the pull request has an empty diff, so there is nothing to review")
	}
	var review personaReviewer
	var blocked []string
	for _, id := range ids {
		persona, err := reviewpersona.Lookup(id)
		if err != nil {
			return err
		}
		digest := personaReviewDigest(persona, diff)
		result, done := findPersonaReview(digest)
		if !done {
			if review == nil {
				if review, err = newMergeReviewer(); err != nil {
					return err
				}
			}
			result, err = runPersonaReview(ctx, review, persona, prNum, string(diff))
			if err != nil {
				return err
			}
			if err := recordPersonaReview(personaReviewRecord{
				Timestamp: now.UTC().Format(time.RFC3339), Repo: repo, PR: prNum, Digest: digest, Review: result,
			}); err != nil {
				return err
			}
		}
		blocked = append(blocked, mustFix(persona, result)...)
	}
	if len(blocked) == 0 {
		return nil
	}
	return fmt.Errorf("a required persona found problems that must be fixed first:\n  - %s\n"+
		"Fix them and push. If a finding is wrong, correct that persona's focus in pkg/reviewpersona/personas.yaml, "+
		"which asks for a new review, or have a human merge", strings.Join(blocked, "\n  - "))
}

func runPersonaReview(ctx context.Context, review personaReviewer, p reviewpersona.Persona, prNum int, diff string) (reviewpersona.Review, error) {
	fmt.Fprintf(os.Stderr, "safe-merge: asking the %s persona to review the diff…\n", p.ID)
	ctx, cancel := context.WithTimeout(ctx, personaMergeReviewTimeout)
	defer cancel()
	result, err := review(ctx, p, fmt.Sprintf("the diff of pull request #%d", prNum), diff)
	if errors.Is(err, reviewpersona.ErrNoCredentials) {
		return result, fmt.Errorf("%w: no review backend is signed in for %s: %w", errPersonaReviewDidNotRun, p.ID, err)
	}
	if err != nil {
		return result, fmt.Errorf("%w: %s broke off: %w", errPersonaReviewDidNotRun, p.ID, err)
	}
	return result, nil
}

// mustFix lists the findings that stop the merge. The registry asks reviewers
// to keep CRITICAL and HIGH for problems that must be fixed first.
func mustFix(p reviewpersona.Persona, r reviewpersona.Review) []string {
	if !p.CanBlock {
		return nil
	}
	var out []string
	for _, f := range r.Findings {
		if severity := strings.ToUpper(f.Severity); severity == "CRITICAL" || severity == "HIGH" {
			message := []rune(strings.Join(strings.Fields(f.Message), " "))
			if len(message) > maxFindingRunes {
				message = append(message[:maxFindingRunes], '…')
			}
			out = append(out, fmt.Sprintf("%s, %s: %s", p.ID, severity, string(message)))
		}
	}
	return out
}

// validateRequiredPersonas rejects a persona that is not in the registry or
// cannot block, because requiring either would look like a gate and never stop
// anything.
func validateRequiredPersonas(ids []string) error {
	seen := map[string]bool{}
	for i, id := range ids {
		persona, err := reviewpersona.Lookup(id)
		if err != nil {
			return fmt.Errorf("required_personas[%d]: %w", i, err)
		}
		if !persona.CanBlock {
			return fmt.Errorf("required_personas[%d]: %q cannot block, so requiring it would never stop a merge", i, id)
		}
		if seen[id] {
			return fmt.Errorf("required_personas[%d]: %q is listed twice", i, id)
		}
		seen[id] = true
	}
	return nil
}

func personaReviewDigest(p reviewpersona.Persona, diff []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q\n", p.ID, p.Focus)
	h.Write(diff)
	return hex.EncodeToString(h.Sum(nil))
}

// findPersonaReview returns the last finished review with this digest. An
// unreadable log only costs another review.
func findPersonaReview(digest string) (reviewpersona.Review, bool) {
	f, err := os.Open(filepath.Join(auditLogDir(), personaReviewLog))
	if err != nil {
		return reviewpersona.Review{}, false
	}
	defer func() { _ = f.Close() }()
	var found personaReviewRecord
	ok := false
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		var record personaReviewRecord
		if json.Unmarshal(lines.Bytes(), &record) == nil && record.Digest == digest {
			found, ok = record, true
		}
	}
	return found.Review, ok
}

// recordPersonaReview appends one finished review. Failing to record it is an
// error, because each retry of the merge would pay for the same review again.
func recordPersonaReview(record personaReviewRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encoding the persona review: %w", err)
	}
	dir := auditLogDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("recording the persona review: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, personaReviewLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("recording the persona review: %w", err)
	}
	_, writeErr := f.Write(append(line, '\n'))
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("recording the persona review: %w", err)
	}
	return nil
}
