package safegit

import (
	"context"
	"strings"
	"testing"
)

func TestCloudThreadRef(t *testing.T) {
	ref := CloudThreadRef{Repo: "o-1/site.github.io", PR: 7, CommentID: 5080865919}
	const id = "rest/o-1/site+github+io/7/5080865919"
	if ref.String() != id {
		t.Fatalf("String() = %q, want %q", ref.String(), id)
	}
	if got, err := ParseCloudThreadRef(id); err != nil || got != ref {
		t.Fatalf("ParseCloudThreadRef(%q) = %+v, %v, want %+v", id, got, err, ref)
	}
	for _, bad := range []string{
		"", "PRRT_kwDOabc", "o/r/7/1", "rest/o/r/7", "rest/o/r/7/1/2", "rest/o/r/0/1", "rest/o/r/7/-1",
		"rest/o/r/7/01", "rest/o/r/+7/1", "rest/o//7/1", "rest/o/+/7/1", "rest/o/++/7/1", "rest/o/r.x/7/1",
		"rest/o/r?x/7/1", "rest/o/r;x/7/1",
	} {
		if got, err := ParseCloudThreadRef(bad); err == nil {
			t.Errorf("ParseCloudThreadRef(%q) = %+v, want it refused", bad, got)
		}
	}
}

func TestCloudReviewThreads(t *testing.T) {
	const opening = `{"id":1,"node_id":"C1","body":"fix","updated_at":"2026-01-01T00:00:00Z","user":{"login":"bot[bot]","type":"Bot"}}`
	const reply = `{"id":2,"node_id":"C2","body":"done","created_at":"2026-01-01T00:59:00Z","updated_at":"2026-01-01T01:00:00Z","in_reply_to_id":1,"user":{"login":"me","type":"User"}}`
	const later = `{"id":3,"node_id":"C3","body":"no","updated_at":"2026-01-01T02:00:00Z","in_reply_to_id":1,"user":{"login":"ghost","type":"User"}}`
	thread := func(ids string) string {
		return `{"resolved":false,"outdated":true,"path":"a.go","comment_ids":[` + ids + `]}`
	}

	const unnamed = `{"id":4,"node_id":"C4","body":"no","updated_at":"2026-01-01T03:00:00Z","in_reply_to_id":1,"user":null}`

	tests := []struct {
		name, threads, comments string
		gap, err                string
	}{
		{"whole", thread("1,2,3"), opening + "," + reply + "," + later, "", ""},
		{"opening comment deleted", thread("2,3"), reply + "," + later, "", ""},
		{"reply only among the comments", thread("1,2"), opening + "," + reply + "," + later, "lists 2 comments", ""},
		{"reply only in the thread", thread("1,2,3"), opening + "," + reply, "comment 3 is not among", ""},
		{"out of order", thread("1,3,2"), opening + "," + reply + "," + later, "comment 2 is listed out of order", ""},
		{"comment of another thread", thread("1,4") + "," + thread("5"), opening + `,{"id":4,"in_reply_to_id":5},{"id":5}`, "comment 4 answers another thread", ""},
		{"no opening comment", thread("1"), reply, "", "comment 1 opens a thread but is not among"},
		{"thread left out", thread("1"), opening + `,{"id":9,"in_reply_to_id":8}`, "", "comment 9 is in a thread the list leaves out"},
		{"opening comment left out of its thread", thread("2"), opening + "," + reply, "", "comment 1 opens a thread whose list leaves it out"},
		{"comment without a number", thread("0"), `{"body":"fix"}`, "", "a review comment has no number"},
		{"no text and a gap", thread("1"), `{"id":1,"body":null},` + reply, "lists 1 comments", ""},
		{"thread listed twice", thread("1") + "," + thread("1"), opening, "", "comment 1 is in two threads"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cloudGH(t, map[string]string{callThreads: "[" + tc.threads + "]", callComments: "[[" + tc.comments + "]]"})
			threads, err := CloudReviewThreads(context.Background(), readForGate, "o/r", 7)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if gap := threads[0].Gap; (gap == "") != (tc.gap == "") || !strings.Contains(gap, tc.gap) {
				t.Fatalf("gap = %q, want %q", gap, tc.gap)
			}
		})
	}

	cloudGH(t, map[string]string{callThreads: "[" + thread("1,2,3,4") + "]", callComments: "[[" + opening + "],[" + reply + "," + later + "," + unnamed + "]]"})
	threads, err := CloudReviewThreads(context.Background(), readForGate, "o/r", 7)
	if err != nil || len(threads) != 1 || len(threads[0].Comments) != 4 {
		t.Fatalf("threads = %+v, err = %v, want one with four comments", threads, err)
	}
	got := threads[0]
	if got.Ref.String() != "rest/o/r/7/1" || got.IsResolved || !got.IsOutdated || got.Path != "a.go" {
		t.Errorf("thread = %+v, want what the route says", got)
	}
	if c := got.Comments; c[0].Author != "bot" || c[1].Author != "me" || c[2].Author != "" || c[3].Author != "" {
		t.Errorf("authors = %q, %q, %q, %q, want a name only for the first two", c[0].Author, c[1].Author, c[2].Author, c[3].Author)
	}
	if c := got.Comments; c[0].AuthorType != "Bot" || c[1].AuthorType != "User" || c[2].AuthorType != "" || c[3].AuthorType != "" {
		t.Errorf("author types = %q, %q, %q, %q, want one only where there is a name", c[0].AuthorType, c[1].AuthorType, c[2].AuthorType, c[3].AuthorType)
	}
	if c := got.Comments[1]; c.CreatedAt != "2026-01-01T00:59:00Z" || c.NodeID != "C2" || c.Body == nil || *c.Body != "done" || c.UpdatedAt != "2026-01-01T01:00:00Z" {
		t.Errorf("comment = %+v, want the reply as GitHub has it", c)
	}
}

func TestCloudReviewThreadsRefusesMissingData(t *testing.T) {
	const thread, comment = `[{"resolved":true,"path":"a.go","comment_ids":[1]}]`, `[[{"id":1,"body":"fix"}]]`
	for _, tc := range [][2]string{
		{"null", comment}, {"{}", comment}, {"[null]", comment}, {`[{"resolved":true}]`, comment},
		{`[{"comment_ids":[1]}]`, comment}, {thread, "null"}, {thread, "[]"}, {thread, "[null]"}, {thread, "[[null]]"},
	} {
		cloudGH(t, map[string]string{callThreads: tc[0], callComments: tc[1]})
		if threads, err := CloudReviewThreads(context.Background(), readForGate, "o/r", 7); err == nil {
			t.Errorf("threads %s with comments %s read as %+v, want an error", tc[0], tc[1], threads)
		}
	}
	cloudGH(t, map[string]string{callThreads: "[]", callComments: "[[]]"})
	if threads, err := CloudReviewThreads(context.Background(), readForGate, "o/r", 7); err != nil || len(threads) != 0 {
		t.Errorf("threads = %+v, err = %v, want none", threads, err)
	}
}
