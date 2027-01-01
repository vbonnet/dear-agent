package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
)

// Exercise the flag and both independent review gates with the REST and
// GraphQL shapes GitHub serves. Only the final merge is a recording sink.
func TestRequireReviewsCodexEvidence(t *testing.T) {
	const stub = `{"commit_sha":null,"has_any_findings":null,"has_unresolved_findings":null,"status":null}`
	summary := func(security string) string {
		return fmt.Sprintf(`<!-- codex-pull-request-review-summary -->
<!-- codex-review-state:v1 {"code_review":{"commit_sha":%q,"has_any_findings":false,"has_unresolved_findings":false,"status":"completed"},"security_review":%s} -->`, reviewedSHA, security)
	}
	security := func(sha, status, findings, unresolved string) string {
		return summary(fmt.Sprintf(`{"commit_sha":%q,"status":%q,"has_any_findings":%s,"has_unresolved_findings":%s}`, sha, status, findings, unresolved))
	}
	clean := summary(stub)
	const (
		hold  = "merge_held_reviews"
		block = "merge_blocked_findings"
	)
	for _, tc := range []struct {
		name, summary, finding string
		receiptMinute          int // -1: no receipt, 0: before the finding, 3: afterwards
		answered               bool
		want                   string
	}{
		{"clean status with inactive placeholder", clean, "", -1, false, ""},
		{"security status missing", summary(strings.Replace(stub, `,"status":null`, "", 1)), "", 3, false, hold},
		{"security commit missing", summary(strings.Replace(stub, `"commit_sha":null,`, "", 1)), "", 3, false, hold},
		{"clean status with null security review", summary("null"), "", -1, false, ""},
		{"same head finding then edited status", clean, reviewedSHA, 0, true, hold},
		{"new commit reviewed after earlier findings", clean, changedSHA, -1, true, ""},
		{"fresh receipt still faces open finding", clean, reviewedSHA, 3, false, block},
		{"fresh receipt after reply and resolution", clean, reviewedSHA, 3, true, ""},
		{"security review finished", security(reviewedSHA, "completed", "false", "false"), "", -1, false, ""},
		{"security review running", security(reviewedSHA, "in_progress", "null", "null"), "", 3, false, hold},
		{"security review findings", security(reviewedSHA, "completed", "true", "false"), "", 3, false, hold},
		{"security review unresolved", security(reviewedSHA, "completed", "false", "true"), "", 3, false, hold},
		{"security review unknown", security(reviewedSHA, "completed", "false", "null"), "", 3, false, hold},
		{"security review on another commit", security(changedSHA, "completed", "false", "false"), "", 3, false, hold},
		{"unrecognized security review", summary(`{"pending":true}`), "", 3, false, hold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveCodexEvidence(t, tc.summary, tc.finding, tc.receiptMinute, tc.answered)
			t.Setenv("DEAR_AGENT_STATE_DIR", t.TempDir())
			var opts options
			if err := newMergeLoopFlagSet("tick", &opts).Parse([]string{"--require-reviews", "--dry-run"}); err != nil {
				t.Fatal(err)
			}
			d, err := newDriver("owner/repo", opts)
			if err != nil {
				t.Fatal(err)
			}
			merger := &recordingMerger{}
			d.Deps.Merger, d.Deps.Spawner, d.Pause = merger, nil, nil
			d.Deps.Lister = onePR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main", Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN",
				Checks: []mergeloop.Check{{Name: "ci", Required: true, Verdict: mergeloop.CheckPass}}}
			var held string
			d.Deps.Audit = func(e mergeloop.AuditEvent) {
				if e.Action == hold || e.Action == block {
					held = e.Action
				}
			}
			result, err := d.Tick(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if held != tc.want || result.MergeAttempts != len(merger.heads) {
				t.Fatalf("hold %q, want %q, attempts %d, heads %v", held, tc.want, result.MergeAttempts, merger.heads)
			}
			if tc.want == "" {
				if len(merger.heads) != 1 || merger.heads[0] != reviewedSHA {
					t.Fatalf("wanted exactly the reviewed head, got %v", merger.heads)
				}
			} else if len(merger.heads) != 0 {
				t.Fatalf("attempted while held: %v", merger.heads)
			}
		})
	}
}

func serveCodexEvidence(t *testing.T, summary, finding string, minute int, answered bool) {
	t.Helper()
	bot := map[string]string{"login": codexLogin, "type": "Bot"}
	comments := []any{map[string]any{"body": summary, "user": bot, "created_at": reviewTime, "updated_at": reviewTime.Add(2 * time.Minute)}}
	if minute >= 0 {
		comments = append(comments, map[string]any{"body": codexSays(reviewedSHA).Body, "user": bot, "created_at": reviewTime.Add(time.Duration(minute) * time.Minute)})
	}
	reviews := []any{geminiSays("owner", reviewedSHA, geminiCleanLine)}
	nodes := "[]"
	if finding != "" {
		reviews = append(reviews, map[string]any{"body": codexFinds(finding).Body, "user": bot, "state": "COMMENTED", "commit_id": finding, "submitted_at": reviewTime.Add(time.Minute)})
		reply := ""
		if answered {
			reply = `,{"author":{"login":"owner","__typename":"User"},"body":"Fixed and checked.","createdAt":"2026-12-01T09:02:00Z"}`
		}
		nodes = fmt.Sprintf(`[{"id":"thread","isResolved":%t,"comments":{"nodes":[{"author":{"login":"chatgpt-codex-connector","__typename":"Bot"},"body":"![P1 Badge](https://img.shields.io/badge/P1-orange?style=flat) Correct this.","createdAt":"2026-12-01T09:01:00Z"}%s]}}]`, answered, reply)
	}
	t.Setenv("THREADS", fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"number":7,"reviewThreads":{"nodes":%s}}}}}`, nodes))
	for name, posts := range map[string][]any{"COMMENTS": comments, "REVIEWS": reviews} {
		data, err := json.Marshal([][]any{posts[:1], posts[1:]})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, string(data))
	}
	installMergeLoopFakeGH(t, `
case "$*" in
  *repos/owner/repo/issues/7/comments*) printf '%s\n' "$COMMENTS" ;;
  *repos/owner/repo/issues/7/events*) echo '[[]]' ;;
  *repos/owner/repo/pulls/7/reviews*) printf '%s\n' "$REVIEWS" ;;
  "api graphql "*"reviewThreads"*) printf '%s\n' "$THREADS" ;;
  *) exit 2 ;;
esac`)
}
