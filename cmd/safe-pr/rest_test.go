package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/safepr"
)

const testHead = "0123456789012345678901234567890123456789"

// fakeReader answers the read-only commands the REST route makes.
func fakeReader(name string, args ...string) (string, error) {
	switch call := name + " " + strings.Join(args, " "); call {
	case "git remote get-url origin":
		return "https://github.com/vbonnet/dear-agent.git", nil
	default:
		return "", fmt.Errorf("unexpected command %q", call)
	}
}

func TestRESTStateCalls(t *testing.T) {
	for verb, state := range map[string]string{"close": "closed", "reopen": "open"} {
		for _, target := range []string{"7", "#7", "https://github.com/vbonnet/dear-agent/pull/7"} {
			got, err := restStateCalls(verb, []string{target, "--comment", "why"}, fakeReader)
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
		if calls, err := restStateCalls("close", args, fakeReader); err == nil {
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
		if calls, err := restStateCalls("close", args, fakeReader); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("restStateCalls(%q) = %q, %v, want %q", args, calls, err, want)
		}
	}
}

// A cloud session must carry the same trace as any other, and must stop at the
// first call that fails.
func TestExecGhInCloudSession(t *testing.T) {
	const answer = `case "$3 $4" in PATCH*) echo https://github.com/vbonnet/dear-agent/pull/7;; esac`
	existing := []string{"https://github.com/vbonnet/dear-agent/pull/7", "--comment", "why"}
	for _, tc := range []struct {
		name, verb, script, wantErr string
		args                        []string
		wantCalls                   int
	}{
		{"closes after commenting", "close", answer, "", existing, 2},
		{"reopens after commenting", "reopen", answer, "", existing, 2},
		{"does not close when the comment fails", "close", `exit 1`, "gh pr close failed", existing, 1},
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
	calls, err := restStateCalls("close", []string{"https://github.com/o/../pull/7", "--comment", "why"}, fakeReader)
	if err == nil {
		t.Errorf("a pull request URL with .. gave %q", calls)
	}
}

// SAFE-PR-22: what REST cannot carry stops the request before the preflight.
func TestRunRefusesBeforePreflight(t *testing.T) {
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
	err := runContext(context.Background(), []string{"create", "--wayfinder", dir, "--title", "t", "--draft"})
	if err == nil || !strings.Contains(err.Error(), "cannot open a pull request yet") {
		t.Fatalf("runContext() = %v, want the request refused", err)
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
