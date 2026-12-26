package main

import "testing"

func TestEscapeRefsFromIssue_ReadsOnlyTheAuthor(t *testing.T) {
	issue := escapeIssue{Number: 9, HTMLURL: "https://example.invalid/9", Body: "<!-- ci-escape: pr=1 sha=aaa class=gating-gap -->"}
	issue.User.Login = "github-actions[bot]"

	own := escapeIssue{Body: "<!-- ci-escape: pr=2 sha=bbb class=merge-skew -->"}
	own.User.Login = "github-actions[bot]"
	other := escapeIssue{Body: "<!-- ci-escape: pr=3 sha=ccc class=gating-gap -->"}
	other.User.Login = "someone-else"

	refs := escapeRefsFromIssue(issue, []escapeIssue{own, other})
	if len(refs) != 2 || refs[0].PRNumber != 1 || refs[1].PRNumber != 2 {
		t.Fatalf("refs = %+v, want PRs 1 and 2 only", refs)
	}
	if refs[0].Source != issue.HTMLURL {
		t.Errorf("source = %q, want the issue URL", refs[0].Source)
	}
}
