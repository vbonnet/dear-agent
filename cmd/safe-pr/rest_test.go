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
	case "git config --list -z":
		return "core.bare\nfalse\x00remote.origin.url\nhttps://github.com/vbonnet/dear-agent.git\x00", nil
	case "git remote get-url origin":
		return "https://github.com/vbonnet/dear-agent.git", nil
	case "gh api repos/vbonnet/dear-agent/pulls/7 --jq .number", "gh api repos/o/r/pulls/7 --jq .number", "gh api repos/o/other/pulls/7 --jq .number":
		return "7", nil
	default:
		return "", fmt.Errorf("unexpected command %q", call)
	}
}

func TestRESTStateCalls(t *testing.T) {
	tests := []struct {
		name, ghRepo, repo string
		args               []string
	}{
		{"number", "", "vbonnet/dear-agent", []string{"7", "--comment", "why"}},
		{"number with its sign", "", "vbonnet/dear-agent", []string{"#7", "--comment", "why"}},
		{"address", "o/other", "vbonnet/dear-agent", []string{"https://github.com/vbonnet/dear-agent/pull/7", "--comment", "why"}},
		{"inline value", "", "vbonnet/dear-agent", []string{"7", "--comment=why"}},
		{"short flags", "o/other", "o/r", []string{"-c", "why", "-R", "o/r", "7"}},
		{"GH_REPO before origin", "o/other", "o/other", []string{"7", "--comment", "why"}},
	}
	for verb, state := range map[string]string{"close": "closed", "reopen": "open"} {
		for _, tc := range tests {
			t.Run(verb+" by "+tc.name, func(t *testing.T) {
				t.Setenv("GH_REPO", tc.ghRepo)
				got, err := restStateCalls(verb, tc.args, fakeReader)
				if err != nil {
					t.Fatal(err)
				}
				want := [][]string{
					{"api", "-X", "POST", "repos/" + tc.repo + "/issues/7/comments", "-f", "body=why", "--silent"},
					{"api", "-X", "PATCH", "repos/" + tc.repo + "/pulls/7", "-f", "state=" + state, "--jq", ".html_url"},
				}
				if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
					t.Fatalf("calls = %q\nwant %q", got, want)
				}
			})
		}
	}
}

func TestRESTStateCallsRefuse(t *testing.T) {
	const notANumber = "is not a pull request number or URL"
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"needs one pull request number or URL", []string{"--comment", "why"}},
		{"needs one pull request number or URL", []string{"7", "8", "--comment", "why"}},
		{notANumber, []string{"my-branch", "--comment", "why"}},
		{notANumber, []string{"+7", "--comment", "why"}},
		{notANumber, []string{"007", "--comment", "why"}},
		{notANumber, []string{"https://github.com/o/r/pull/007", "--comment", "why"}},
		{notANumber, []string{"https://mygithub.com/o/r/pull/7", "--comment", "why"}},
		{"--delete-branch is not supported", []string{"7", "--comment", "why", "--delete-branch"}},
		{"-- is not supported", []string{"--comment", "why", "--", "7"}},
		{"needs a value", []string{"7", "--comment"}},
		{"-cwhy is not supported", []string{"7", "-cwhy"}},
		{"not owner/name", []string{"7", "--comment", "why", "--repo", "a/b/../c"}},
		{"not owner/name", []string{"7", "--comment", "why", "--repo", "github.com/o/r"}},
		{"not owner/name", []string{"7", "--comment", "why", "--repo", "o/r/"}},
		{"--repo is empty", []string{"7", "--comment", "why", "--repo="}},
		{"-R is empty", []string{"7", "--comment", "why", "-R", ""}},
		{"finding pull request #404", []string{"404", "--comment", "why"}}, // an issue, say
	} {
		if calls, err := restStateCalls("close", tc.args, fakeReader); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("restStateCalls(%q) = %q, %v, want %q", tc.args, calls, err, tc.want)
		}
	}
}

// A cloud session must carry the same trace as any other, and must stop at the
// first call that fails.
func TestExecGhInCloudSession(t *testing.T) {
	const answer = `case "$3 $4" in PATCH*) echo https://github.com/vbonnet/dear-agent/pull/7;; "--jq .number") echo 7;; esac`
	const failOn = `case "$3 $4" in "--jq .number") echo 7;; %s*) exit 1;; esac`
	existing := []string{"https://github.com/vbonnet/dear-agent/pull/7", "--comment", "why"}
	for _, tc := range []struct {
		name, verb, script, wantErr string
		args                        []string
		wantCalls                   int
	}{
		{"closes after commenting", "close", answer, "", existing, 3},
		{"reopens after commenting", "reopen", answer, "", existing, 3},
		{"does not close when the comment fails", "close", fmt.Sprintf(failOn, "POST"), "gh pr close failed", existing, 2},
		{"says so when only the comment went through", "close", fmt.Sprintf(failOn, "PATCH"), "gh pr close failed", existing, 3},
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

func TestCloudSessionStaysOnGitHub(t *testing.T) {
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	req := &safepr.Request{Verb: "close", Session: &safepr.Session{ID: "s"}, GhArgs: []string{"https://github.com/o/r/pull/7", "--comment", "why"}}
	for _, host := range []string{"", "github.com"} {
		t.Setenv("GH_HOST", host)
		if err := checkCloudRequest(context.Background(), req); err != nil {
			t.Errorf("GH_HOST=%q: %v", host, err)
		}
	}
	t.Setenv("GH_HOST", "github.example.com")
	if err := checkCloudRequest(context.Background(), req); err == nil || !strings.Contains(err.Error(), "GH_HOST") {
		t.Errorf("checkCloudRequest() = %v, want another host refused", err)
	}
	if calls, err := githubCalls(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "GH_HOST") {
		t.Errorf("githubCalls() = %q, %v, want another host refused", calls, err)
	}
}

func TestRESTRepoWhereGhTakesAnother(t *testing.T) {
	const origin, upstream = "remote.origin.url\nhttps://github.com/vbonnet/dear-agent.git\x00", "remote.upstream.url\nhttps://github.com/o/r.git\x00"
	for _, tc := range []struct{ name, config, flag, want string }{
		{"origin alone", origin, "", ""},
		{"origin with two addresses", origin + origin, "", ""},
		{"origin chosen over another", origin + upstream + "remote.origin.gh-resolved\nbase\x00", "", ""},
		{"another remote", origin + upstream, "", "more than one remote"},
		{"another remote chosen", origin + upstream + "remote.upstream.gh-resolved\nbase\x00", "", "another default repository"},
		{"a repository without a remote chosen", origin + "remote.origin.gh-resolved\no/r\x00", "", "another default repository"},
		{"named by flag", origin + upstream, "vbonnet/dear-agent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GH_REPO", "")
			repo, err := restRepo(tc.flag, func(name string, args ...string) (string, error) {
				if len(args) > 0 && args[0] == "config" {
					return tc.config, nil
				}
				return fakeReader(name, args...)
			})
			if tc.want == "" && (err != nil || repo != "vbonnet/dear-agent") {
				t.Errorf("restRepo() = %q, %v", repo, err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("restRepo() = %q, %v, want %q", repo, err, tc.want)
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

// SAFE-PR-22: what REST cannot carry stops the request before the preflight and
// before GitHub hears of it.
func TestRunRefusesBeforePreflight(t *testing.T) {
	bypassCreateWorktreeProtection(t)
	audits := captureSafePRAudits(t)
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
	for want, args := range map[string][]string{
		"cannot open a pull request yet": {"create", "--wayfinder", dir, "--title", "t", "--draft"},
		"--web is not supported":         {"close", "--wayfinder", dir, "7", "--comment", "why", "--web"},
	} {
		if err := runContext(context.Background(), args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("runContext(%q) = %v, want %q", args, err, want)
		}
	}
	if len(*audits) != 0 {
		t.Errorf("audits = %+v, want none for a request that never started", *audits)
	}
}

// A close or reopen leaves the same audit record in a cloud session as anywhere
// else, also when GitHub refuses it, and looks the pull request up once.
func TestRunAuditsCloudState(t *testing.T) {
	bypassCreateWorktreeProtection(t)
	const address = "https://github.com/vbonnet/dear-agent/pull/7"
	for _, tc := range []struct {
		name, verb, found, patch string
		wantExit                 int
		wantCalls                []string
	}{
		{"close", "close", "7", "echo " + address, 0, []string{"lookup", "POST", "PATCH"}},
		{"reopen", "reopen", "7", "echo " + address, 0, []string{"lookup", "POST", "PATCH"}},
		{"close refused after the comment", "close", "7", "exit 1", 1, []string{"lookup", "POST", "PATCH"}},
		{"another pull request answers", "reopen", "8", "echo " + address, 1, []string{"lookup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audits := captureSafePRAudits(t)
			dir := t.TempDir()
			writeWayfinderStatus(t, dir, "test-session", "in-progress")
			log := filepath.Join(dir, "log")
			script := "#!/bin/sh\ncase \"$3 $4\" in\n\"--jq .number\") echo lookup >> '" + log + "'; echo " + tc.found +
				";;\nPOST*) echo POST >> '" + log + "';;\nPATCH*) echo PATCH >> '" + log + "'; " + tc.patch + ";;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CLAUDE_CODE_REMOTE", "true")
			err := runContext(context.Background(), []string{tc.verb, "--wayfinder", dir, address, "--comment", "why"})
			if (err == nil) != (tc.wantExit == 0) {
				t.Errorf("runContext() = %v", err)
			}
			calls, err := os.ReadFile(log)
			if err != nil || !slices.Equal(strings.Fields(string(calls)), tc.wantCalls) {
				t.Errorf("calls = %q, %v, want %q", calls, err, tc.wantCalls)
			}
			if len(*audits) != 1 {
				t.Fatalf("audits = %+v, want one", *audits)
			}
			got := (*audits)[0]
			if got.Verb != tc.verb || (got.ExitCode == 0) != (tc.wantExit == 0) || (got.Error == "") != (tc.wantExit == 0) || got.SessionID != "test-session" {
				t.Errorf("audit = %+v", got)
			}
		})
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
