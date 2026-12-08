package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/stackguard"
)

func TestReportExitsCleanWithoutFindings(t *testing.T) {
	var out, errOut strings.Builder
	if code := report(&out, &errOut, 1404, nil, false); code != exitOK {
		t.Fatalf("exit = %d, want %d", code, exitOK)
	}
	if !strings.Contains(out.String(), "#1404") {
		t.Fatalf("clean report should name the pull request, got %q", out.String())
	}
}

func TestReportExitsViolationOnBlockingFinding(t *testing.T) {
	findings := []stackguard.Finding{{
		Code: stackguard.CodeStaleLink, Blocking: true,
		Detail: "head does not descend from base", Remedy: "restack",
	}}
	var out, errOut strings.Builder
	if code := report(&out, &errOut, 1380, findings, false); code != exitViolation {
		t.Fatalf("exit = %d, want %d", code, exitViolation)
	}
	rendered := out.String()
	for _, want := range []string{"STACK-03", "blocking", "fix: restack"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("report %q missing %q", rendered, want)
		}
	}
}

func TestReportExitsCleanOnAdvisoryOnly(t *testing.T) {
	findings := []stackguard.Finding{{
		Code: stackguard.CodeUnmarkedChain, Detail: "no marker", Remedy: "add the marker",
	}}
	var out, errOut strings.Builder
	if code := report(&out, &errOut, 1392, findings, false); code != exitOK {
		t.Fatalf("advisory findings must not fail the check, exit = %d", code)
	}
	if !strings.Contains(out.String(), "advisory") {
		t.Fatalf("advisory findings must be labelled, got %q", out.String())
	}
}

func TestReportJSONAlwaysCarriesAFindingsArray(t *testing.T) {
	var out, errOut strings.Builder
	report(&out, &errOut, 1404, nil, true)
	var payload struct {
		PullRequest int               `json:"pull_request"`
		Blocking    bool              `json:"blocking"`
		Findings    []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal([]byte(out.String()), &payload); err != nil {
		t.Fatalf("JSON output must decode: %v", err)
	}
	if payload.PullRequest != 1404 || payload.Blocking || payload.Findings == nil {
		t.Fatalf("unexpected payload %+v", payload)
	}
}

func TestRunRejectsAMissingPullRequestNumber(t *testing.T) {
	var out, errOut strings.Builder
	if code := run(t.Context(), nil, &out, &errOut); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(errOut.String(), "-pr is required") {
		t.Fatalf("usage error should name the flag, got %q", errOut.String())
	}
}

// fakeGH puts a gh on PATH that serves the open pull requests the way the real
// one does: `gh pr list` returns at most --limit entries, and `gh api
// --paginate` returns every page. Entries are newest first, as GitHub lists
// them.
func fakeGH(t *testing.T, prs []openRef) {
	t.Helper()
	dir := t.TempDir()
	var listLines, apiLines strings.Builder
	for _, pr := range prs {
		list, err := json.Marshal(map[string]any{"number": pr.Number, "headRefName": pr.Head, "baseRefName": pr.Base})
		if err != nil {
			t.Fatal(err)
		}
		listLines.Write(append(list, '\n'))
		api, err := json.Marshal(pr)
		if err != nil {
			t.Fatal(err)
		}
		apiLines.Write(append(api, '\n'))
	}
	for name, content := range map[string]string{"list.jsonl": listLines.String(), "api.jsonl": apiLines.String()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
dir="$(dirname "$0")"
case "$1" in
api) cat "$dir/api.jsonl" ;;
pr)
	limit=30
	while [ $# -gt 0 ]; do
		if [ "$1" = "--limit" ]; then limit="$2"; fi
		shift
	done
	printf '['; head -n "$limit" "$dir/list.jsonl" | paste -sd, -; printf ']'
	;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A parent older than the first page of open pull requests is still a parent.
// Truncating the inventory would report its child as based on a branch with no
// pull request, a blocking STACK-02 on a correctly wired stack.
func TestOpenRefsCoverEveryPage(t *testing.T) {
	var prs []openRef
	for number := 250; number >= 2; number-- {
		prs = append(prs, openRef{Number: number, Head: fmt.Sprintf("feat/%d", number), Base: "main"})
	}
	prs = append(prs, openRef{Number: 1, Head: "feat/oldest-parent", Base: "main"})
	fakeGH(t, prs)

	heads, _, err := fetchOpenRefs(t.Context(), "", "owner", "repo")
	if err != nil {
		t.Fatalf("fetchOpenRefs: %v", err)
	}
	if heads["feat/oldest-parent"] != 1 || len(heads) != 250 {
		t.Fatalf("inventory holds %d heads and oldest parent = %d, want all 250 including #1",
			len(heads), heads["feat/oldest-parent"])
	}
}

// A fork's head branch is not a branch of this repository, so it must not
// stand in for a same-named branch here when deciding who the parent is.
func TestOpenRefsLeaveForkHeadsOut(t *testing.T) {
	fakeGH(t, []openRef{
		{Number: 7, Head: "feat/shared-name", Base: "main", Fork: true},
		{Number: 6, Head: "feat/local", Base: "main"},
	})

	heads, bases, err := fetchOpenRefs(t.Context(), "", "owner", "repo")
	if err != nil {
		t.Fatalf("fetchOpenRefs: %v", err)
	}
	if _, ok := heads["feat/shared-name"]; ok {
		t.Fatalf("a fork's head must not be recorded as a head of this repository: %v", heads)
	}
	if heads["feat/local"] != 6 || bases["main"] == 0 {
		t.Fatalf("same-repository heads and every base must still be recorded: heads=%v bases=%v", heads, bases)
	}
}

// The head is judged at the exact commit GitHub reports, which is how a fork's
// head is reachable at all: origin has no branch by that name.
func TestGitDescendsJudgesTheHeadCommit(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "parent")
	parent := git("rev-parse", "HEAD")
	git("update-ref", "refs/remotes/origin/feat/parent", parent)
	git("commit", "-q", "--allow-empty", "-m", "fork child")
	forkHead := git("rev-parse", "HEAD")
	// A same-named branch under origin that does not descend from the parent.
	git("checkout", "-q", "--orphan", "unrelated")
	git("commit", "-q", "--allow-empty", "-m", "unrelated")
	git("update-ref", "refs/remotes/origin/feat/shared-name", git("rev-parse", "HEAD"))

	descends, err := gitDescends(t.Context(), dir, forkHead)("feat/parent", "feat/shared-name")
	if err != nil || !descends {
		t.Fatalf("descends = %v, err = %v; want the fork head commit judged, not origin/feat/shared-name", descends, err)
	}
}
