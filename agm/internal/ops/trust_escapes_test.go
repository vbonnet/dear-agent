package ops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/lock"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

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

func TestTrustRecordEscapes_RejectsInvalidBatchBeforeWriting(t *testing.T) {
	const repo = "owner/repo"
	valid := EscapeRef{PRNumber: 42, MainSHA: "abC", Class: "gating-gap"}
	for name, invalid := range map[string]EscapeRef{
		"zero PR":           {PRNumber: 0, MainSHA: "abc", Class: "gating-gap"},
		"negative PR":       {PRNumber: -1, MainSHA: "abc", Class: "gating-gap"},
		"missing commit":    {PRNumber: 42, Class: "gating-gap"},
		"blank commit":      {PRNumber: 42, MainSHA: " ", Class: "gating-gap"},
		"partial hex match": {PRNumber: 42, MainSHA: "def-not-hex", Class: "gating-gap"},
	} {
		t.Run(name, func(t *testing.T) {
			setupTrustDir(t)
			owner := &manifest.Manifest{Name: "author"}
			if err := recordTrustEventWithPR(owner, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, ""); err != nil {
				t.Fatal(err)
			}
			for _, dry := range []bool{true, false} {
				got, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{
					Repo: repo, Escapes: []EscapeRef{valid, invalid}, DryRun: dry,
				})
				var input *OpError
				if got != nil || !errors.As(err, &input) || input.Code != ErrCodeInvalidInput {
					t.Errorf("dry run %t got %+v, %v, want invalid input", dry, got, err)
				}
			}
			if events, err := readTrustEvents(owner.Name); err != nil || len(events) != 1 || events[0].EventType != TrustEventSuccess {
				t.Errorf("invalid batch changed trust history: %+v, %v", events, err)
			}
		})
	}
}

func TestTrustRecordEscapes_FailsOnUnreadableLog(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	m := &manifest.Manifest{Name: "author"}
	if err := recordTrustEventWithPR(m, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	// The unreadable log is another session's, so the author's log stays
	// fully readable and would show any escape wrongly appended to it.
	if err := os.WriteFile(trustFilePath("broken"), []byte(strings.Repeat("x", 128*1024)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(trustFilePath("author"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{{PRNumber: 42, MainSHA: "aaa", Class: "gating-gap"}}})
	if err == nil {
		t.Fatal("expected an error when a trust log cannot be read in full")
	}
	after, err := os.ReadFile(trustFilePath("author"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("author's log changed despite the failed import:\n%s", after)
	}
}

func TestTrustRecordEscapes_RejectsDamagedEvidence(t *testing.T) {
	setupTrustDir(t)
	if err := os.MkdirAll(trustDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// The owner is readable, but the damaged line may already record this escape.
	const log = `{"event_type":"success","session_name":"author","repo":"owner/project","pr_number":42}
{"event_type":"escaped_failure","session_name":"author","repo":"owner/project","pr_number":42,"detail":"main red at sha=abc, class=gating-gap, source=private-marker"
`
	path := trustFilePath("author")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		_, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{
			Repo: "owner/project", DryRun: dryRun,
			Escapes: []EscapeRef{{PRNumber: 42, MainSHA: "abc", Class: "gating-gap"}},
		})
		if err == nil || !strings.Contains(err.Error(), "author") || strings.Contains(err.Error(), "private-marker") {
			t.Errorf("dry run %v: want an error identifying the log without its contents, got %v", dryRun, err)
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != log {
		t.Fatalf("damaged log must remain unchanged, read error = %v", err)
	}
}

// TestTrustRecordEscapes_EarliestSessionWinsWhateverItsName names the author
// so its log is read after the fixer's (directory order is by name): the
// attribution must still go by when each session recorded the PR.
func TestTrustRecordEscapes_EarliestSessionWinsWhateverItsName(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	pr := TrustPullRequest{Repo: repo, Number: 42}
	author := &manifest.Manifest{Name: "zz-author", Harness: "claude-code", Model: "m-a"}
	fixer := &manifest.Manifest{Name: "aa-fixer", Harness: "codex-cli", Model: "m-b"}
	if err := appendTrustEvent(author.Name, TrustEvent{Timestamp: time.Now().Add(-time.Hour), EventType: TrustEventSuccess, SessionName: author.Name, Repo: repo, PRNumber: 42}); err != nil {
		t.Fatal(err)
	}
	if err := recordTrustEventWithPR(fixer, pr, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}

	res, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{{PRNumber: 42, MainSHA: "aaa", Class: "gating-gap"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 1 || res.Recorded[0].SessionName != "zz-author" {
		t.Fatalf("recorded = %+v, want the escape on zz-author", res.Recorded)
	}
}

// TestTrustRecordEscapes_DuplicateMarkersInOneImport covers a brief whose
// marker is repeated (body and a comment): one event, one already recorded.
func TestTrustRecordEscapes_DuplicateMarkersInOneImport(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	if err := recordTrustEventWithPR(&manifest.Manifest{Name: "author"}, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	esc := EscapeRef{PRNumber: 42, MainSHA: "aaa", Class: "gating-gap"}
	res, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{esc, esc}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 1 || res.AlreadyRecorded != 1 {
		t.Fatalf("result = %+v, want one recorded and one already recorded", res)
	}
	if events, _ := readTrustEvents("author"); len(events) != 2 {
		t.Errorf("author has %d events, want 2 (archive + one escape)", len(events))
	}
}

// TestTrustRecordEscapes_SHACaseInsensitive: a brief and its update may spell
// the same commit in different cases. Both name one escape, within one import
// and against one already recorded, and the evidence keeps the brief's spelling.
func TestTrustRecordEscapes_SHACaseInsensitive(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	if err := recordTrustEventWithPR(&manifest.Manifest{Name: "author"}, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	upper := strings.Repeat("ABCDEF0123", 4)
	brief := ParseEscapeMarkers("<!-- ci-escape: pr=42 sha="+upper+" class=gating-gap -->", "issue #7")
	comment := ParseEscapeMarkers("<!-- ci-escape: pr=42 sha="+strings.ToLower(upper)+" class=gating-gap -->", "issue #7 comment")
	if len(brief) != 1 || len(comment) != 1 {
		t.Fatalf("parsed %d and %d markers, want one each", len(brief), len(comment))
	}

	res, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo, Escapes: append(brief, comment...)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 1 || res.AlreadyRecorded != 1 {
		t.Fatalf("first import = %+v, want one recorded and one already recorded", res)
	}
	events, _ := readTrustEvents("author")
	if len(events) != 2 || !strings.Contains(events[1].Detail, "sha="+upper) {
		t.Fatalf("events = %+v, want one escape keeping the brief's spelling", events)
	}

	res, err = TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo, Escapes: comment})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 0 || res.AlreadyRecorded != 1 {
		t.Errorf("replay in the other case = %+v, want it already recorded", res)
	}
}

func TestTrustRecordEscapes_RejectsNonCanonicalRepo(t *testing.T) {
	for _, repo := range []string{"github.com/vbonnet/dear-agent", "vbonnet/dear-agent?x=1", "vbonnet"} {
		if _, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: repo}); err == nil {
			t.Errorf("repo %q: want an invalid-input error", repo)
		}
	}
}

// TestTrustRecordEscapes_RepoCaseInsensitive: GitHub names are not case
// sensitive, so a PR recorded as MyOrg/MyRepo is matched by myorg/myrepo, and
// a repeated import in yet another casing finds the escape already recorded.
func TestTrustRecordEscapes_RepoCaseInsensitive(t *testing.T) {
	setupTrustDir(t)
	m := &manifest.Manifest{Name: "author", SessionID: "author-id", Harness: "claude-code", Model: "m"}
	if err := recordTrustEventWithPR(m, TrustPullRequest{Repo: "MyOrg/MyRepo", Number: 42}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	esc := []EscapeRef{{PRNumber: 42, MainSHA: "aaa", Class: "gating-gap"}}

	res, err := TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: "myorg/myrepo", Escapes: esc})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 1 || res.Recorded[0].SessionName != "author" {
		t.Fatalf("first import = %+v, want the escape on author", res)
	}
	events, _ := readTrustEvents("author")
	if last := events[len(events)-1]; last.SessionID != "author-id" {
		t.Errorf("escape event session ID = %q, want author-id", last.SessionID)
	}

	res, err = TrustRecordEscapes(nil, &TrustRecordEscapesRequest{Repo: "MYORG/myrepo", Escapes: esc})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Recorded) != 0 || res.AlreadyRecorded != 1 {
		t.Errorf("repeated import = %+v, want nothing new and one already recorded", res)
	}
}

// TestTrustRecordEscapes_WaitsForTheImportLock: while another process holds
// the import lock, an import must not read the index or append; it waits and
// then sees the other import's escape as already recorded.
func TestTrustRecordEscapes_WaitsForTheImportLock(t *testing.T) {
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	if err := recordTrustEventWithPR(&manifest.Manifest{Name: "author"}, TrustPullRequest{Repo: repo, Number: 42}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	esc := EscapeRef{PRNumber: 42, MainSHA: "aaa", Class: "gating-gap"}
	req := &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{esc}}

	held, err := lock.New(filepath.Join(trustDir(), ".escapes.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Lock(); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		res *TrustRecordEscapesResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := TrustRecordEscapes(nil, req)
		done <- outcome{res, err}
	}()
	select {
	case <-done:
		t.Fatal("import ran while another process held the lock")
	case <-time.After(200 * time.Millisecond):
	}
	// The holder records the escape, as an overlapping import would.
	if err := appendEscapeEvent(repo, escapeOwner{session: "author"}, esc); err != nil {
		t.Fatal(err)
	}
	_ = held.Unlock()

	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if len(got.res.Recorded) != 0 || got.res.AlreadyRecorded != 1 {
		t.Errorf("result = %+v, want the waiting import to find the escape already recorded", got.res)
	}
}

// TestTrustRecordEscapes_PartialImportReportsProgress: when an append fails
// partway, the error names the escape that failed and how many were already
// recorded; a rerun records only the rest, and the pooled counts show each
// escape once.
func TestTrustRecordEscapes_PartialImportReportsProgress(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only log does not stop root from appending")
	}
	setupTrustDir(t)
	const repo = "vbonnet/dear-agent"
	first := &manifest.Manifest{Name: "first", SessionID: "id-first", Harness: "claude-code", Model: "model-a"}
	second := &manifest.Manifest{Name: "second", SessionID: "id-second", Harness: "codex-cli", Model: "model-b"}
	for _, owner := range []struct {
		m  *manifest.Manifest
		pr int
	}{{first, 1}, {second, 2}} {
		if err := recordTrustEventWithPR(owner.m, TrustPullRequest{Repo: repo, Number: owner.pr}, TrustEventSuccess, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(trustFilePath("second"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(trustFilePath("second"), 0o600) })

	req := &TrustRecordEscapesRequest{Repo: repo, Escapes: []EscapeRef{
		{PRNumber: 1, MainSHA: "aaa111", Class: "gating-gap"},
		{PRNumber: 2, MainSHA: "bbb222", Class: "gating-gap"},
	}}
	_, err := TrustRecordEscapes(nil, req)
	if err == nil {
		t.Fatal("expected a storage error when the second log is read-only")
	}
	if msg := err.Error(); !strings.Contains(msg, "PR #2") || !strings.Contains(msg, "after 1 escape(s)") {
		t.Errorf("error = %q, want it to name PR #2 and the one escape already recorded", msg)
	}

	if err := os.Chmod(trustFilePath("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := TrustRecordEscapes(nil, req)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if len(res.Recorded) != 1 || res.Recorded[0].Escape.PRNumber != 2 || res.AlreadyRecorded != 1 {
		t.Errorf("rerun = %+v, want PR #2 recorded and PR #1 already recorded", res)
	}

	pooled, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupModel})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, e := range pooled.Entries {
		got[e.Subject] = e.Counts[TrustEventEscapedFailure]
		if e.Sessions != 1 {
			t.Errorf("%s: sessions = %d, want 1", e.Subject, e.Sessions)
		}
	}
	if got["model-a"] != 1 || got["model-b"] != 1 || len(got) != 2 {
		t.Errorf("escaped_failure by model = %v, want one each for model-a and model-b", got)
	}
}

// TestEscapeMarker_RoundTrip: every marker the watchdog writes is one this
// reader accepts, with the same pull request, commit and class, and an
// incomplete brief writes no marker at all rather than one that is dropped.
func TestEscapeMarker_RoundTrip(t *testing.T) {
	r := cihealth.Retro{MainSHA: "ABC1234def", PRNumber: 77, Finding: cihealth.Finding{Class: cihealth.ClassGatingGap}}
	refs := ParseEscapeMarkers(r.Body(), "brief")
	if len(refs) != 1 || refs[0].PRNumber != 77 || refs[0].MainSHA != "ABC1234def" || refs[0].Class != string(cihealth.ClassGatingGap) {
		t.Fatalf("parsed %+v from marker %q", refs, r.EscapeMarker())
	}
	for name, incomplete := range map[string]cihealth.Retro{
		"no main commit": {PRNumber: 77, Finding: cihealth.Finding{Class: cihealth.ClassGatingGap}},
		"no class":       {PRNumber: 77, MainSHA: "abc1234"},
	} {
		if m := incomplete.EscapeMarker(); m != "" {
			t.Errorf("%s: marker = %q, want none", name, m)
		}
	}
}

// A log can end without its newline after a crash or an edit by hand. The next
// event must not be written onto that line, where both would be lost.
func TestAppendTrustEvent_StartsANewLineAfterACutOffRecord(t *testing.T) {
	setupTrustDir(t)
	if err := appendTrustEvent("worker", TrustEvent{EventType: TrustEventSuccess, SessionName: "worker"}); err != nil {
		t.Fatal(err)
	}
	path := trustFilePath("worker")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data[:len(data)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendTrustEvent("worker", TrustEvent{EventType: TrustEventStall, SessionName: "worker"}); err != nil {
		t.Fatal(err)
	}
	events, err := readTrustEvents("worker")
	if err != nil || len(events) != 2 {
		t.Fatalf("read %d events, %v, want both", len(events), err)
	}
}
