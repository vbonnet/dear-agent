package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

// ghReviewGate checks the two reviews that docs/policies/autonomous-merge.ai.md
// asks for before an agent may merge.
//
// For each reviewer the newest result decides, so an older clean one never
// outlives a later finding on the same code. GitHub's thread rule and the
// driver's finding gate hold a merge while a finding is open; this gate also
// holds it once the finding is answered, until the reviewer has looked again,
// and it closes the hole where commits pushed after the reviews merge unseen.
type ghReviewGate struct{}

const (
	codexLogin    = "chatgpt-codex-connector[bot]"
	workflowLogin = "github-actions[bot]"

	stateCommented        = "COMMENTED"
	stateApproved         = "APPROVED"
	stateChangesRequested = "CHANGES_REQUESTED"
)

var (
	// Codex posts a comment when it found nothing and a review when it did.
	// Both open with this line and name the commit by a short SHA.
	codexResult  = regexp.MustCompile(`(?m)^(?:### \S+ )?Codex Review(?::|\s*$)`)
	codexReceipt = regexp.MustCompile(`\A(?:<!-- codex-review-receipt:v1 -->\r?\n\r?\n)?Codex Review: Didn['’]t find any major issues\.[^\r\n]*\r?\n\r?\n` +
		"\\*\\*Reviewed commit:\\*\\* `([0-9a-f]{10,40})`(?:\\r?\\n|$)")

	// Gemini's result is posted by whoever ran it, as free text. Only the
	// verdict line counts: text that merely mentions Gemini may well list
	// problems.
	geminiReviewed = regexp.MustCompile(`\AReviewed head: ([0-9a-f]{40})[ \t]*\r?\n`)
	geminiHeader   = regexp.MustCompile(`(?m)^[ \t]*Reviewed head:`)
	geminiVerdict  = regexp.MustCompile(`(?m)^[ \t]*Gemini verdict:.*$`)
)

type ghPost struct {
	Body        string    `json:"body"`
	State       string    `json:"state"` // reviews only
	CommitID    string    `json:"commit_id"`
	UpdatedAt   time.Time `json:"updated_at"`
	CreatedAt   time.Time `json:"created_at"`
	SubmittedAt time.Time `json:"submitted_at"` // reviews only, instead of CreatedAt
	User        struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

type ghEvent struct {
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
}

// ownerHold names what is missing after the owner requested changes.
const ownerHold = "the owner, who requested changes"

// MissingReviews implements mergeloop.ReviewGate.
func (ghReviewGate) MissingReviews(ctx context.Context, repo string, pr mergeloop.PR) ([]string, error) {
	reviews, err := ghPages[ghPost](ctx, fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", repo, pr.Number))
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}
	for _, r := range reviews {
		if r.User.Login == "" || r.State == "" {
			return nil, errors.New("review without author or state")
		}
	}
	owner, _, _ := strings.Cut(repo, "/")
	if ownerHolds(reviews, owner) {
		return []string{ownerHold}, nil
	}
	if pr.FromDependabot {
		return nil, nil // ADR-030 decides these
	}
	if pr.BaseRefName == "" {
		return nil, errors.New("the pull request was listed without the branch it merges into")
	}
	comments, err := ghPages[ghPost](ctx, fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repo, pr.Number))
	if err != nil {
		return nil, fmt.Errorf("listing comments: %w", err)
	}
	moved, err := baseMoved(ctx, repo, pr.Number)
	if err != nil {
		return nil, err
	}

	same := sameChange{repo: repo, base: pr.BaseRefName, head: pr.HeadSHA}
	var missing []string
	for _, r := range []struct {
		name string
		reviewResult
	}{
		{"Codex", newestResult(codexResults(comments, reviews, pr.HeadSHA, moved))},
		{"Gemini", newestResult(geminiResults(reviews, owner))},
	} {
		if !r.at.After(moved) {
			missing = append(missing, r.name)
			continue
		}
		covered, err := same.as(ctx, r.commit)
		if err != nil {
			return nil, fmt.Errorf("comparing the code %s reviewed with the current code: %w", r.name, err)
		}
		if !covered {
			missing = append(missing, r.name)
		}
	}
	return missing, nil
}

// reviewResult is one reviewer's answer: the commit it found clean, or "" when
// it found something or its answer can't be read.
type reviewResult struct {
	at     time.Time
	commit string
}

// newestResult returns the reviewer's newest result.
//
// GitHub's times have whole seconds, so two results can share one. They name
// a clean commit only if they agree. A result without a time could be the newest, so it
// leaves nothing to rely on.
func newestResult(results []reviewResult) reviewResult {
	var newest reviewResult
	for _, r := range results {
		switch {
		case r.at.IsZero():
			return reviewResult{}
		case r.at.After(newest.at):
			newest = r
		case r.at.Equal(newest.at):
			// A receipt abbreviates the full commit named in the summary.
			switch {
			case r.commit == "" || newest.commit == "":
				newest.commit = ""
			case strings.HasPrefix(r.commit, newest.commit):
				newest.commit = r.commit
			case !strings.HasPrefix(newest.commit, r.commit):
				newest.commit = ""
			}
		}
	}
	return newest
}

// baseMoved returns when the pull request was last pointed at another branch,
// or its branch's history was rewritten; the zero time if neither happened.
// The same head can then bring in commits that nobody was shown, and a result
// doesn't say which branch it compared with. So only a later result counts.
func baseMoved(ctx context.Context, repo string, number int) (time.Time, error) {
	events, err := ghPages[ghEvent](ctx, fmt.Sprintf("repos/%s/issues/%d/events?per_page=100", repo, number))
	if err != nil {
		return time.Time{}, fmt.Errorf("listing events: %w", err)
	}
	var moved time.Time
	for _, e := range events {
		switch e.Event {
		case "":
			return time.Time{}, errors.New("GitHub returned an event without its type")
		case "base_ref_changed", "automatic_base_change_succeeded", "base_ref_force_pushed":
			if e.CreatedAt.IsZero() {
				return time.Time{}, fmt.Errorf("GitHub gave no time for the event %s", e.Event)
			}
			if e.CreatedAt.After(moved) {
				moved = e.CreatedAt
			}
		}
	}
	return moved, nil
}

// Codex edits the status in place. An edit cannot clear a finding on the
// same commit. A separately posted clean receipt can, subject to the driver's
// independent check of the actual discussion threads. Nor does an edit show
// that Codex looked again after the base moved, so then only a receipt counts.
func codexResults(comments, reviews []ghPost, head string, moved time.Time) []reviewResult {
	results, summary, ready := codexComments(comments)
	if !ready {
		return nil
	}
	for _, r := range reviews {
		if r.User.Login != codexLogin || !submitted(r) ||
			(r.State != stateChangesRequested && !codexResult.MatchString(r.Body)) {
			continue
		}
		results = append(results, reviewResult{at: r.SubmittedAt})
		if r.CommitID == "" || r.CommitID == head || r.CommitID == summary.commit {
			summary.commit = ""
		}
	}
	if summary.commit != "" && moved.IsZero() {
		results = append(results, summary)
	}
	return results
}

func codexComments(comments []ghPost) ([]reviewResult, reviewResult, bool) {
	var results []reviewResult
	var summary reviewResult
	for _, c := range comments {
		if c.User.Login != codexLogin {
			continue
		}
		if state := safegit.ReadCodexSummary(c.Body); state != nil {
			if c.User.Type != "Bot" || !state.Ready || !summary.at.IsZero() {
				return nil, reviewResult{}, false
			}
			summary = reviewResult{at: c.CreatedAt, commit: state.CleanCommit}
			if c.UpdatedAt.After(summary.at) {
				summary.at = c.UpdatedAt
			}
			if summary.at.IsZero() {
				return nil, reviewResult{}, false
			}
			continue
		}
		if !codexResult.MatchString(c.Body) && !strings.HasPrefix(c.Body, "<!-- codex-review-receipt:") {
			continue
		}
		result := reviewResult{at: c.CreatedAt}
		if match := codexReceipt.FindStringSubmatch(c.Body); match != nil && c.User.Type == "Bot" {
			result.commit = match[1]
		}
		results = append(results, result)
	}
	return results, summary, true
}

// geminiResults reads the reviews posted for Gemini, and any request for
// changes from the repository's own workflow. Only that workflow and the
// repository owner's account may post one: anyone can review a public pull
// request.
func geminiResults(reviews []ghPost, owner string) []reviewResult {
	var results []reviewResult
	for _, r := range reviews {
		fromWorkflow := r.User.Login == workflowLogin
		if !submitted(r) || (!fromWorkflow && !strings.EqualFold(r.User.Login, owner)) {
			continue
		}
		asksForChanges := r.State == stateChangesRequested
		// Even a malformed update supersedes the previous clean result.
		verdict := geminiVerdict.FindAllString(r.Body, 2)
		if !geminiHeader.MatchString(r.Body) && len(verdict) == 0 && (!fromWorkflow || !asksForChanges) {
			continue
		}
		result := reviewResult{at: r.SubmittedAt}
		if !asksForChanges && (!fromWorkflow || r.User.Type == "Bot") &&
			len(verdict) == 1 && strings.TrimRight(verdict[0], " \t\r") == "Gemini verdict: clean" {
			result.commit = geminiCommit(r)
		}
		results = append(results, result)
	}
	return results
}

func geminiCommit(r ghPost) string {
	head := geminiReviewed.FindStringSubmatch(r.Body)
	if head == nil || len(geminiHeader.FindAllString(r.Body, 2)) != 1 {
		return ""
	}
	if r.CommitID != "" && r.CommitID != head[1] {
		return ""
	}
	return head[1]
}

// ownerHolds reports whether the owner requested changes and has not approved
// since. That is a person's decision, so no reviewer's clean result ends it,
// even one posted from the owner's account: only dismissing the request or a
// later approval does. An approval in the same second is not later.
func ownerHolds(reviews []ghPost, owner string) bool {
	var approved time.Time
	for _, r := range reviews {
		if r.State == stateApproved && strings.EqualFold(r.User.Login, owner) && r.SubmittedAt.After(approved) {
			approved = r.SubmittedAt
		}
	}
	for _, r := range reviews {
		if r.State == stateChangesRequested && strings.EqualFold(r.User.Login, owner) &&
			(r.SubmittedAt.IsZero() || !approved.After(r.SubmittedAt)) {
			return true
		}
	}
	return false
}

// submitted reports whether a review stands: not still a draft, not dismissed.
func submitted(r ghPost) bool {
	return r.State == stateCommented || r.State == stateApproved || r.State == stateChangesRequested
}

// sameChange compares a reviewed commit's change with the current head's.
type sameChange struct {
	repo, base, head string
	baseSHA          string
	headDiff         *string
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// as reports whether merging the head would land the change that was reviewed
// at commit. The diffs have to match exactly, blob hashes and line numbers
// included, so every changed file is the one that was reviewed. That holds
// after an update from the base unless the base changed one of those files too;
// the same lines could then sit in different code, and it takes a new review.
func (s *sameChange) as(ctx context.Context, commit string) (bool, error) {
	if commit == "" || s.head == "" {
		return false, nil
	}
	if strings.HasPrefix(s.head, commit) {
		return true, nil
	}
	if s.headDiff == nil {
		// A fast-forward between requests can hide a change. Compare
		// the head and both reviewed commits against one target commit.
		path := fmt.Sprintf("repos/%s/git/ref/%s", s.repo, url.PathEscape("heads/"+s.base))
		out, err := ghJSON(ctx, time.Minute, []string{"api", "--jq", `.object | select(.type == "commit") | .sha`, path})
		if err != nil {
			return false, err
		}
		s.baseSHA = strings.TrimSpace(string(out))
		if !fullCommit.MatchString(s.baseSHA) {
			return false, errors.New("invalid target branch commit")
		}
		d, err := s.changeOf(ctx, s.head)
		if err != nil {
			return false, err
		}
		s.headDiff = &d
	}
	reviewed, err := s.changeOf(ctx, commit)
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(reviewed, "diff --git ") && reviewed == *s.headDiff, nil
}

// changeOf returns what merging commit into the base would change, as a diff.
func (s *sameChange) changeOf(ctx context.Context, commit string) (string, error) {
	out, err := ghJSON(ctx, 60*time.Second, []string{
		"api", "-H", "Accept: application/vnd.github.diff",
		fmt.Sprintf("repos/%s/compare/%s...%s", s.repo, s.baseSHA, commit),
	})
	return string(out), err
}

// ghPages reads every page of a list.
func ghPages[T any](ctx context.Context, path string) ([]T, error) {
	out, err := ghJSON(ctx, 60*time.Second, []string{"api", "--paginate", "--slurp", path})
	if err != nil {
		return nil, err
	}
	var pages [][]*T
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	// --slurp wraps each response, even an empty list, in its own page.
	if len(pages) == 0 {
		return nil, fmt.Errorf("no response pages for %s", path)
	}
	var items []T
	for _, p := range pages {
		if p == nil {
			return nil, fmt.Errorf("missing response page for %s", path)
		}
		for _, item := range p {
			if item == nil {
				return nil, fmt.Errorf("missing item in %s", path)
			}
			items = append(items, *item)
		}
	}
	return items, nil
}
