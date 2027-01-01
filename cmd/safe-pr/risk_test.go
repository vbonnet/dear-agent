package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/internal/safepr"
)

// runCreate runs safe-pr create against a fake GitHub and a preflight that only
// counts. It returns the arguments it would have sent, or nil when nothing was
// sent, and how often the preflight ran.
func runCreate(t *testing.T, args ...string) (sent []string, preflights int, err error) {
	t.Helper()
	bypassCreateWorktreeProtection(t)
	captureSafePRAudits(t)
	t.Setenv("WAYFINDER_PROJECT_DIR", "")
	dir := t.TempDir()
	writeWayfinderStatus(t, dir, "risk-session", "in-progress")
	original, originalPreflight := executeGitHub, runPreflightFull
	t.Cleanup(func() { executeGitHub, runPreflightFull = original, originalPreflight })
	runPreflightFull = func(string, *safepr.WorktreeTransaction) error {
		preflights++
		return nil
	}
	executeGitHub = func(_ context.Context, req *safepr.Request, _ time.Duration, _ bool, _ *safepr.WorktreeTransaction) (githubExecution, error) {
		sent = req.StampedArgs()
		return githubExecution{}, nil
	}
	err = run(append([]string{"create", "--wayfinder", dir, "--title", "t"}, args...))
	return sent, preflights, err
}

func TestRun_CreateRiskTier(t *testing.T) {
	const critical = "internal/mergeloop/classify.go"
	cases := map[string]struct {
		paths   []string
		args    []string
		refused string
		stamped string
	}{
		"routine opens ready":            {paths: []string{"README.md"}, stamped: "Risk-Tier: routine\n"},
		"critical needs a draft":         {paths: []string{"README.md", critical}, refused: critical},
		"critical opens as a draft":      {paths: []string{critical}, args: []string{"--draft"}, stamped: "Risk-Tier: critical (touches sensitive path " + critical},
		"unavailable base needs a draft": {args: []string{"--base", "missing"}, refused: "origin/missing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Chdir(riskBranch(t, tc.paths...))
			sent, preflights, err := runCreate(t, tc.args...)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) || !strings.Contains(err.Error(), "Add --draft") {
					t.Fatalf("err = %v, want a refusal naming %q and --draft", err, tc.refused)
				}
				if sent != nil || preflights != 0 {
					t.Fatalf("after a refusal, GitHub got %v and the preflight ran %d times", sent, preflights)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if preflights != 1 {
				t.Errorf("the preflight ran %d times, want once", preflights)
			}
			if body := strings.Join(sent, "\n"); !strings.Contains(body, tc.stamped) {
				t.Errorf("sent %q, want it to contain %q", body, tc.stamped)
			}
		})
	}
}

// renameRepo builds a repository whose topic branch moves a file out of auth/,
// while main gains an unrelated commit afterwards.
func renameRepo(t *testing.T) (dir string, want []string) {
	t.Helper()
	dir = t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "main")
	gittest.Run(t, dir, "remote", "add", "origin", "git@github.com:vbonnet/dear-agent.git")
	commitFile := func(name, content string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, dir, "add", "-A")
		gittest.Run(t, dir, "commit", "-q", "-m", name)
	}
	commitFile("auth/token.go", strings.Repeat("package auth\n", 20))
	gittest.Run(t, dir, "checkout", "-q", "-b", "topic")
	gittest.Run(t, dir, "mv", "auth/token.go", "plain name.go")
	gittest.Run(t, dir, "commit", "-q", "-m", "move it")
	gittest.Run(t, dir, "checkout", "-q", "main")
	commitFile("docs/later.md", "later\n")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "main")
	gittest.Run(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/topic", "topic")
	gittest.Run(t, dir, "checkout", "-q", "topic")
	return dir, []string{"auth/token.go", "plain name.go"}
}

func TestChangedPathsCoversTheWholePullRequest(t *testing.T) {
	trunk := func(remote string) [][]string {
		prefix := "refs/remotes/" + remote + "/"
		return [][]string{
			{"update-ref", "-d", "refs/remotes/origin/main"},
			{"update-ref", prefix + "trunk", "main"},
		}
	}
	upstream := append(trunk("fork"), []string{"remote", "add", "fork", "https://github.com/Other/Fork.git"})
	// The local and origin branches named patch change nothing, so only the
	// contributor's own branch gives the right answer.
	contributor := [][]string{
		{"branch", "patch", "main"},
		{"update-ref", "refs/remotes/origin/patch", "main"},
		{"update-ref", "refs/remotes/contributor/patch", "topic"},
		{"remote", "add", "contributor", "https://github.com/Someone/dear-agent.git"},
	}
	// The change is already on origin/main, so only the other host's branch
	// gives the right answer.
	enterprise := [][]string{
		{"remote", "add", "work", "https://github.example.com/vbonnet/dear-agent"},
		{"update-ref", "refs/remotes/work/trunk", "main"},
		{"symbolic-ref", "refs/remotes/work/HEAD", "refs/remotes/work/trunk"},
		{"update-ref", "refs/remotes/origin/main", "topic"},
		{"config", "remote.origin.gh-resolved", "base"},
	}
	// upstream already has the change and comes before origin, but gh skips
	// remotes it isn't signed in to.
	mirror := func(url string) [][]string {
		return [][]string{
			{"remote", "add", "upstream", url},
			{"update-ref", "refs/remotes/upstream/main", "topic"},
			{"symbolic-ref", "refs/remotes/upstream/HEAD", "refs/remotes/upstream/main"},
		}
	}
	cases := map[string]struct {
		setup   [][]string
		subdir  string
		args    []string
		ghHost  string
		ghRepo  string
		wantErr string // empty means both sides of the rename are listed
	}{
		"current branch":           {},
		"head after another value": {args: []string{"--title", "--head", "--head", "vbonnet:topic"}},
		"relative diffs, subdirectory": {
			setup: [][]string{{"config", "diff.relative", "true"}, {"checkout", "-q", "main"}}, subdir: "docs", args: []string{"-Htopic"},
		},
		"default branch":             {setup: append(trunk("origin"), []string{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk"})},
		"base in one word":           {setup: trunk("origin"), args: []string{"-dBtrunk"}},
		"base with equals":           {setup: trunk("origin"), args: []string{"-B=trunk"}},
		"configured base":            {setup: append(trunk("origin"), []string{"config", "branch.topic.gh-merge-base", "trunk"})},
		"named repository":           {setup: upstream, args: []string{"-Rother/fork", "--base", "trunk"}},
		"default repo":               {setup: append(upstream, []string{"config", "remote.fork.gh-resolved", "base"}), args: []string{"--base", "trunk"}},
		"head as published":          {setup: [][]string{{"branch", "stale", "main"}, {"update-ref", "refs/remotes/origin/stale", "topic"}}, args: []string{"--head", "stale"}},
		"head from a fork":           {setup: contributor, args: []string{"--head", "someone:patch"}},
		"fork configured base":       {setup: append(append(contributor, trunk("origin")...), []string{"config", "branch.patch.gh-merge-base", "trunk"}), args: []string{"--head", "someone:patch"}},
		"named head configured base": {setup: append(trunk("origin"), []string{"config", "branch.topic.gh-merge-base", "trunk"}), args: []string{"--head", "topic"}},
		"no remotes":                 {setup: [][]string{{"remote", "remove", "origin"}}, wantErr: "no Git remotes configured"},
		"malformed resolution":       {setup: [][]string{{"config", "remote.origin.gh-resolved", "other"}}, wantErr: "remote.origin.gh-resolved"},
		"unpublished head":           {setup: [][]string{{"branch", "local", "main"}}, args: []string{"--head", "local"}, wantErr: "local isn't known here as a pushed branch"},
		"unknown fork":               {setup: contributor[:3], args: []string{"--head", "someone:patch"}, wantErr: "no Git remote here points at github.com/someone/dear-agent"},
		"fork's other repo":          {setup: append(contributor[:3:3], []string{"remote", "add", "contributor", "https://github.com/someone/other.git"}), args: []string{"--head", "someone:patch"}, wantErr: "no Git remote here points at github.com/someone/dear-agent"},
		"named host":                 {setup: append(trunk("work"), []string{"remote", "add", "work", "https://github.example.com/vbonnet/dear-agent"}), args: []string{"-R", "github.example.com/vbonnet/dear-agent", "-Btrunk"}},
		"host from environment":      {setup: enterprise, ghHost: "GitHub.example.com"},
		"no remote on that host":     {setup: enterprise, ghHost: "other.example.com", wantErr: "GH_HOST other.example.com"},
		"default elsewhere":          {setup: append(trunk("work"), []string{"remote", "add", "work", "ssh://git@ssh.github.com:443/Other/Fork.git"}, []string{"config", "remote.origin.gh-resolved", "other/fork"}), args: []string{"-Btrunk"}},
		"another host":               {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), wantErr: "github.com and gitlab.com"},
		"another host, one named":    {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), ghHost: "github.com"},
		"named, on another host":     {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), args: []string{"-R", "vbonnet/dear-agent"}, wantErr: "github.com and gitlab.com"},
		"GH_REPO, on another host":   {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), ghRepo: "vbonnet/dear-agent", wantErr: "github.com and gitlab.com"},
		"named with its host":        {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), args: []string{"-R", "github.com/vbonnet/dear-agent"}},
		"GH_REPO with its host":      {setup: mirror("https://gitlab.com/vbonnet/dear-agent.git"), ghRepo: "https://github.com/vbonnet/dear-agent"},
		"local path remote":          {setup: mirror("/srv/backup/dear-agent.git")},
		"relative path remote":       {setup: mirror("../backup.git")},
		"relative path, named":       {setup: mirror("vbonnet/dear-agent"), args: []string{"-R", "vbonnet/dear-agent"}},
		"push address only":          {setup: append(trunk("fork"), []string{"remote", "add", "fork", "/srv/mirror.git"}, []string{"remote", "set-url", "--push", "fork", "https://github.com/other/fork"}), args: []string{"-Rother/fork", "-Btrunk"}},
		"shortened address":          {setup: append(trunk("fork"), []string{"config", "url.https://github.com/.insteadOf", "gh:"}, []string{"remote", "add", "fork", "gh:other/fork"}), args: []string{"-Rother/fork", "-Btrunk"}},
		"no remote gh can use":       {setup: [][]string{{"remote", "set-url", "origin", "/srv/backup/dear-agent.git"}}, wantErr: "no Git remote here is a GitHub repository"},
		"only remote":                {setup: [][]string{{"remote", "rename", "origin", "work"}}},
		"no clear remote":            {setup: [][]string{{"remote", "rename", "origin", "work"}, {"remote", "add", "home", "https://github.com/other/fork"}}, wantErr: "gh repo set-default"},
		"unknown default":            {setup: [][]string{{"symbolic-ref", "-d", "refs/remotes/origin/HEAD"}}, wantErr: "git remote set-head origin --auto"},
		"missing base":               {args: []string{"-B", "absent"}, wantErr: "origin/absent"},
		"unknown repo":               {args: []string{"--repo", "other/fork"}, wantErr: "no Git remote here points at other/fork"},
		"unknown flag":               {args: []string{"--surprise"}, wantErr: "--surprise"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GH_REPO", tc.ghRepo)
			t.Setenv("GH_HOST", tc.ghHost)
			dir, want := renameRepo(t)
			for _, args := range tc.setup {
				gittest.Run(t, dir, args...)
			}
			got, err := changedPaths(t.Context(), filepath.Join(dir, tc.subdir), tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("err = %v, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("changedPaths(%q) = %q, %v, want %q", tc.args, got, err, want)
			}
		})
	}
}

func TestRepoID(t *testing.T) {
	t.Setenv("GH_HOST", "")
	addresses := map[string]string{
		"https://www.github.com/Owner/Repo.git/": "github.com/owner/repo",
		"https://user@github.com/owner/repo.git": "github.com/owner/repo",
		"git@github.com:owner/repo.git":          "github.com/owner/repo",
		"ssh://git@ghe.example:2222/owner/repo":  "ghe.example/owner/repo",
		"https://ghe.example/group/owner/repo":   "",
		"file:///owner/repo":                     "",
	}
	for address, want := range addresses {
		if got := remoteID(address); got != want {
			t.Errorf("remoteID(%q) = %q, want %q", address, got, want)
		}
		if got := repoID(address); got != want {
			t.Errorf("repoID(%q) = %q, want %q", address, got, want)
		}
	}
	// A remote's address may be a path. The same words name a repository when
	// they are an argument.
	for argument, want := range map[string]string{
		"Owner/Repo":             "github.com/owner/repo",
		"github.com/owner/repo":  "github.com/owner/repo",
		"ghe.example/owner/repo": "ghe.example/owner/repo",
		"repo":                   "",
		"/owner/":                "",
	} {
		if got := repoID(argument); got != want {
			t.Errorf("repoID(%q) = %q, want %q", argument, got, want)
		}
		if got := remoteID(argument); got != "" {
			t.Errorf("remoteID(%q) = %q, want nothing for a local path", argument, got)
		}
	}
	t.Setenv("GH_HOST", "ghe.example")
	if got := repoID("owner/repo"); got != "ghe.example/owner/repo" {
		t.Errorf("with GH_HOST set, repoID = %q", got)
	}
}
