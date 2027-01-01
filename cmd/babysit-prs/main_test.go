package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCommands puts a gh and a safe-merge on PATH that log their calls. gh
// runs ghCases, the branches of a shell case on its arguments, and refuses
// every other call. The returned function reads the log, one call per line.
func fakeCommands(t *testing.T, ghCases string) func() string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	scripts := map[string]string{
		"gh": "case \"$*\" in\n" + ghCases + "\n*) echo \"HTTP 403: refused: $*\" >&2; exit 1 ;;\nesac\n",
		// Without this, a test could reach the real safe-merge.
		"safe-merge": "[ \"$2\" != \"$FAKE_UNMERGEABLE\" ]\n",
	}
	for name, body := range scripts {
		script := "#!/bin/sh\nprintf '%s\\n' \"" + name + " $*\" >> '" + log + "'\n" + body
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		calls, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(calls)
	}
}

const laptopList = `"pr list "*) echo '[{"number":7,"title":"T","headRefName":"b","isDraft":false,"author":{"login":"o"}},{"number":8,"title":"D","headRefName":"d","isDraft":true}]' ;;`

// BPR-08: a dry run changes no pull request, its branch included.
func TestRun_DryRunChangesNothing(t *testing.T) {
	calls := fakeCommands(t, laptopList+`
"pr update-branch "*) ;;`)
	if err := run([]string{"--repo", "o/r", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if log := calls(); strings.Contains(log, "update-branch") || !strings.Contains(log, "safe-merge --pr 7 --repo o/r --dry-run\n") {
		t.Errorf("dry run made these calls:\n%s", log)
	}
}

// BPR-01, BPR-03 and BPR-04: a ready pull request is rebased, then handed to
// safe-merge; a draft is left alone.
func TestRun_UpdatesThenMerges(t *testing.T) {
	calls := fakeCommands(t, laptopList+`
"pr update-branch "*) ;;`)
	if err := run([]string{"--repo", "o/r", "--cap", "1"}); err != nil {
		t.Fatal(err)
	}
	log := calls()
	update := strings.Index(log, "gh pr update-branch --rebase 7 --repo o/r\n")
	merge := strings.Index(log, "safe-merge --pr 7 --repo o/r\n")
	if update < 0 || merge < update || strings.Contains(log, "8") {
		t.Errorf("run made these calls:\n%s", log)
	}
}

// BPR-11: only the owner's and Dependabot's pull requests are updated or
// merged, and only from the repository's own branches.
func TestRun_LeavesOthersAlone(t *testing.T) {
	// gh returns only the fields it was asked for.
	calls := fakeCommands(t, `"pr list "*"author,isCrossRepository "*) echo '[
{"number":11,"title":"mine","author":{"login":"O"},"isCrossRepository":false},
{"number":12,"title":"stranger","author":{"login":"someone"},"isCrossRepository":false},
{"number":13,"title":"fork","author":{"login":"o"},"isCrossRepository":true},
{"number":14,"title":"no author"},
{"number":15,"title":"null author","author":null},
{"number":16,"title":"not the bot","author":{"login":"dependabot"},"isCrossRepository":false},
{"number":17,"title":"deps","author":{"login":"app/dependabot","is_bot":true},"isCrossRepository":false}]' ;;
"pr update-branch "*) ;;`)
	if err := run([]string{"--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	_, got, _ := strings.Cut(calls(), "\n") // the first call is the list
	want := `gh pr update-branch --rebase 11 --repo o/r
safe-merge --pr 11 --repo o/r
gh pr update-branch --rebase 17 --repo o/r
safe-merge --pr 17 --repo o/r
`
	if got != want {
		t.Errorf("after the list, run made these calls:\n%s\nwant:\n%s", got, want)
	}
}

// BPR-11: a stranger's pull request still counts toward the cap.
func TestRun_CapCountsOthers(t *testing.T) {
	// Newest first, the queue is mine, a draft, then a stranger's PR.
	// Without a server-side draft filter the stranger falls outside the limit.
	calls := fakeCommands(t, `"pr list "*)
	mine='{"number":11,"author":{"login":"o"}}'
	next='{"number":13,"isDraft":true}'
	limit=2
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--draft=false|-d=false) next='{"number":12,"author":{"login":"someone"}}' ;;
		--limit|-L) shift; limit=$1 ;;
		--limit=*|-L=*) limit=${1#*=} ;;
		-L?*) limit=${1#-L} ;;
		esac
		shift
	done
	if [ "$limit" -gt 1 ]; then echo "[$mine,$next]"; else echo "[$mine]"; fi ;;`)
	if err := run([]string{"--repo", "o/r", "--cap", "1"}); err != nil {
		t.Fatal(err)
	}
	if log := calls(); log == "" || strings.Contains(log, "update-branch") || strings.Contains(log, "safe-merge") {
		t.Errorf("above the cap, run made these calls:\n%s", log)
	}
}

// --- parseRepoFromURL ---

func TestParseRepoFromURL(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://github.com/vbonnet/dear-agent.git", "vbonnet/dear-agent"},
		{"https://github.com/vbonnet/dear-agent", "vbonnet/dear-agent"},
		{"git@github.com:vbonnet/dear-agent.git", "vbonnet/dear-agent"},
		{"git@github.com:vbonnet/dear-agent", "vbonnet/dear-agent"},
	}
	for _, tc := range cases {
		got, err := parseRepoFromURL(tc.raw)
		if err != nil {
			t.Errorf("parseRepoFromURL(%q) error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseRepoFromURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestParseRepoFromURL_Invalid(t *testing.T) {
	_, err := parseRepoFromURL("https://gitlab.com/vbonnet/repo.git")
	if err == nil {
		t.Error("expected error for non-GitHub URL, got nil")
	}
}

// --- run flag parsing ---

// BPR-12: help never turns into a run, wherever it is asked for.
func TestRun_Help(t *testing.T) {
	for _, argv := range [][]string{
		{"--help"},
		{"-h"},
		{"--repo", "o/r", "--help"},
		{"--repo", "o/r", "-h", "--limit", "1"},
		{"--dry-run", "--help"},
		{"--limit", "5", "--repo", "--help"},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			calls := fakeCommands(t, laptopList+`
"pr update-branch "*) ;;`)
			if err := run(argv); err != nil {
				t.Errorf("help should not error, got %v", err)
			}
			if log := calls(); log != "" {
				t.Errorf("help made these calls:\n%s", log)
			}
		})
	}
}

// safe-merge refuses a flag it does not have, so one that babysit-prs accepted
// and passed on would fail every merge. #489 removed its bot-review bypass.
func TestRun_NoBotReviewBypass(t *testing.T) {
	for _, argv := range [][]string{
		{"--skip-bot-review", "--skip-bot-review-reason", "r"},
		{"--skip-bot-review-reason", "r"},
	} {
		calls := fakeCommands(t, laptopList+`
"pr update-branch "*) ;;`)
		err := run(append([]string{"--repo", "o/r"}, argv...))
		if err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("%v: err = %v, want an unknown flag", argv, err)
		}
		if log := calls(); log != "" {
			t.Errorf("%v made these calls:\n%s", argv, log)
		}
	}
}

func TestRun_UnknownFlag(t *testing.T) {
	if err := run([]string{"--no-such-flag"}); err == nil {
		t.Error("expected error for unknown flag")
	}
}

func TestRun_LimitParsed(t *testing.T) {
	if err := run([]string{"--limit", "abc"}); err == nil {
		t.Error("expected error for non-integer limit")
	}
	if err := run([]string{"--limit", "0"}); err == nil {
		t.Error("expected error for zero limit")
	}
}

func TestRun_CapParsed(t *testing.T) {
	if err := run([]string{"--cap", "abc"}); err == nil {
		t.Error("expected error for non-integer cap")
	}
}

func TestRun_TimeoutParsed(t *testing.T) {
	if err := run([]string{"--timeout", "notaduration"}); err == nil {
		t.Error("expected error for invalid timeout")
	}
}
