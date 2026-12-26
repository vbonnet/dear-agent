package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/internal/safepr"
)

// runCreate runs safe-pr create against a fake GitHub and returns the
// arguments it would have sent, or nil when nothing was sent.
func runCreate(t *testing.T, args ...string) ([]string, error) {
	t.Helper()
	bypassCreateWorktreeProtection(t)
	captureSafePRAudits(t)
	t.Setenv("WAYFINDER_PROJECT_DIR", "")
	dir := t.TempDir()
	writeWayfinderStatus(t, dir, "risk-session", "in-progress")
	original := executeGitHub
	t.Cleanup(func() { executeGitHub = original })
	var sent []string
	executeGitHub = func(_ context.Context, req *safepr.Request, _ time.Duration, _ bool, _ *safepr.WorktreeTransaction) (githubExecution, error) {
		sent = req.StampedArgs()
		return githubExecution{}, nil
	}
	err := run(append([]string{"create", "--wayfinder", dir, "--skip-preflight", "--title", "t"}, args...))
	return sent, err
}

func TestRun_CreateRiskTier(t *testing.T) {
	const critical = "internal/mergeloop/classify.go"
	cases := map[string]struct {
		paths   []string
		listErr error
		args    []string
		refused string
		stamped string
	}{
		"routine opens ready":        {paths: []string{"README.md"}, stamped: "Risk-Tier: routine\n"},
		"critical needs a draft":     {paths: []string{"README.md", critical}, refused: critical},
		"critical opens as a draft":  {paths: []string{critical}, args: []string{"--draft"}, stamped: "Risk-Tier: critical (touches sensitive path " + critical},
		"unlisted paths are treated": {listErr: errors.New("no such ref"), refused: "no such ref"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			changePaths(t, tc.listErr, tc.paths...)
			sent, err := runCreate(t, tc.args...)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) || !strings.Contains(err.Error(), "Add --draft") {
					t.Fatalf("err = %v, want a refusal naming %q and --draft", err, tc.refused)
				}
				if sent != nil {
					t.Fatalf("GitHub was called after a refusal: %v", sent)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if body := strings.Join(sent, "\n"); !strings.Contains(body, tc.stamped) {
				t.Errorf("sent %q, want it to contain %q", body, tc.stamped)
			}
		})
	}
}

func TestChangedPathsListsBothSidesOfARename(t *testing.T) {
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "main")
	write := func(name, content string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) {
		gittest.Run(t, dir, "add", "-A")
		gittest.Run(t, dir, "commit", "-q", "-m", message)
	}
	write("auth/token.go", strings.Repeat("package auth\n", 20))
	commit("base")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	gittest.Run(t, dir, "checkout", "-q", "-b", "topic")
	gittest.Run(t, dir, "mv", "auth/token.go", "plain name.go")
	commit("move it")
	gittest.Run(t, dir, "checkout", "-q", "main")
	write("later.go", "package later\n")
	commit("main moved on")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")

	want := []string{"auth/token.go", "plain name.go"}
	got, err := changedPaths(t.Context(), dir, []string{"--title", "--head", "--head", "vbonnet:topic"})
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("changedPaths() = %q, %v, want %q", got, err, want)
	}
	gittest.Run(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/trunk", "main")
	gittest.Run(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if got, err := changedPaths(t.Context(), dir, []string{"--head", "topic"}); err != nil || !slices.Equal(got, want) {
		t.Errorf("default branch trunk: changedPaths() = %q, %v, want %q", got, err, want)
	}
	if _, err := changedPaths(t.Context(), dir, []string{"-B", "absent"}); err == nil || !strings.Contains(err.Error(), "origin/absent") {
		t.Errorf("missing base: err = %v, want it named", err)
	}
}

func TestFlagValue(t *testing.T) {
	cases := map[string]struct {
		args []string
		want string
	}{
		"absent":              {[]string{"--title", "t"}, ""},
		"split":               {[]string{"--base", "develop"}, "develop"},
		"short":               {[]string{"-B", "develop"}, "develop"},
		"inline":              {[]string{"--base=develop"}, "develop"},
		"last wins":           {[]string{"--base", "a", "--base=b"}, "b"},
		"another flag's text": {[]string{"--body", "--base", "x"}, ""},
	}
	for name, tc := range cases {
		if got := flagValue(tc.args, "--base", "-B"); got != tc.want {
			t.Errorf("%s: flagValue(%q) = %q, want %q", name, tc.args, got, tc.want)
		}
	}
}
