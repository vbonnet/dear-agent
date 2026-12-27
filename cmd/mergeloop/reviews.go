package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
)

// ghReviewGate checks the two reviews that docs/policies/autonomous-merge.ai.md
// asks for before an agent may merge.
//
// Open findings are not its business: GitHub's thread rule and the driver's
// finding gate already hold a merge for those. This gate closes the other hole,
// where commits pushed after the reviews would merge unseen.
type ghReviewGate struct{}

const codexLogin = "chatgpt-codex-connector[bot]"

var (
	// Codex names the commit it reviewed by a short SHA in a comment when it
	// found nothing. With findings it posts a review instead, and the fix is
	// new code that needs a fresh look.
	codexClean    = regexp.MustCompile(`Didn.t find any major issues`)
	codexReviewed = regexp.MustCompile("\\*\\*Reviewed commit:\\*\\* `([0-9a-f]{10,40})`")

	// Gemini's result is posted by whoever ran it, as free text. Only the
	// verdict line counts: text that merely mentions Gemini may well list
	// problems.
	geminiReviewed = regexp.MustCompile(`\AReviewed head: ([0-9a-f]{40})\s`)
	geminiVerdict  = regexp.MustCompile(`(?m)^Gemini verdict: (\w+)\s*$`)
)

type ghPost struct {
	Body  string `json:"body"`
	State string `json:"state"` // reviews only
	User  struct {
		Login string `json:"login"`
	} `json:"user"`
}

// MissingReviews implements mergeloop.ReviewGate.
func (ghReviewGate) MissingReviews(ctx context.Context, repo string, pr mergeloop.PR) ([]string, error) {
	if pr.FromDependabot {
		return nil, nil // ADR-030 decides these
	}
	comments, err := ghPosts(ctx, fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repo, pr.Number))
	if err != nil {
		return nil, fmt.Errorf("listing comments: %w", err)
	}
	reviews, err := ghPosts(ctx, fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", repo, pr.Number))
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}

	owner, _, _ := strings.Cut(repo, "/")
	same := sameChange{repo: repo, head: pr.HeadSHA}
	var missing []string
	for _, r := range []struct{ name, commit string }{
		{"Codex", lastCodexClean(comments)},
		{"Gemini", lastGeminiClean(reviews, owner)},
	} {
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

// lastCodexClean returns the commit of Codex's newest clean result, or "".
func lastCodexClean(comments []ghPost) string {
	commit := ""
	for _, c := range comments {
		if c.User.Login != codexLogin || !codexClean.MatchString(c.Body) {
			continue
		}
		if m := codexReviewed.FindStringSubmatch(c.Body); m != nil {
			commit = m[1]
		}
	}
	return commit
}

// lastGeminiClean returns the commit of the newest Gemini review if its verdict
// was clean, or "". A dismissed or unsubmitted review counts for nothing. Only the repository owner's account or the repository's own
// workflow can post one: anyone may review a public pull request.
func lastGeminiClean(reviews []ghPost, owner string) string {
	commit := ""
	for _, r := range reviews {
		if !strings.EqualFold(r.User.Login, owner) && r.User.Login != "github-actions[bot]" {
			continue
		}
		if r.State != "COMMENTED" && r.State != "APPROVED" {
			continue
		}
		head := geminiReviewed.FindStringSubmatch(r.Body)
		verdict := geminiVerdict.FindAllStringSubmatch(r.Body, -1)
		if head == nil || len(verdict) == 0 {
			continue
		}
		commit = ""
		if len(verdict) == 1 && verdict[0][1] == "clean" {
			commit = head[1]
		}
	}
	return commit
}

// sameChange compares a reviewed commit's change with the current head's.
type sameChange struct {
	repo, head string
	headDiff   *string
}

// as reports whether merging the head would land the change that was reviewed
// at commit. Bringing the branch up to date keeps that change and only moves
// it, so line positions are ignored and everything else counts.
func (s *sameChange) as(ctx context.Context, commit string) (bool, error) {
	if commit == "" || s.head == "" {
		return false, nil
	}
	if strings.HasPrefix(s.head, commit) {
		return true, nil
	}
	if s.headDiff == nil {
		d, err := changeOf(ctx, s.repo, s.head)
		if err != nil {
			return false, err
		}
		s.headDiff = &d
	}
	reviewed, err := changeOf(ctx, s.repo, commit)
	if err != nil {
		return false, err
	}
	return reviewed != "" && reviewed == *s.headDiff, nil
}

// changeOf returns what commit changes against the default branch, without the
// parts that differ when only the base moved.
func changeOf(ctx context.Context, repo, commit string) (string, error) {
	out, err := ghJSON(ctx, 60*time.Second, []string{
		"api", "-H", "Accept: application/vnd.github.diff",
		fmt.Sprintf("repos/%s/compare/HEAD...%s", repo, commit),
	})
	if err != nil {
		return "", err
	}
	return withoutPositions(string(out)), nil
}

func withoutPositions(diff string) string {
	var b strings.Builder
	index := ""
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "index "):
			// Blob hashes move with the base. A binary file shows nothing
			// else of its content, so there the hashes have to count.
			index = line
			continue
		case strings.HasPrefix(line, "Binary files "):
			b.WriteString(index)
		case strings.HasPrefix(line, "@@ "):
			line = "@@\n"
		}
		index = ""
		b.WriteString(line)
	}
	return b.String()
}

func ghPosts(ctx context.Context, path string) ([]ghPost, error) {
	out, err := ghJSON(ctx, 60*time.Second, []string{"api", "--paginate", "--slurp", path})
	if err != nil {
		return nil, err
	}
	var pages [][]ghPost
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	var posts []ghPost
	for _, p := range pages {
		posts = append(posts, p...)
	}
	return posts, nil
}
