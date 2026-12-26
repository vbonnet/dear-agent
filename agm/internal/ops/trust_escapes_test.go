package ops

import (
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestRepoSlugFromRemote(t *testing.T) {
	tests := map[string]string{
		"https://github.com/vbonnet/dear-agent":       "vbonnet/dear-agent",
		"https://github.com/vbonnet/dear-agent.git\n": "vbonnet/dear-agent",
		"git@github.com:vbonnet/dear-agent.git":       "vbonnet/dear-agent",
		"https://gitlab.com/vbonnet/dear-agent":       "",
		"":                                            "",
	}
	for in, want := range tests {
		if got := RepoSlugFromRemote(in); got != want {
			t.Errorf("RepoSlugFromRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseEscapeMarkers(t *testing.T) {
	text := "Introduced by #12.\n\n<!-- ci-escape: pr=12 sha=abc123 class=gating-gap -->\n" +
		"noise <!-- ci-escape: pr=0 sha=abc class=unknown --> " +
		"<!-- ci-escape: pr=34 sha=DEF456 class=merge-skew -->"
	refs := ParseEscapeMarkers(text, "issue-url")
	if len(refs) != 2 {
		t.Fatalf("got %d refs, want 2 (pr=0 is ignored): %+v", len(refs), refs)
	}
	if refs[0] != (EscapeRef{PRNumber: 12, MainSHA: "abc123", Class: "gating-gap", Source: "issue-url"}) {
		t.Errorf("refs[0] = %+v", refs[0])
	}
	if refs[1].PRNumber != 34 || refs[1].Class != "merge-skew" {
		t.Errorf("refs[1] = %+v", refs[1])
	}
	if got := ParseEscapeMarkers("no markers here", ""); len(got) != 0 {
		t.Errorf("plain text produced refs: %+v", got)
	}
}

func TestTrustRecordEscapes(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"

	author := &manifest.Manifest{Name: "author", Harness: "claude-code", Model: "model-a"}
	fixer := &manifest.Manifest{Name: "mergeloop-fixer", Harness: "codex-cli", Model: "model-b"}
	if err := recordTrustEventWithPR(author, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, "commits: 3"); err != nil {
		t.Fatal(err)
	}
	// A later session on the same pull request must not inherit the escape.
	if err := recordTrustEventWithPR(fixer, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, "commits: 1"); err != nil {
		t.Fatal(err)
	}
	// Same number in another repository is a different pull request.
	if err := recordTrustEventWithPR(&manifest.Manifest{Name: "elsewhere"}, TrustPullRequest{Repo: "other/repo", Number: 7}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}

	req := &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{
		{PRNumber: 42, MainSHA: "aaa111", Class: "gating-gap"},
		{PRNumber: 7, MainSHA: "bbb222", Class: "merge-skew"},
	}}

	dry := *req
	dry.DryRun = true
	res, err := TrustRecordEscapes(nil, &dry)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if len(res.Recorded) != 1 || res.Recorded[0].SessionName != "author" {
		t.Fatalf("dry run recorded = %+v, want one escape for author", res.Recorded)
	}
	if events, _ := readTrustEvents("author"); len(events) != 1 {
		t.Fatalf("dry run wrote events: %+v", events)
	}

	res, err = TrustRecordEscapes(nil, req)
	if err != nil {
		t.Fatalf("TrustRecordEscapes: %v", err)
	}
	if len(res.Recorded) != 1 || res.Recorded[0].SessionName != "author" {
		t.Fatalf("recorded = %+v", res.Recorded)
	}
	if len(res.Unmatched) != 1 || res.Unmatched[0] != 7 {
		t.Errorf("unmatched = %v, want [7]", res.Unmatched)
	}

	events, _ := readTrustEvents("author")
	last := events[len(events)-1]
	if last.EventType != TrustEventEscapedFailure || last.PRNumber != 42 || last.Repo != repo || last.Harness != "claude-code" || last.Model != "model-a" {
		t.Errorf("escape event = %+v", last)
	}
	if fixerEvents, _ := readTrustEvents("mergeloop-fixer"); len(fixerEvents) != 1 {
		t.Errorf("fixer got the escape: %+v", fixerEvents)
	}

	// Escapes carry no score impact.
	score, err := TrustScore(nil, &TrustScoreRequest{SessionName: "author"})
	if err != nil {
		t.Fatal(err)
	}
	if score.Score != 55 {
		t.Errorf("score = %d, want 55 (base 50 + one success; escape is 0)", score.Score)
	}

	// Running again records nothing new.
	res, err = TrustRecordEscapes(nil, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 0 || res.AlreadyRecorded != 1 {
		t.Errorf("second run = %+v, want nothing new and one already recorded", res)
	}
}

func TestTrustRecordEscapes_RequiresRepo(t *testing.T) {
	setupTrustDir(t)
	if _, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{}); err == nil {
		t.Fatal("expected an error without a repository")
	}
}
