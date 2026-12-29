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

// fakeReader answers the read-only commands the REST route makes. pushed is the
// commit GitHub has for feat/x.
func fakeReader(pushed string) lineReader {
	return func(name string, args ...string) (string, error) {
		switch call := name + " " + strings.Join(args, " "); call {
		case "git config --list -z":
			return "core.bare\nfalse\x00remote.origin.url\nhttps://github.com/vbonnet/dear-agent.git\x00", nil
		case "git remote get-url origin":
			return "https://github.com/vbonnet/dear-agent.git", nil
		case "gh api repos/vbonnet/dear-agent/pulls/7 --jq .number", "gh api repos/o/r/pulls/7 --jq .number", "gh api repos/o/other/pulls/7 --jq .number":
			return "7", nil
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
			switch pushed {
			case "":
				return "", fmt.Errorf("gh: No commit found for SHA: heads/feat/x (HTTP 422)")
			case "refused":
				return "", fmt.Errorf("gh: Forbidden (HTTP 403)")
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
		{"a branch GitHub does not answer about", "refused", "asking GitHub for branch feat/x", []string{"--title", "T", "--draft"}},
		{"an empty title", testHead, "--title is empty", []string{"--title", "", "--draft"}},
		{"a blank title", testHead, "--title is empty", []string{"--title= \t", "--draft"}},
		{"an empty repository", testHead, "--repo is empty", []string{"--title", "T", "--draft", "--repo="}},
		{"an empty base", testHead, "-B is empty", []string{"--title", "T", "--draft", "-B", ""}},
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
				got, err := restStateCalls(verb, tc.args, fakeReader(testHead))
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
		if calls, err := restStateCalls("close", tc.args, fakeReader(testHead)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("restStateCalls(%q) = %q, %v, want %q", tc.args, calls, err, tc.want)
		}
	}
}

// A cloud session must carry the same trace as any other, and must stop at the
// first call that fails.
func TestExecGhInCloudSession(t *testing.T) {
	const answer = `case "$3 $4" in PATCH*|*/pulls) echo https://github.com/vbonnet/dear-agent/pull/7;; "--jq .number") echo 7;; esac`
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
				return fakeReader(testHead)(name, args...)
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
	calls, err := restStateCalls("close", []string{"https://github.com/o/../pull/7", "--comment", "why"}, fakeReader(testHead))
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
		"--reviewer is not supported": {"create", "--wayfinder", dir, "--title", "t", "--draft", "--reviewer", "x"},
		"--web is not supported":      {"close", "--wayfinder", dir, "7", "--comment", "why", "--web"},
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

// Each session has to run its own gate, in order, and nothing else, and a
// failure has to name the gate that ran.
func TestPreflightBySession(t *testing.T) {
	for _, tc := range []struct{ remote, fail, ran, message string }{
		{"", "", "preflight-full\n", ""},
		{"true", "", "preflight\ntest-affected\n", ""},
		{"", "preflight-full", "preflight-full\n", "preflight-full failed"},
		{"true", "preflight", "preflight\n", "preflight and test-affected failed"},
		{"true", "test-affected", "preflight\ntest-affected\n", "preflight and test-affected failed"},
	} {
		dir := t.TempDir()
		makefile := "preflight preflight-full test-affected:\n\t@echo $@ >> ran\n\t@[ $@ != \"" + tc.fail + "\" ]\n"
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CLAUDE_CODE_REMOTE", tc.remote)
		out, err := preflightCommand(dir).CombinedOutput()
		if (err == nil) != (tc.message == "") {
			t.Fatalf("remote %q, %q failing: %v\n%s", tc.remote, tc.fail, err, out)
		}
		if err != nil {
			if got := describePreflightFailure("", err).Error(); !strings.HasPrefix(got, tc.message) {
				t.Errorf("remote %q, %q failing: message = %q, want %q", tc.remote, tc.fail, got, tc.message)
			}
		}
		ran, err := os.ReadFile(filepath.Join(dir, "ran"))
		if err != nil || string(ran) != tc.ran {
			t.Errorf("remote %q, %q failing: ran %q (%v), want %q", tc.remote, tc.fail, ran, err, tc.ran)
		}
	}
}
