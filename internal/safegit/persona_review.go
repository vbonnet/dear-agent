package safegit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// personaReviewPhase names this gate in what a persona is told.
const personaReviewPhase = "merge"

// maxFindingRunes bounds each finding quoted in an error or the audit log.
const maxFindingRunes = 300

// personaReviewLog holds every finished review, one JSON object per line. It
// spares a pull request a second review of the same diff, and it is the record
// a retrospective reads to find blocks that were wrong.
const personaReviewLog = "persona-reviews.jsonl"

// ErrPersonaGate marks a merge refused by the required-persona gate, which runs
// before any merge request.
var ErrPersonaGate = errors.New("required-persona gate")

// errPersonaReviewIncomplete marks a review that could not start, broke, or
// could not be recorded. Watch mode stops on it, because polling would ask a
// model again every interval until the timeout.
var errPersonaReviewIncomplete = errors.New("a required persona review did not complete")

// personaReviewRecord is one finished review.
type personaReviewRecord struct {
	Timestamp string `json:"timestamp"`
	Repo      string `json:"repo"`
	PR        int    `json:"pr"`
	// Digest identifies the repository, all the persona is told, and the exact
	// diff, whose index lines name every changed file's content before and
	// after. Changing any of them asks for a new review. Updating a branch from
	// its base does not, unless that touches the same files.
	Digest string               `json:"digest"`
	Review reviewpersona.Review `json:"review"`
}

// personaReviewer reviews one artifact as one persona. Tests replace it so
// they never reach a model.
type personaReviewer func(ctx context.Context, p reviewpersona.Persona, artifactName, content string) (reviewpersona.Review, error)

var newMergeReviewer = func() (personaReviewer, error) {
	selection, err := reviewpersona.Resolve(reviewpersona.Env{Getenv: os.Getenv, LookPath: exec.LookPath})
	if err != nil {
		return nil, err
	}
	runner := reviewpersona.Runner{
		Backends: selection.Backends, Explicit: selection.Explicit, Model: os.Getenv(reviewpersona.ModelEnv),
	}
	return func(ctx context.Context, p reviewpersona.Persona, artifactName, content string) (reviewpersona.Review, error) {
		return runner.Review(ctx, p, personaReviewPhase, artifactName, content)
	}, nil
}

// checkPersonaGate is the P4 required-persona gate. It runs only when
// .safe-merge.yml lists required_personas, over the requested pull request and
// every one below it that merges along. It records in gated what was reviewed,
// and reports whether a persona had to be asked just now.
func checkPersonaGate(ctx context.Context, cfg MergeConfig, now time.Time, gated *gatedMerge) (asked bool, err error) {
	if cfg.config == nil || len(cfg.config.RequiredPersonas) == 0 {
		return false, nil
	}
	gated.reviewed = make(map[int]liveBaseSnapshot)
	parts := append(slices.Clone(gated.lower), stackedPR{Number: cfg.PRNumber, baseRef: gated.state.BaseRefName})
	parts[len(parts)-1].Head.SHA = gated.state.HeadRefOid
	names := strings.Join(cfg.config.RequiredPersonas, ", ")
	for _, pr := range parts {
		if err := runGate(ctx, "personas", func() error {
			at, err := personaRevision(ctx, pr.Number, cfg.Repo, pr.baseRef, pr.Head.SHA)
			if err != nil {
				return err
			}
			gated.reviewed[pr.Number] = at
			fresh, err := checkRequiredPersonas(ctx, pr.Number, cfg.Repo, cfg.config.RequiredPersonas, at, now)
			asked = asked || fresh
			return err
		}); err != nil {
			appendAuditEntry(cfg.Repo, pr.Number, "gate_check", "personas: "+err.Error())
			return asked, fmt.Errorf("%w: PR #%d: %w", ErrPersonaGate, pr.Number, err)
		}
		appendAuditEntry(cfg.Repo, pr.Number, "gate_check", "personas: passed "+names)
		fmt.Fprintf(os.Stderr, "safe-merge: ✓ required personas found nothing that must be fixed in PR #%d (%s)\n", pr.Number, names)
	}
	return asked, nil
}

// confirmReviewed refuses the merge when the live base or head is not the one
// the personas read, so a review never vouches for another revision.
func (g gatedMerge) confirmReviewed(prNum int, live liveBaseSnapshot) error {
	if g.reviewed == nil {
		return nil // no persona is required
	}
	read, ok := g.reviewed[prNum]
	if !ok {
		return fmt.Errorf("%w: PR #%d has not been reviewed; retry", ErrPersonaGate, prNum)
	}
	if read == live {
		return nil
	}
	return fmt.Errorf("%w: PR #%d changed after the review (reviewed %s onto %s@%s, now %s onto %s@%s); retry",
		ErrPersonaGate, prNum, read.HeadOID, read.Branch, read.OID, live.HeadOID, live.Branch, live.OID)
}

// personaRevision resolves the exact base and head to review, and refuses when
// the pull request is no longer the one the earlier gates checked.
func personaRevision(ctx context.Context, prNum int, repo, gatedBase, gatedHead string) (liveBaseSnapshot, error) {
	at, err := fetchLiveBaseSnapshot(ctx, prNum, repo)
	if err != nil {
		return liveBaseSnapshot{}, fmt.Errorf("resolving the base and head to review: %w", err)
	}
	if at.Branch != gatedBase || at.HeadOID != gatedHead {
		return liveBaseSnapshot{}, fmt.Errorf("PR #%d changed before the review (gated %s into %s, now %s into %s); retry",
			prNum, gatedHead, gatedBase, at.HeadOID, at.Branch)
	}
	return at, nil
}

// compareDiff reads the diff between two commits. gh pr diff would follow
// whatever the pull request points at by then.
func compareDiff(ctx context.Context, repo string, at liveBaseSnapshot) ([]byte, error) {
	repoPath, err := escapedRepoPath(repo)
	if err != nil {
		return nil, err
	}
	return runCommand(exec.CommandContext(ctx, "gh", "api", "-H", "Accept: application/vnd.github.diff",
		fmt.Sprintf("repos/%s/compare/%s...%s", repoPath, url.PathEscape(at.OID), url.PathEscape(at.HeadOID))))
}

// checkRequiredPersonas returns no error only when every listed persona has
// reviewed the diff between the given base and head and found nothing that must
// be fixed. A review that could not run, for want of a sign-in or because it
// broke, blocks: nothing after this gate would catch an unreviewed change. It
// also reports whether it asked for a review that was not on record.
func checkRequiredPersonas(ctx context.Context, prNum int, repo string, ids []string, at liveBaseSnapshot, now time.Time) (asked bool, err error) {
	diff, err := compareDiff(ctx, repo, at)
	if err != nil {
		return asked, fmt.Errorf("reading the diff to review: %w", err)
	}
	if strings.TrimSpace(string(diff)) == "" {
		return asked, errors.New("the pull request has an empty diff, so there is nothing to review")
	}
	// Before any recorded review counts, so a backend setting that names
	// something unusable is reported and never hidden by an old pass.
	review, err := newMergeReviewer()
	if err != nil {
		return asked, fmt.Errorf("%w: %w", errPersonaReviewIncomplete, err)
	}
	var blocked []string
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return asked, err
		}
		persona, err := reviewpersona.Lookup(id)
		if err != nil {
			return asked, err
		}
		digest := personaReviewDigest(repo, persona, diff)
		result, done := findPersonaReview(digest, persona.ID)
		if !done {
			asked = true
			result, err = runPersonaReview(ctx, review, persona, prNum, string(diff))
			if err != nil {
				return asked, err
			}
			if err := recordPersonaReview(personaReviewRecord{
				Timestamp: now.UTC().Format(time.RFC3339), Repo: repo, PR: prNum, Digest: digest, Review: result,
			}); err != nil {
				return asked, fmt.Errorf("%w: %w", errPersonaReviewIncomplete, err)
			}
		}
		blocked = append(blocked, mustFix(persona, result)...)
	}
	if len(blocked) == 0 {
		return asked, nil
	}
	return asked, fmt.Errorf("a required persona found problems that must be fixed first:\n  - %s\n"+
		"Fix them and push. If a finding is wrong, correct that persona's focus in pkg/reviewpersona/personas.yaml, "+
		"which asks for a new review, or have a human merge", strings.Join(blocked, "\n  - "))
}

func runPersonaReview(ctx context.Context, review personaReviewer, p reviewpersona.Persona, prNum int, diff string) (reviewpersona.Review, error) {
	fmt.Fprintf(os.Stderr, "safe-merge: asking the %s persona to review the diff…\n", p.ID)
	reviewCtx, cancel := context.WithTimeout(ctx, personaMergeReviewTimeout)
	defer cancel()
	result, err := review(reviewCtx, p, fmt.Sprintf("the diff of pull request #%d", prNum), diff)
	if err != nil && ctx.Err() != nil {
		// The caller gave up; the review itself didn't break.
		return result, ctx.Err()
	}
	if errors.Is(err, reviewpersona.ErrNoCredentials) {
		return result, fmt.Errorf("%w: no review backend is signed in for %s: %w", errPersonaReviewIncomplete, p.ID, err)
	}
	if err != nil {
		return result, fmt.Errorf("%w: %s broke off: %w", errPersonaReviewIncomplete, p.ID, err)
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

func personaReviewDigest(repo string, p reviewpersona.Persona, diff []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q\n", repo, p.ID, reviewpersona.Instructions(p, personaReviewPhase))
	h.Write(diff)
	return hex.EncodeToString(h.Sum(nil))
}

// findPersonaReview returns the newest usable review with this digest. An
// unreadable log, or a record that isn't a complete review by this persona,
// only costs another review. A line that can't be read may hold a later
// decision, so nothing before it counts.
func findPersonaReview(digest, personaID string) (reviewpersona.Review, bool) {
	f, err := os.Open(filepath.Join(auditLogDir(), personaReviewLog))
	if err != nil {
		return reviewpersona.Review{}, false
	}
	defer func() { _ = f.Close() }()
	var found personaReviewRecord
	ok := false
	lines := bufio.NewReader(f)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return reviewpersona.Review{}, false
		}
		if len(line) > 0 {
			var record personaReviewRecord
			if json.Unmarshal(line, &record) != nil {
				ok = false
			} else if record.Digest == digest {
				found, ok = record, record.Review.Persona == personaID && record.Review.Validate() == nil
			}
		}
		if err != nil {
			return found.Review, ok
		}
	}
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
	f, err := os.OpenFile(filepath.Join(dir, personaReviewLog), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("recording the persona review: %w", err)
	}
	// Keep a crash-truncated tail separate from the new JSON record.
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("checking persona log: %w", err)
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
			_ = f.Close()
			return fmt.Errorf("reading persona log tail: %w", err)
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, writeErr := f.Write(append(line, '\n'))
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("recording the persona review: %w", err)
	}
	return nil
}
