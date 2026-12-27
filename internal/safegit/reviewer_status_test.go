package safegit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	codexBot   = "chatgpt-codex-connector[bot]"
	statusHead = "dd1108d39d26c7804d9be88ad95002cbd43b3235"
	statusOld  = "64b07871ea1147cf5b19bbc5581e7999aa6d3382"
)

// codexStatusBody reproduces the comment Codex keeps on a pull request, copied
// from a real one and cut to the part that carries state.
func codexStatusBody(sha, status, findings string) string {
	return codexSummaryHeader + "\n" +
		fmt.Sprintf(`<!-- codex-review-state:v1 {"code_review":{"commit_sha":%q,"has_any_findings":%s,"has_unresolved_findings":%s,"status":%q},"security_review":{"commit_sha":null,"has_any_findings":null,"has_unresolved_findings":null,"status":null}} -->`,
			sha, findings, findings, status) +
		"\n\n<details>\n<summary><strong>Codex Review Summary</strong>: ✅ Completed</summary>\n</details>"
}

func botComment(login, kind, body string) issueComment {
	c := issueComment{Body: body}
	c.User.Login = login
	c.User.Type = kind
	return c
}

// runReviewerGate drives checkExpectedReviewers against a fake gh serving a pull
// request at statusHead with the given reviews and comments. It reports whether
// the comments were requested, and fails them when commentsFail is set.
func runReviewerGate(t *testing.T, want ExpectedReviewer, reviews string, comments []issueComment, commentsFail bool) (asked bool, err error) {
	t.Helper()
	dir := t.TempDir()
	push := time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339)
	view := fmt.Sprintf(`{"headRefOid":%q,"commits":[{"committedDate":%q}],"reviews":%s}`, statusHead, push, reviews)

	// One comment per page, so a reader that stops at the first page fails.
	pages := make([][]issueComment, 0, len(comments))
	for _, c := range comments {
		pages = append(pages, []issueComment{c})
	}
	encoded, marshalErr := json.Marshal(pages)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	for name, content := range map[string]string{"view.json": view, "comments.json": string(encoded)} {
		if writeErr := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	serve := `cat "$REVIEWER_FIXTURES/comments.json"`
	if commentsFail {
		serve = `echo 'gh: Bad Gateway (HTTP 502)' >&2; exit 1`
	}
	t.Setenv("REVIEWER_FIXTURES", dir)
	installRequiredCheckFakeGH(t, `
case "$*" in
  "pr view 7 --repo owner/repo --json headRefOid,commits,reviews") cat "$REVIEWER_FIXTURES/view.json" ;;
  "api --paginate --slurp repos/owner/repo/issues/7/comments?per_page=100") : > "$REVIEWER_FIXTURES/asked"; `+serve+` ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	err = checkExpectedReviewers(7, "owner/repo", []ExpectedReviewer{want}, time.Now())
	_, statErr := os.Stat(filepath.Join(dir, "asked"))
	return statErr == nil, err
}

func TestCheckExpectedReviewersStatusComment(t *testing.T) {
	strict := ExpectedReviewer{Login: codexBot, TimeoutMinutes: 10, RequireNewerThanPush: true}
	bare := strict
	bare.Login = strings.TrimSuffix(codexBot, "[bot]")
	anyCommit := strict
	anyCommit.RequireNewerThanPush = false

	noise := botComment("vbonnet", "User", "Fixed in dd1108d.")
	oldReview := fmt.Sprintf(`[{"author":{"login":"chatgpt-codex-connector"},"state":"COMMENTED","submittedAt":%q}]`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	freshReview := fmt.Sprintf(`[{"author":{"login":"chatgpt-codex-connector"},"state":"COMMENTED","submittedAt":%q}]`,
		time.Now().UTC().Format(time.RFC3339))
	atHead := codexStatusBody(statusHead, "completed", "false")

	tests := []struct {
		name     string
		want     ExpectedReviewer
		reviews  string
		comments []issueComment
		// wantErr is empty when the gate must pass.
		wantErr string
	}{
		{"finished review of the head commit passes", strict, `[]`,
			[]issueComment{noise, botComment(codexBot, "Bot", atHead)}, ""},
		{"a login configured without the bot suffix matches", bare, `[]`,
			[]issueComment{botComment(codexBot, "Bot", atHead)}, ""},
		{"a clean re-review overrides an older review with findings", strict, oldReview,
			[]issueComment{botComment(codexBot, "Bot", atHead)}, ""},
		{"findings are left to the review-thread gate", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusHead, "completed", "true"))}, ""},
		{"unreported findings still count as reviewed", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusHead, "completed", "null"))}, ""},
		{"an older commit is enough when freshness is not required", anyCommit, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusOld, "completed", "false"))}, ""},

		{"a review of an older commit does not pass", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusOld, "completed", "false"))}, "NEVER_ARRIVED"},
		{"an unfinished review does not pass", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusHead, "in_progress", "null"))}, "NEVER_ARRIVED"},
		{"an unfinished review does not pass without freshness either", anyCommit, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexStatusBody(statusHead, "in_progress", "null"))}, "NEVER_ARRIVED"},
		{"no comment does not pass", strict, `[]`, []issueComment{noise}, "NEVER_ARRIVED"},
		{"an older review keeps its own message", strict, oldReview, []issueComment{noise}, "STALE"},
		{"a person cannot post the status", strict, `[]`,
			[]issueComment{botComment("vbonnet", "User", atHead)}, "NEVER_ARRIVED"},
		{"a person whose login matches the trimmed bot name cannot either", strict, `[]`,
			[]issueComment{botComment("chatgpt-codex-connector", "User", atHead)}, "NEVER_ARRIVED"},
		{"another bot cannot post it", strict, `[]`,
			[]issueComment{botComment("github-actions[bot]", "Bot", atHead)}, "NEVER_ARRIVED"},
		{"a marker the bot only quotes does not count", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", "You asked me to repeat this:\n"+atHead)}, "NEVER_ARRIVED"},
		{"two statuses are refused", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", atHead), botComment(codexBot, "Bot", atHead)}, "more than one review status"},
		{"a second status that is malformed is refused, not skipped", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", atHead), botComment(codexBot, "Bot", codexSummaryHeader+"\nno marker")}, "more than one review status"},
		{"a second marker in the same comment is refused", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", atHead+"\n"+strings.TrimPrefix(codexStatusBody(statusHead, "in_progress", "null"), codexSummaryHeader+"\n"))}, "2 state markers"},
		{"a marker quoted under the header does not count", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", strings.Replace(atHead, "\n<!-- codex-review-state", "\n> <!-- codex-review-state", 1))}, "no state marker on its second line"},
		{"a marker in a code block does not count", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", strings.Replace(atHead, "\n<!-- codex-review-state", "\n```\n<!-- codex-review-state", 1))}, "no state marker on its second line"},
		{"text after the marker on its line does not count", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", strings.Replace(atHead, "}} -->", "}} --> for example", 1))}, "no state marker on its second line"},
		{"a malformed status is refused", strict, `[]`,
			[]issueComment{botComment(codexBot, "Bot", codexSummaryHeader+"\n<!-- codex-review-state:v1 {\"code_review\":[]} -->")}, "parsing the state marker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runReviewerGate(t, tt.want, tt.reviews, tt.comments, false)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("gate blocked: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("gate passed, want an error containing %q", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}

	t.Run("unreadable comments block", func(t *testing.T) {
		_, err := runReviewerGate(t, strict, `[]`, nil, true)
		if err == nil || !strings.Contains(err.Error(), "reading pull request comments") {
			t.Fatalf("error = %v, want the failed read", err)
		}
	})
	t.Run("a fresh review needs no comments", func(t *testing.T) {
		asked, err := runReviewerGate(t, strict, freshReview, nil, true)
		if err != nil || asked {
			t.Fatalf("asked for comments = %v, error = %v; want neither", asked, err)
		}
	})
}
