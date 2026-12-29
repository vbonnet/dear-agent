package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/safepr"
)

const testHead = "0123456789012345678901234567890123456789"

// fakeReader answers the read-only commands restCreateCalls makes.
func fakeReader(pushed string) lineReader {
	return func(name string, args ...string) (string, error) {
		switch call := name + " " + strings.Join(args, " "); call {
		case "git remote get-url origin":
			return "https://github.com/vbonnet/dear-agent.git", nil
		case "git branch --show-current":
			return "feat/x", nil
		case "git rev-parse HEAD":
			return testHead, nil
		case "git config --default  --get branch.feat/x.gh-merge-base":
			return "", nil
		case "git config --default  --get branch.feat/stacked.gh-merge-base":
			return "release/v2", nil
		case "gh api repos/vbonnet/dear-agent --jq .default_branch // empty":
			return "main", nil
		case "gh api repos/vbonnet/dear-agent/commits/heads%2Ffeat%2Fx --jq .sha":
			if pushed == "" {
				return "", fmt.Errorf("HTTP 422")
			}
			return pushed, nil
		default:
			return "", fmt.Errorf("unexpected command %q", call)
		}
	}
}

func TestRESTCreateCalls(t *testing.T) {
	want := func(title, base, head string) []string {
		return []string{"api", "-X", "POST", "repos/vbonnet/dear-agent/pulls",
			"-f", "title=" + title, "-f", "body=- text\n\ntrace", "-f", "base=" + base, "-f", "head=" + head,
			"-F", "draft=true", "--jq", ".html_url"}
	}
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"defaults", []string{"--title", "T", "--body", "- text\n\ntrace", "--draft"}, want("T", "main", "feat/x")},
		{"inline values", []string{"--draft=true", "--title=T", "--body=- text\n\ntrace"}, want("T", "main", "feat/x")},
		{"named branches", []string{"-d", "-t", "a=b", "-b", "- text\n\ntrace", "-B", "release/v1", "-H", "fork:x"}, want("a=b", "release/v1", "fork:x")},
		{"configured base", []string{"-d", "-t", "T", "-b", "- text\n\ntrace", "-H", "feat/stacked"}, want("T", "release/v2", "feat/stacked")},
		{"configured base of a head with its owner", []string{"-d", "-t", "T", "-b", "- text\n\ntrace", "-H", "vbonnet:feat/stacked"}, want("T", "release/v2", "vbonnet:feat/stacked")},
		{"configured base of a fork head, as gh does it", []string{"-d", "-t", "T", "-b", "- text\n\ntrace", "-H", "fork:feat/stacked"}, want("T", "release/v2", "fork:feat/stacked")},
		{"base flag over the configured one", []string{"-d", "-t", "T", "-b", "- text\n\ntrace", "-H", "feat/stacked", "-B", "main"}, want("T", "main", "feat/stacked")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := restCreateCalls(tc.args, fakeReader(testHead))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || !slices.Equal(got[0], tc.want) {
				t.Fatalf("calls = %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRESTCreateCallsRefuse(t *testing.T) {
	tests := []struct {
		name, pushed, want string
		args               []string
	}{
		{"a flag REST would drop", testHead, "--reviewer is not supported", []string{"--title", "T", "--reviewer", "x"}},
		{"a shorthand cluster", testHead, "-dt is not supported", []string{"-dt", "T"}},
		{"a stray argument", testHead, "unexpected argument", []string{"--title", "T", "stray"}},
		{"a branch GitHub does not have", "", "publish it with safe-push", []string{"--title", "T", "--draft"}},
		{"a branch GitHub has at an older commit", "abc", "publish it with safe-push", []string{"--title", "T", "--draft"}},
		{"a pull request that is not a draft", testHead, "add --draft", []string{"--title", "T"}},
		{"a draft that is taken back", testHead, "add --draft", []string{"--draft", "--title", "T", "--draft=false"}},
		{"a repository that is not owner/name", testHead, "not owner/name", []string{"--title", "T", "--draft", "--repo", "a/b/../c"}},
		{"a flag without its value", testHead, "needs a value", []string{"--title"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls, err := restCreateCalls(tc.args, fakeReader(tc.pushed))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("calls = %q, err = %v, want %q", calls, err, tc.want)
			}
		})
	}
}

func TestPushedBranchEscapesItsName(t *testing.T) {
	const branch = "fix/issue#42%"
	var asked string
	got, err := pushedBranch("o/r", func(name string, args ...string) (string, error) {
		switch {
		case name == "gh":
			asked = args[1]
			return testHead, nil
		case args[0] == "branch":
			return branch, nil
		default:
			return testHead, nil
		}
	})
	if err != nil || got != branch {
		t.Fatalf("pushedBranch() = %q, %v", got, err)
	}
	if want := "repos/o/r/commits/heads%2Ffix%2Fissue%2342%25"; asked != want {
		t.Fatalf("asked for %q, want %q", asked, want)
	}
}

func TestPushedBranchNeedsOneCheckedOut(t *testing.T) {
	_, err := pushedBranch("o/r", func(name string, _ ...string) (string, error) {
		if name == "gh" {
			t.Error("asked GitHub about a detached HEAD")
		}
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "no branch is checked out") {
		t.Fatalf("err = %v, want a detached HEAD refused", err)
	}
}

func TestDefaultBaseNeedsAnAnswer(t *testing.T) {
	for name, api := range map[string]func() (string, error){
		"no default branch": func() (string, error) { return "", nil },
		"refused":           func() (string, error) { return "", fmt.Errorf("HTTP 403") },
	} {
		read := func(command string, _ ...string) (string, error) {
			if command == "git" {
				return "", nil // no gh-merge-base
			}
			return api()
		}
		if base, err := defaultBase("o/r", "feat/x", read); err == nil {
			t.Errorf("%s: base = %q, want an error", name, base)
		}
	}
}

func TestRESTStateCalls(t *testing.T) {
	for verb, state := range map[string]string{"close": "closed", "reopen": "open"} {
		for _, target := range []string{"7", "#7", "https://github.com/vbonnet/dear-agent/pull/7"} {
			got, err := restStateCalls(verb, []string{target, "--comment", "why"}, fakeReader(testHead))
			if err != nil {
				t.Fatal(err)
			}
			want := [][]string{
				{"api", "-X", "POST", "repos/vbonnet/dear-agent/issues/7/comments", "-f", "body=why", "--silent"},
				{"api", "-X", "PATCH", "repos/vbonnet/dear-agent/pulls/7", "-f", "state=" + state, "--jq", ".html_url"},
			}
			if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
				t.Fatalf("%s %s = %q\nwant %q", verb, target, got, want)
			}
		}
	}
	for _, args := range [][]string{{"--comment", "why"}, {"my-branch", "--comment", "why"}, {"7", "8", "--comment", "why"}} {
		if calls, err := restStateCalls("close", args, fakeReader(testHead)); err == nil {
			t.Fatalf("restStateCalls(%q) = %q, want an error", args, calls)
		}
	}
}

func TestRESTStateCallsRefuse(t *testing.T) {
	for want, args := range map[string][]string{
		"--delete-branch is not supported": {"7", "--comment", "why", "--delete-branch"},
		"needs a value":                    {"7", "--comment"},
		"not owner/name":                   {"7", "--comment", "why", "--repo", "a/b/../c"},
	} {
		if calls, err := restStateCalls("close", args, fakeReader(testHead)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("restStateCalls(%q) = %q, %v, want %q", args, calls, err, want)
		}
	}
}

// A cloud session must carry the same trace as any other, and must stop at the
// first call that fails.
func TestExecGhInCloudSession(t *testing.T) {
	const answer = `case "$3 $4" in PATCH*|*/pulls) echo https://github.com/vbonnet/dear-agent/pull/7;; esac`
	existing := []string{"https://github.com/vbonnet/dear-agent/pull/7", "--comment", "why"}
	for _, tc := range []struct {
		name, verb, script, wantErr string
		args                        []string
		wantCalls                   int
	}{
		{"closes after commenting", "close", answer, "", existing, 2},
		{"reopens after commenting", "reopen", answer, "", existing, 2},
		{"does not close when the comment fails", "close", `exit 1`, "gh pr close failed", existing, 1},
		{"creates a draft", "create", answer, "",
			[]string{"--title", "T", "--body", "why", "--draft", "--repo", "vbonnet/dear-agent", "--head", "feat/x", "--base", "main"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			script := "#!/bin/sh\necho \"call $*\" >> " + log + "\n" + tc.script + "\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CLAUDE_CODE_REMOTE", "true")
			req := &safepr.Request{
				Verb:    tc.verb,
				Session: &safepr.Session{ID: "the-session", ProjectPath: "/p/the-project"},
				GhArgs:  tc.args,
			}
			outcome, err := execGh(context.Background(), req, 30*time.Second, false, nil)
			if tc.wantErr == "" && (err != nil || outcome.prURL == "") {
				t.Fatalf("outcome = %#v, err = %v", outcome, err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), "call "); got != tc.wantCalls {
				t.Fatalf("made %d calls, want %d:\n%s", got, tc.wantCalls, data)
			}
			if !strings.Contains(string(data), "Wayfinder-Session: the-session") {
				t.Fatalf("no Wayfinder trace:\n%s", data)
			}
		})
	}
}

func TestCheckRepoSlug(t *testing.T) {
	for _, repo := range []string{"o/r", "vbonnet/dear-agent", "o/.github", "o/r.js"} {
		if err := checkRepoSlug(repo); err != nil {
			t.Errorf("%q refused: %v", repo, err)
		}
	}
	for _, repo := range []string{"", "o", "o/", "/r", "./r", "../r", "o/.", "o/..", "../..", "a/b/c", "o/r?x"} {
		if err := checkRepoSlug(repo); err == nil {
			t.Errorf("%q accepted", repo)
		}
	}
	calls, err := restStateCalls("close", []string{"https://github.com/o/../pull/7", "--comment", "why"}, fakeReader(testHead))
	if err == nil {
		t.Errorf("a pull request URL with .. gave %q", calls)
	}
}

// SAFE-PR-22: what REST cannot carry stops the request before the preflight.
func TestRunRefusesUnsupportedFlagBeforePreflight(t *testing.T) {
	bypassCreateWorktreeProtection(t)
	captureSafePRAudits(t)
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	dir := t.TempDir()
	writeWayfinderStatus(t, dir, "test-session", "in-progress")
	preflight, github := runPreflightFull, executeGitHub
	t.Cleanup(func() { runPreflightFull, executeGitHub = preflight, github })
	runPreflightFull = func(string, *safepr.WorktreeTransaction) error {
		t.Error("the preflight ran")
		return nil
	}
	executeGitHub = func(context.Context, *safepr.Request, time.Duration, bool, *safepr.WorktreeTransaction) (githubExecution, error) {
		t.Error("GitHub was called")
		return githubExecution{}, nil
	}
	err := runContext(context.Background(), []string{"create", "--wayfinder", dir, "--title", "t", "--draft", "--reviewer", "x"})
	if err == nil || !strings.Contains(err.Error(), "--reviewer is not supported") {
		t.Fatalf("runContext() = %v, want the flag refused", err)
	}
}

func TestHeadSHAInCloudSession(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$*\" = \"api repos/o/r/pulls/7 --jq .head.sha\" ] && echo " + testHead + "\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	if got := ghHeadSHA(context.Background(), "o/r", "7", nil); got != testHead {
		t.Fatalf("ghHeadSHA() = %q, want %q", got, testHead)
	}
}

// Each session has to run its own gate, in order, and nothing else.
func TestPreflightTargetsBySession(t *testing.T) {
	for remote, want := range map[string]string{"": "preflight-full\n", "true": "preflight\ntest-affected\n"} {
		dir := t.TempDir()
		makefile := "preflight preflight-full test-affected:\n\t@echo $@ >> ran\n"
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CLAUDE_CODE_REMOTE", remote)
		args := append([]string{"-C", dir}, preflightTargets()...)
		if out, err := exec.Command("make", args...).CombinedOutput(); err != nil {
			t.Fatalf("make %q: %v\n%s", args, err, out)
		}
		ran, err := os.ReadFile(filepath.Join(dir, "ran"))
		if err != nil || string(ran) != want {
			t.Fatalf("CLAUDE_CODE_REMOTE=%q ran %q (%v), want %q", remote, ran, err, want)
		}
	}
}
