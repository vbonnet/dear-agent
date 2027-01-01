package ops

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// One pass over real worktrees with a stub gh: what landed goes, what does not
// stays, and the number of network calls does not grow with the worktrees.
func TestSweep_RealRepositoryAsksGitHubOncePerRepository(t *testing.T) {
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	root := t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "src")
	base := filepath.Join(root, "worktrees")
	git(t, root, "init", "--bare", "-b", "main", remote)
	git(t, root, "init", "-b", "main", repo)
	git(t, repo, "commit", "--allow-empty", "-m", "init")
	git(t, repo, "remote", "add", "origin", remote)
	git(t, repo, "push", "origin", "main")
	git(t, repo, "fetch", "origin")

	oid := func(dir string) string {
		out, err := gittest.Command(t, dir, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	add := func(name string) string {
		wt := filepath.Join(base, "repo", name)
		git(t, repo, "worktree", "add", "-b", name, wt)
		git(t, wt, "commit", "--allow-empty", "-m", name)
		return wt
	}
	var prs []string
	var landed []string
	for i := range 4 {
		wt := add(fmt.Sprintf("landed-%d", i))
		landed = append(landed, wt)
		prs = append(prs, fmt.Sprintf(`{"number":%d,"state":"MERGED","headRefName":"landed-%d","headRefOid":"%s"}`, i+1, i, oid(wt)))
	}
	settings := add("holds-settings")
	prs = append(prs, fmt.Sprintf(`{"number":8,"state":"MERGED","headRefName":"holds-settings","headRefOid":"%s"}`, oid(settings)))
	ignores := filepath.Join(root, "ignores")
	if err := os.WriteFile(ignores, []byte(".env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "core.excludesFile", ignores)
	if err := os.WriteFile(filepath.Join(settings, ".env"), []byte("A=b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wentOn := add("went-on")
	prs = append(prs, fmt.Sprintf(`{"number":9,"state":"MERGED","headRefName":"went-on","headRefOid":"%s"}`, oid(wentOn)))
	git(t, wentOn, "commit", "--allow-empty", "-m", "after the merge")
	noPR := add("no-pr")

	bin := filepath.Join(root, "bin")
	calls := filepath.Join(root, "gh-calls")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> '%s'\nprintf '%%s' '[%s]'\n", calls, strings.Join(prs, ","))
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	opts := SweepOptions{
		WorktreesBase: base, Execute: true, ActiveSessionsKnown: true, CheckPR: true,
		MinIdle: 6 * time.Hour,
	}
	// Right after they were made, every one of them counts as in use.
	res, err := Sweep(opts, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 0 || res.Counts()[ClassActive] != 7 {
		t.Fatalf("fresh worktrees: removed %v, counts %v; want all seven kept as active", res.Removed, res.Counts())
	}

	opts.Now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	res, err = Sweep(opts, NewRealSweepDeps(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, wt := range landed {
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("%s landed and was not removed: %v", filepath.Base(wt), err)
		}
	}
	for _, wt := range []string{wentOn, noPR} {
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("%s holds commits that exist nowhere else and was removed", filepath.Base(wt))
		}
	}
	if _, err := os.Stat(filepath.Join(settings, ".env")); err != nil {
		t.Errorf("a settings file that exists nowhere else went with its merged worktree: %v", err)
	}
	if len(res.Failed) != 0 {
		t.Errorf("failed: %v", res.Failed)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), "\n"); got != 1 {
		t.Errorf("gh was called %d times for seven worktrees of one repository, want once:\n%s", got, log)
	}
}

func TestProcessWorkingDirs_SeesARunningProcess(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sleeper := exec.Command("sleep", "60")
	sleeper.Dir = dir
	if err := sleeper.Start(); err != nil {
		t.Skipf("cannot start a process: %v", err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })

	dirs, err := ProcessWorkingDirs()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dirs, dir) {
		t.Errorf("%s is not among %d working directories", dir, len(dirs))
	}
}
