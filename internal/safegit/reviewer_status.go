package safegit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// Some review bots post a GitHub review only when they have something to say.
// Codex is one: when it finds nothing, the only record that it looked at all is
// a status comment it keeps up to date on the pull request. That comment names
// the exact commit it reviewed, so it is better evidence than a review's
// timestamp, and without it a clean pull request could never pass the
// expected-reviewer gate.

// codexSummaryHeader is how Codex's own status comment begins. Requiring it at
// the very start keeps a comment in which Codex merely quotes a status, for
// example when it answers a question, from counting as one.
const codexSummaryHeader = "<!-- codex-pull-request-review-summary -->"

// codexStatusComment matches the only layout Codex writes: the state marker
// alone on the line after the header. A marker anywhere else, such as in a
// quote or a code block further down, is text about a status and not one.
var codexStatusComment = regexp.MustCompile(`^` + regexp.QuoteMeta(codexSummaryHeader) + `\r?\n<!-- codex-review-state:v1 (\{.*\}) -->\r?(?:\n|$)`)

// codexStateName appears once in a genuine status comment, inside its marker.
const codexStateName = "codex-review-state:"

// reviewStatus is what a reviewer's status comment says about its latest review.
type reviewStatus struct {
	// Commit is the full SHA of the commit the review covers.
	Commit string
	// Completed reports whether that review finished.
	Completed bool
}

// covers reports whether the status shows a finished review that satisfies want
// for a pull request whose head is headSHA.
func (s *reviewStatus) covers(want ExpectedReviewer, headSHA string) bool {
	if s == nil || !s.Completed || s.Commit == "" || headSHA == "" {
		return false
	}
	return s.Commit == headSHA || !want.RequireNewerThanPush
}

// issueComment is the subset of GitHub's issue comment that identifies who
// posted a status. Type separates the bot from a person whose login happens to
// match the reviewer's once "[bot]" is trimmed.
type issueComment struct {
	Body string `json:"body"`
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

// fetchIssueComments returns every comment on the pull request's conversation.
func fetchIssueComments(prNum int, repo string) ([]issueComment, error) {
	out, err := runCommand(exec.Command("gh", "api", "--paginate", "--slurp",
		fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repo, prNum),
	))
	if err != nil {
		return nil, fmt.Errorf("reading pull request comments: %w", err)
	}
	var pages [][]issueComment
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("parsing pull request comments: %w", err)
	}
	var comments []issueComment
	for _, page := range pages {
		comments = append(comments, page...)
	}
	return comments, nil
}

// findReviewStatus returns the review status published by login, or nil when it
// has published none. A comment that claims to be the status but isn't exactly
// one well-formed status is an error rather than a status to skip, and so is a
// second one: a reviewer keeps a single one up to date, so anything else means
// that something else wrote it or that its format changed.
//
// The status also carries a has_unresolved_findings flag, which is deliberately
// not read. It is a snapshot from the end of the review and does not change when
// the threads are resolved, so gating on it would strand a pull request whose
// findings were all dealt with. The review-thread gate reads the threads.
func findReviewStatus(comments []issueComment, login string) (*reviewStatus, error) {
	var found *reviewStatus
	for _, c := range comments {
		if c.User.Type != "Bot" || !sameReviewer(c.User.Login, login) || !strings.HasPrefix(c.Body, codexSummaryHeader) {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s has more than one review status comment, so none can be trusted", login)
		}
		status, err := parseReviewStatus(c.Body)
		if err != nil {
			return nil, fmt.Errorf("reading the review status from %s: %w", login, err)
		}
		found = status
	}
	return found, nil
}

// parseReviewStatus reads the one status that a status comment must hold.
func parseReviewStatus(body string) (*reviewStatus, error) {
	m := codexStatusComment.FindStringSubmatch(body)
	if m == nil {
		return nil, errors.New("the comment has no state marker on its second line")
	}
	if n := strings.Count(body, codexStateName); n != 1 {
		return nil, fmt.Errorf("the comment has %d state markers, want 1", n)
	}
	var state struct {
		CodeReview struct {
			CommitSHA string `json:"commit_sha"`
			Status    string `json:"status"`
		} `json:"code_review"`
	}
	if err := json.Unmarshal([]byte(m[1]), &state); err != nil {
		return nil, fmt.Errorf("parsing the state marker: %w", err)
	}
	return &reviewStatus{
		Commit:    state.CodeReview.CommitSHA,
		Completed: state.CodeReview.Status == "completed",
	}, nil
}
