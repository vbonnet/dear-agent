package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
)

const (
	callCloudThreads  = "api repos/owner/repo/pulls/42/ccr/review_threads"
	callCloudComments = "api --paginate --slurp repos/owner/repo/pulls/42/comments?per_page=100"
	callCloudResolve  = "api -X POST repos/owner/repo/pulls/42/ccr/comments/1/resolve"
)

// cloudCommentJSON is one review comment, posted and last updated at the given
// minutes of one hour. The first comment opens the thread.
func cloudCommentJSON(t *testing.T, id int, login, kind, body string, created, updated int) string {
	t.Helper()
	comment := map[string]any{
		"id": id, "body": body, "user": map[string]string{"login": login, "type": kind},
		"created_at": fmt.Sprintf("2026-06-15T10:%02d:00Z", created),
		"updated_at": fmt.Sprintf("2026-06-15T10:%02d:00Z", updated),
	}
	if id > 1 {
		comment["in_reply_to_id"] = 1
	}
	out, err := json.Marshal(comment)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func cloudThreadReplies(resolved bool, ids string, comments ...string) map[string]string {
	return map[string]string{
		callCloudThreads:  fmt.Sprintf(`[{"resolved":%t,"outdated":false,"path":"a.go","comment_ids":[%s]}]`, resolved, ids),
		callCloudComments: "[[" + strings.Join(comments, ",") + "]]",
		callCloudResolve:  `{}`,
	}
}

// MLC-25: threads read over the session's routes get the verdicts of MLC-05 and
// MLC-17, and what cannot be read never clears one.
func TestCloudThreadVerdicts(t *testing.T) {
	codex := func(body string, updated int) string {
		return cloudCommentJSON(t, 1, "chatgpt-codex-connector[bot]", "Bot", body, 0, updated)
	}
	person := func(at int) string { return cloudCommentJSON(t, 2, "owner", "User", "Fixed.", at, at) }
	for _, tc := range []struct {
		name            string
		replies         map[string]string
		resolved        int // resolved or, in a dry run, resolvable
		withheld, block int
	}{
		{"advisory", cloudThreadReplies(false, "1", codex(tstCodexP3, 0)), 1, 0, 0},
		{"finding", cloudThreadReplies(false, "1", codex(tstCodexP1, 0)), 0, 1, 1},
		{"resolved finding nobody answered", cloudThreadReplies(true, "1", codex(tstCodexP1, 0)), 0, 0, 1},
		{"finding a person answered", cloudThreadReplies(true, "1,2", codex(tstCodexP1, 0), person(5)), 0, 0, 0},
		{"finding edited after the answer", cloudThreadReplies(true, "1,2", codex(tstCodexP1, 9), person(5)), 0, 0, 1},
		{"finding answered by another bot", cloudThreadReplies(true, "1,2", codex(tstCodexP1, 0),
			cloudCommentJSON(t, 2, "helper[bot]", "Bot", "Fixed.", 5, 5)), 0, 0, 1},
		{"finding answered by a deleted account", cloudThreadReplies(true, "1,2", codex(tstCodexP1, 0),
			cloudCommentJSON(t, 2, "ghost", "User", "Fixed.", 5, 5)), 0, 0, 1},
		{"advisory with a person in it", cloudThreadReplies(false, "1,2", codex(tstCodexP3, 0), person(5)), 0, 0, 0},
		{"advisory with a reply the list leaves out", cloudThreadReplies(false, "1", codex(tstCodexP3, 0), person(5)), 0, 0, 0},
		{"resolved with a reply the comments leave out", cloudThreadReplies(true, "1,2", codex(tstCodexP3, 0)), 0, 0, 1},
		{"none", map[string]string{callCloudThreads: `[]`, callCloudComments: `[[]]`}, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MERGELOOP_AUDIT_DIR", t.TempDir())
			calls := installCloudGH(t, tc.replies)
			for _, dryRun := range []bool{true, false} {
				r := &ghThreadResolver{dryRun: dryRun}
				got, err := r.ResolveBotThreads(context.Background(), "owner/repo", 42)
				if err != nil || got != (mergeloop.ThreadResolution{Resolved: tc.resolved, Withheld: tc.withheld}) {
					t.Errorf("dry run %t: ResolveBotThreads() = %+v, %v, want %d resolved, %d withheld", dryRun, got, err, tc.resolved, tc.withheld)
				}
				want := 0
				if !dryRun {
					want = tc.resolved
				}
				if n := strings.Count(calls(), "-X POST"); n != want {
					t.Errorf("dry run %t: %d changes requested, want %d", dryRun, n, want)
				}
			}
			findings, err := (&ghThreadResolver{}).BlockingFindings(context.Background(), "owner/repo", 42)
			if err != nil || len(findings) != tc.block {
				t.Errorf("BlockingFindings() = %+v, %v, want %d", findings, err, tc.block)
			}
			if strings.Contains(calls(), "graphql") {
				t.Errorf("GraphQL was asked: %s", calls())
			}
		})
	}
}

// MLC-18: a gate that cannot be read is an error, never an absence of findings.
func TestCloudThreadsRefuseMissingData(t *testing.T) {
	comment := cloudCommentJSON(t, 1, "chatgpt-codex-connector[bot]", "Bot", tstCodexP3, 0, 0)
	whole := func() map[string]string { return cloudThreadReplies(false, "1", comment) }
	drop := func(old, new string) func(map[string]string) {
		return func(r map[string]string) {
			if !strings.Contains(r[callCloudComments], old) {
				panic(old + " is not in the comment")
			}
			r[callCloudComments] = strings.Replace(r[callCloudComments], old, new, 1)
		}
	}
	for name, change := range map[string]func(map[string]string){
		"threads refused":  func(r map[string]string) { delete(r, callCloudThreads) },
		"comments refused": func(r map[string]string) { delete(r, callCloudComments) },
		"no thread list":   func(r map[string]string) { r[callCloudThreads] = `null` },
		"no text":          drop(`"body"`, `"other"`),
		"no creation time": drop(`"created_at"`, `"other"`),
		"no update time":   drop(`"updated_at"`, `"other"`),
	} {
		t.Run(name, func(t *testing.T) {
			replies := whole()
			change(replies)
			calls := installCloudGH(t, replies)
			r := &ghThreadResolver{}
			if got, err := r.ResolveBotThreads(context.Background(), "owner/repo", 42); err == nil {
				t.Errorf("ResolveBotThreads() = %+v, want an error", got)
			}
			if got, err := r.BlockingFindings(context.Background(), "owner/repo", 42); err == nil {
				t.Errorf("BlockingFindings() = %+v, want an error", got)
			}
			if strings.Contains(calls(), "-X POST") {
				t.Errorf("a thread was resolved: %s", calls())
			}
		})
	}
}

// The listing is a snapshot: what happens before the resolution decides.
func TestCloudResolveReadsAgain(t *testing.T) {
	advisory := cloudCommentJSON(t, 1, "chatgpt-codex-connector[bot]", "Bot", tstCodexP3, 0, 0)
	for _, tc := range []struct {
		name     string
		later    map[string]string
		withheld int
		wantErr  bool
	}{
		{"a person joined", cloudThreadReplies(false, "1,2", advisory, cloudCommentJSON(t, 2, "owner", "User", "Wait.", 5, 5)), 0, false},
		{"it became a finding", cloudThreadReplies(false, "1", cloudCommentJSON(t, 1, "chatgpt-codex-connector[bot]", "Bot", tstCodexP1, 0, 5)), 1, false},
		{"it is gone", map[string]string{callCloudThreads: `[]`, callCloudComments: `[[]]`}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"threads": cloudThreadReplies(false, "1", advisory)[callCloudThreads], "comments": "[[" + advisory + "]]",
				"threads-later": tc.later[callCloudThreads], "comments-later": tc.later[callCloudComments],
			} {
				if err := os.WriteFile(dir+"/"+name, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			installMergeLoopFakeGH(t, fmt.Sprintf(`cd '%s'
case "$*" in
  %q) cat threads; mv threads-later threads 2>/dev/null || true ;;
  %q) cat comments; mv comments-later comments 2>/dev/null || true ;;
  *) echo "unexpected: $*" >> refused; exit 1 ;;
esac
`, dir, callCloudThreads, callCloudComments))
			t.Setenv("CLAUDE_CODE_REMOTE", "true")
			got, err := (&ghThreadResolver{}).ResolveBotThreads(context.Background(), "owner/repo", 42)
			if (err != nil) != tc.wantErr || got.Resolved != 0 || got.Withheld != tc.withheld {
				t.Errorf("ResolveBotThreads() = %+v, %v, want %d withheld, error %t", got, err, tc.withheld, tc.wantErr)
			}
			if refused, err := os.ReadFile(dir + "/refused"); err == nil {
				t.Errorf("a change was requested: %s", refused)
			}
		})
	}
}

func TestCloudResolveReportsARefusal(t *testing.T) {
	replies := cloudThreadReplies(false, "1", cloudCommentJSON(t, 1, "chatgpt-codex-connector[bot]", "Bot", tstCodexP3, 0, 0))
	delete(replies, callCloudResolve)
	installCloudGH(t, replies)
	if got, err := (&ghThreadResolver{}).ResolveBotThreads(context.Background(), "owner/repo", 42); err == nil || got.Resolved != 0 {
		t.Errorf("ResolveBotThreads() = %+v, %v, want GitHub's refusal", got, err)
	}
	// An ID from another session's GraphQL names nothing here.
	if err := (&ghThreadResolver{}).resolveThread(context.Background(), "PRRT_kwDOabc"); err == nil {
		t.Error("a GraphQL ID was accepted")
	}
}
