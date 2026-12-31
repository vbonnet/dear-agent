package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEscapeRefsFromIssue_ReadsOnlyTheAuthor(t *testing.T) {
	issue := escapeIssue{Number: 9, HTMLURL: "https://example.invalid/9", Body: "<!-- ci-escape: pr=1 sha=aaa class=gating-gap -->"}
	issue.User.Login = "github-actions[bot]"

	own := escapeIssue{Body: "<!-- ci-escape: pr=2 sha=bbb class=merge-skew -->"}
	own.User.Login = "github-actions[bot]"
	other := escapeIssue{Body: "<!-- ci-escape: pr=3 sha=ccc class=gating-gap -->"}
	other.User.Login = "someone-else"

	refs := escapeRefsFromIssue(issue, []escapeIssue{own, other}, "github-actions[bot]")
	if len(refs) != 2 || refs[0].PRNumber != 1 || refs[1].PRNumber != 2 {
		t.Fatalf("refs = %+v, want PRs 1 and 2 only", refs)
	}
	if refs[0].Source != issue.HTMLURL {
		t.Errorf("source = %q, want the issue URL", refs[0].Source)
	}
}

func TestEscapeRefsFromIssue_IgnoresIssuesNotOpenedByTheWatchdog(t *testing.T) {
	issue := escapeIssue{Number: 9, HTMLURL: "https://example.invalid/9", Body: "<!-- ci-escape: pr=1 sha=aaa class=gating-gap -->"}
	issue.User.Login = "someone-else"
	// The opener's own comment would pass an "issue author" check; it must
	// not pass a watchdog check.
	comment := escapeIssue{Body: "<!-- ci-escape: pr=2 sha=bbb class=merge-skew -->"}
	comment.User.Login = "someone-else"
	// Even a watchdog comment on someone else's issue is not a brief.
	bot := escapeIssue{Body: "<!-- ci-escape: pr=3 sha=ccc class=gating-gap -->"}
	bot.User.Login = "github-actions[bot]"

	if refs := escapeRefsFromIssue(issue, []escapeIssue{comment, bot}, "github-actions[bot]"); len(refs) != 0 {
		t.Fatalf("refs = %+v, want none from an issue the watchdog did not open", refs)
	}
	issue.User.Login = "github-actions[bot]"
	if refs := escapeRefsFromIssue(issue, nil, ""); len(refs) != 0 {
		t.Fatalf("refs = %+v, want none when no watchdog login is set", refs)
	}
}

// fakeGH answers gh api calls from a table keyed by endpoint and page.
func fakeGH(t *testing.T, answer func(args []string) ([]byte, error)) {
	t.Helper()
	prev := runGH
	t.Cleanup(func() { runGH = prev })
	runGH = func(_ context.Context, args ...string) ([]byte, error) { return answer(args) }
}

func ghPage(args []string) int {
	for _, a := range args {
		if n, ok := strings.CutPrefix(a, "page="); ok {
			v, _ := strconv.Atoi(n)
			return v
		}
		if _, n, ok := strings.Cut(a, "&page="); ok {
			v, _ := strconv.Atoi(n)
			return v
		}
	}
	return 0
}

func TestFetchIssueComments_ReadsEveryPage(t *testing.T) {
	fakeGH(t, func(args []string) ([]byte, error) {
		n := 100
		if ghPage(args) == 12 {
			n = 3
		}
		items := make([]map[string]any, n)
		for i := range items {
			items[i] = map[string]any{"body": "c"}
		}
		return json.Marshal(items)
	})
	got, err := fetchIssueComments("o/r", 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 11*100+3 {
		t.Errorf("read %d comments, want 1103 (past the old 1,000 cap)", len(got))
	}
}

func TestFetchIssueComments_RefusesARunawayListing(t *testing.T) {
	fakeGH(t, func([]string) ([]byte, error) {
		return json.Marshal(make([]map[string]any, 100))
	})
	if _, err := fetchIssueComments("o/r", 9); err == nil {
		t.Fatal("want an error rather than a partial comment list")
	}
}

func TestFetchEscapeIssues_ReportsPartialSearch(t *testing.T) {
	fakeGH(t, func([]string) ([]byte, error) {
		return []byte(`{"total_count":5,"incomplete_results":true,"items":[]}`), nil
	})
	if _, err := fetchEscapeIssues("o/r"); err == nil {
		t.Error("incomplete_results: want an error")
	}
	fakeGH(t, func([]string) ([]byte, error) {
		return []byte(`{"total_count":5,"items":[{"number":1},{"number":2}]}`), nil
	})
	if _, err := fetchEscapeIssues("o/r"); err == nil {
		t.Error("fewer items than total_count: want an error")
	}
	fakeGH(t, func([]string) ([]byte, error) {
		return []byte(`{"total_count":2,"items":[{"number":1},{"number":2}]}`), nil
	})
	if got, err := fetchEscapeIssues("o/r"); err != nil || len(got) != 2 {
		t.Errorf("complete search = %d issues, %v; want 2, nil", len(got), err)
	}
}

func TestGHAPI_ErrorNamesEndpoint(t *testing.T) {
	fakeGH(t, func([]string) ([]byte, error) { return nil, errors.New("exit status 1") })
	err := ghAPI(&struct{}{}, "search/issues", "-X", "GET")
	if err == nil || !strings.Contains(err.Error(), "gh api search/issues") {
		t.Errorf("error = %v, want it to name the endpoint", err)
	}
}

func searchPage(total, n int) []byte {
	items := make([]map[string]any, n)
	for i := range items {
		items[i] = map[string]any{"number": i + 1}
	}
	b, _ := json.Marshal(map[string]any{"total_count": total, "items": items})
	return b
}

func TestFetchEscapeIssues_ReadsEverySearchPage(t *testing.T) {
	var pages []int
	fakeGH(t, func(args []string) ([]byte, error) {
		p := ghPage(args)
		pages = append(pages, p)
		if p == 2 {
			return searchPage(150, 50), nil
		}
		return searchPage(150, 100), nil
	})
	got, err := fetchEscapeIssues("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || len(pages) != 2 {
		t.Errorf("read %d issues over pages %v, want 150 over [1 2]", len(got), pages)
	}
}

// TestFetchEscapeIssues_StopsAtTheSearchLimit: GitHub search returns at most
// 1,000 results, so more matching briefs than that is an error, not a silent
// truncation after the last page.
func TestFetchEscapeIssues_StopsAtTheSearchLimit(t *testing.T) {
	calls := 0
	fakeGH(t, func([]string) ([]byte, error) {
		calls++
		return searchPage(5000, 100), nil
	})
	if _, err := fetchEscapeIssues("o/r"); err == nil || !strings.Contains(err.Error(), "beyond what GitHub search returns") {
		t.Errorf("error = %v, want the search-limit error", err)
	}
	if calls != escapeSearchPages {
		t.Errorf("made %d search calls, want %d", calls, escapeSearchPages)
	}
}

// setEscapeFlags sets the trust escapes command's flags for one test.
func setEscapeFlags(t *testing.T, repo, author string, dryRun bool) {
	t.Helper()
	prevRepo, prevAuthor, prevDry := trustEscapesRepo, trustEscapesAuthor, trustEscapesDryRun
	t.Cleanup(func() { trustEscapesRepo, trustEscapesAuthor, trustEscapesDryRun = prevRepo, prevAuthor, prevDry })
	trustEscapesRepo, trustEscapesAuthor, trustEscapesDryRun = repo, author, dryRun
}

func TestTrustEscapesCommand_RejectsBlankAuthor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeGH(t, func([]string) ([]byte, error) {
		t.Fatal("gh was called with a blank watchdog login")
		return nil, nil
	})
	for _, author := range []string{"", "   "} {
		setEscapeFlags(t, "vbonnet/dear-agent", author, false)
		useJSONOutput(t)
		var err error
		captureStderrTrust(t, func() {
			captureStdout(t, func() { err = runTrustEscapes(nil, nil) })
		})
		var ee *exitError
		if !errors.As(err, &ee) || !strings.Contains(ee.msg, ops.ErrCodeInvalidInput) {
			t.Errorf("author %q: err = %v, want an invalid-input error", author, err)
		}
	}
}

// TestTrustEscapesCommand_ImportsOnce drives the command against a stand-in
// for gh: a dry run leaves the trust log as it was, markers that differ only
// in SHA case count once, a comment from anyone but the watchdog is ignored,
// and a second import records nothing new.
func TestTrustEscapesCommand_ImportsOnce(t *testing.T) {
	const repo = "vbonnet/dear-agent"
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".agm", "trust")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "author.jsonl")
	opened := `{"timestamp":"2026-12-01T00:00:00Z","event_type":"success","session_name":"author","session_id":"id-1","harness":"claude-code","model":"m","repo":"` + repo + `","pr_number":5}` + "\n"
	if err := os.WriteFile(logPath, []byte(opened), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeGH(t, func(args []string) ([]byte, error) {
		if len(args) > 1 && args[1] == "search/issues" {
			return []byte(`{"total_count":1,"items":[{"number":9,"html_url":"https://example.invalid/9","body":"<!-- ci-escape: pr=5 sha=ABCDEF1 class=gating-gap -->","user":{"login":"github-actions[bot]"}}]}`), nil
		}
		return []byte(`[{"body":"<!-- ci-escape: pr=5 sha=abcdef1 class=gating-gap -->","user":{"login":"github-actions[bot]"}},{"body":"<!-- ci-escape: pr=5 sha=0000001 class=gating-gap -->","user":{"login":"someone-else"}}]`), nil
	})
	run := func(dryRun bool) ops.TrustRecordEscapesResult {
		t.Helper()
		setEscapeFlags(t, repo, defaultWatchdogAuthor, dryRun)
		useJSONOutput(t)
		var err error
		out := captureStdout(t, func() { err = runTrustEscapes(nil, nil) })
		if err != nil {
			t.Fatalf("dry run %v: %v", dryRun, err)
		}
		var res ops.TrustRecordEscapesResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("decoding %q: %v", out, err)
		}
		return res
	}
	readLog := func() string {
		t.Helper()
		b, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	if res := run(true); len(res.Recorded) != 1 {
		t.Errorf("dry run = %+v, want one escape", res)
	}
	if got := readLog(); got != opened {
		t.Fatalf("dry run changed the log:\n%s", got)
	}
	if res := run(false); len(res.Recorded) != 1 || res.AlreadyRecorded != 1 {
		t.Errorf("import = %+v, want one recorded and its case-twin skipped", res)
	}
	afterImport := readLog()
	if n := strings.Count(afterImport, `"escaped_failure"`); n != 1 {
		t.Errorf("log has %d escaped_failure events, want 1:\n%s", n, afterImport)
	}
	if res := run(false); len(res.Recorded) != 0 || res.AlreadyRecorded != 2 {
		t.Errorf("replay = %+v, want nothing new", res)
	}
	if got := readLog(); got != afterImport {
		t.Errorf("replay changed the log:\n%s", got)
	}
}

// TestTrustEscapesCommand_MatchesTheWatchdogLoginLoosely: GitHub logins
// ignore case, so a padded or differently cased --watchdog-author still
// reads the watchdog's issue and comments, and nobody else's.
func TestTrustEscapesCommand_MatchesTheWatchdogLoginLoosely(t *testing.T) {
	const repo = "vbonnet/dear-agent"
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".agm", "trust")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	opened := `{"timestamp":"2026-12-01T00:00:00Z","event_type":"success","session_name":"author","session_id":"id-1","repo":"` + repo + `","pr_number":5}` + "\n" +
		`{"timestamp":"2026-12-01T00:00:00Z","event_type":"success","session_name":"author","session_id":"id-1","repo":"` + repo + `","pr_number":6}` + "\n" +
		`{"timestamp":"2026-12-01T00:00:00Z","event_type":"success","session_name":"author","session_id":"id-1","repo":"` + repo + `","pr_number":7}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "author.jsonl"), []byte(opened), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeGH(t, func(args []string) ([]byte, error) {
		if len(args) > 1 && args[1] == "search/issues" {
			return []byte(`{"total_count":1,"items":[{"number":9,"html_url":"https://example.invalid/9","body":"<!-- ci-escape: pr=5 sha=aaaaaa1 class=gating-gap -->","user":{"login":"github-actions[bot]"}}]}`), nil
		}
		return []byte(`[{"body":"<!-- ci-escape: pr=6 sha=bbbbbb1 class=gating-gap -->","user":{"login":"GitHub-Actions[bot]"}},{"body":"<!-- ci-escape: pr=7 sha=ccccccc class=gating-gap -->","user":{"login":"someone-else"}}]`), nil
	})
	setEscapeFlags(t, repo, "  GITHUB-ACTIONS[bot] ", true)
	useJSONOutput(t)
	var err error
	out := captureStdout(t, func() { err = runTrustEscapes(nil, nil) })
	if err != nil {
		t.Fatal(err)
	}
	var res ops.TrustRecordEscapesResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	var prs []int
	for _, r := range res.Recorded {
		prs = append(prs, r.Escape.PRNumber)
	}
	if len(prs) != 2 || prs[0] != 5 || prs[1] != 6 {
		t.Fatalf("recorded PRs = %v, want 5 and 6 (the watchdog's issue and comment only)", prs)
	}
}
