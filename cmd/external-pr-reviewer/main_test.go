package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCommand puts an executable shell script called name first on PATH.
func fakeCommand(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The whole command runs here, with its default provider commands, against
// stand-ins for gh, codex and agm. Every title and diff names its pull request,
// so what the providers were given says whose text reached them.
func TestRunGivesProvidersOnlyTrustedPullRequests(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("CALLS", log)
	fakeCommand(t, "gh", `echo "gh $*" >>"$CALLS"
case "$*" in
"pr list "*) cat <<'JSON'
[{"number":1,"title":"title-owner","headRefOid":"sha","author":{"login":"Owner"},"isCrossRepository":false},
 {"number":2,"title":"title-dependabot","headRefOid":"sha","author":{"login":"app/dependabot","is_bot":true},"isCrossRepository":false},
 {"number":3,"title":"title-stranger","headRefOid":"sha","author":{"login":"stranger"},"isCrossRepository":true},
 {"number":4,"title":"title-collaborator","headRefOid":"sha","author":{"login":"collaborator"},"isCrossRepository":false},
 {"number":5,"title":"title-fork","headRefOid":"sha","author":{"login":"owner"},"isCrossRepository":true},
 {"number":6,"title":"title-namesake","headRefOid":"sha","author":{"login":"dependabot"},"isCrossRepository":false},
 {"number":7,"title":"title-no-author","headRefOid":"sha","isCrossRepository":false}]
JSON
;;
"pr diff "*) echo "diff-of-$3" ;;
"pr view "*) echo '{"headRefOid":"sha"}' ;;
"api "*) cat >/dev/null ;;
esac
`)
	provider := `{ echo "$(basename "$0") $*"; cat; } >>"$CALLS"; echo "looks fine"` + "\n"
	fakeCommand(t, "codex", provider)
	fakeCommand(t, "agm", provider)

	state := filepath.Join(t.TempDir(), "state.json")
	if got := run([]string{"--repo", "owner/repo", "--state", state}); got != 0 {
		t.Fatalf("run() = %d, want 0", got)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(raw)

	recorded := map[string]string{}
	if raw, err := os.ReadFile(state); err != nil {
		t.Error(err)
	} else if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Error(err)
	}
	if want := map[string]string{"owner/repo#1": "sha", "owner/repo#2": "sha"}; !maps.Equal(recorded, want) {
		t.Errorf("recorded as reviewed = %v, want only %v", recorded, want)
	}
	if !strings.Contains(calls, "author") || !strings.Contains(calls, "isCrossRepository") {
		t.Errorf("gh was not asked who opened the pull requests:\n%s", calls)
	}
	for _, want := range []string{"title-owner", "diff-of-1", "pulls/1/reviews", "title-dependabot", "diff-of-2", "pulls/2/reviews"} {
		if !strings.Contains(calls, want) {
			t.Errorf("a trusted pull request was not reviewed: %q is missing from\n%s", want, calls)
		}
	}
	for _, name := range []string{"stranger", "collaborator", "fork", "namesake", "no-author"} {
		if strings.Contains(calls, "title-"+name) {
			t.Errorf("a provider was given the %s pull request's title", name)
		}
	}
	for _, number := range []string{"3", "4", "5", "6", "7"} {
		if strings.Contains(calls, "pr diff "+number) || strings.Contains(calls, "pulls/"+number+"/reviews") {
			t.Errorf("untrusted pull request %s was fetched or reviewed", number)
		}
	}
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "codex ") && line != "codex exec --skip-git-repo-check --sandbox read-only -" {
			t.Errorf("codex ran without the read-only sandbox: %s", line)
		}
	}
}

func TestRunReportsSuccessForHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		if got := run([]string{arg}); got != 0 {
			t.Fatalf("run(%s) = %d, want 0", arg, got)
		}
	}
}

func TestEmptyProviderFlagsLeaveTheSupportedDefaults(t *testing.T) {
	argv, err := splitCommand("")
	if err != nil {
		t.Fatalf("splitCommand(\"\") error = %v", err)
	}
	if len(argv) != 0 {
		t.Fatalf("splitCommand(\"\") = %#v, want nothing so the package default applies", argv)
	}
}

func TestRunRejectsUnparseableFlags(t *testing.T) {
	if got := run([]string{"--not-a-flag"}); got != 2 {
		t.Fatalf("run(--not-a-flag) = %d, want 2", got)
	}
}

func TestRunRejectsPositionalArguments(t *testing.T) {
	if got := run([]string{"--repo", "owner/repo", "extra"}); got != 2 {
		t.Fatalf("run(positional) = %d, want 2", got)
	}
}

func TestRunFailsWithoutRepo(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	if got := run([]string{"--state", state}); got != 1 {
		t.Fatalf("run(no --repo) = %d, want 1", got)
	}
}

func TestRunRejectsUnsupportedReviewEvent(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	if got := run([]string{"--repo", "owner/repo", "--event", "merge", "--state", state}); got != 1 {
		t.Fatalf("run(bad --event) = %d, want 1", got)
	}
}

func TestMultiFlagAccumulatesReposInOrder(t *testing.T) {
	var repos multiFlag
	for _, repo := range []string{"owner/one", " owner/two "} {
		if err := repos.Set(repo); err != nil {
			t.Fatalf("Set(%q) error = %v", repo, err)
		}
	}
	if !slices.Equal(repos, multiFlag{"owner/one", "owner/two"}) {
		t.Fatalf("repos = %#v, want [owner/one owner/two]", repos)
	}
	if got := repos.String(); got != "owner/one,owner/two" {
		t.Fatalf("String() = %q, want %q", got, "owner/one,owner/two")
	}
}

func TestMultiFlagRejectsEmptyRepo(t *testing.T) {
	var repos multiFlag
	if err := repos.Set("   "); err == nil {
		t.Fatal("Set(blank) error = nil, want error")
	}
	if len(repos) != 0 {
		t.Fatalf("repos = %#v, want empty", repos)
	}
}

func TestRunRejectsNonPositiveWatchInterval(t *testing.T) {
	for _, interval := range []string{"0", "-1m"} {
		args := []string{"--repo", "owner/repo", "--watch", "--interval", interval}
		if got := run(args); got != 2 {
			t.Fatalf("run(--interval %s) = %d, want 2", interval, got)
		}
	}
}

func TestRunRejectsUnbalancedProviderCommand(t *testing.T) {
	if got := run([]string{"--repo", "owner/repo", "--codex-cmd", `codex "exec`}); got != 2 {
		t.Fatalf("run(unbalanced --codex-cmd) = %d, want 2", got)
	}
}

func TestSplitCommandBuildsArgumentVector(t *testing.T) {
	tests := map[string][]string{
		"":                               nil,
		"   ":                            nil,
		"codex exec -":                   {"codex", "exec", "-"},
		"  agy   run - ":                 {"agy", "run", "-"},
		`"/opt/my tools/codex" exec -`:   {"/opt/my tools/codex", "exec", "-"},
		`agy run --prompt 'two words' -`: {"agy", "run", "--prompt", "two words", "-"},
		`codex --flag=""`:                {"codex", "--flag="},
	}
	for input, want := range tests {
		got, err := splitCommand(input)
		if err != nil {
			t.Fatalf("splitCommand(%q) error = %v", input, err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("splitCommand(%q) = %#v, want %#v", input, got, want)
		}
	}
}

func TestSplitCommandRejectsUnbalancedQuotes(t *testing.T) {
	for _, input := range []string{`codex "exec`, "agy 'run"} {
		if _, err := splitCommand(input); err == nil {
			t.Fatalf("splitCommand(%q) error = nil, want error", input)
		}
	}
}
