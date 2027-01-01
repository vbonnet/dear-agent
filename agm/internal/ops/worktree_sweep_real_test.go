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

// sweepRepo is a repository with a remote, whose worktrees live under base.
type sweepRepo struct{ root, repo, base string }

func newSweepRepo(t *testing.T) sweepRepo {
	t.Helper()
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	root := t.TempDir()
	r := sweepRepo{root: root, repo: filepath.Join(root, "src"), base: filepath.Join(root, "worktrees")}
	remote := filepath.Join(root, "remote.git")
	git(t, root, "init", "--bare", "-b", "main", remote)
	git(t, root, "init", "-b", "main", r.repo)
	git(t, r.repo, "commit", "--allow-empty", "-m", "init")
	git(t, r.repo, "remote", "add", "origin", remote)
	git(t, r.repo, "push", "origin", "main")
	git(t, r.repo, "fetch", "origin")
	return r
}

// add makes a worktree with one commit of its own.
func (r sweepRepo) add(t *testing.T, name string) string {
	t.Helper()
	wt := filepath.Join(r.base, "repo", name)
	git(t, r.repo, "worktree", "add", "-b", name, wt)
	git(t, wt, "commit", "--allow-empty", "-m", name)
	return wt
}

// stubGH puts a gh first on PATH that runs script.
func (r sweepRepo) stubGH(t *testing.T, script string) {
	t.Helper()
	bin := filepath.Join(r.root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func headOID(t *testing.T, dir string) string {
	t.Helper()
	out, err := gittest.Command(t, dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// One pass over real worktrees with a stub gh: what landed goes, what does not
// stays, and the number of network calls does not grow with the worktrees.
func TestSweep_RealRepositoryAsksGitHubOncePerRepository(t *testing.T) {
	r := newSweepRepo(t)
	root, repo, base := r.root, r.repo, r.base
	oid := func(dir string) string { return headOID(t, dir) }
	add := func(name string) string { return r.add(t, name) }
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

	calls := filepath.Join(root, "gh-calls")
	r.stubGH(t, fmt.Sprintf("echo \"$*\" >> '%s'\nprintf '%%s' '[%s]'\n", calls, strings.Join(prs, ",")))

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

// A listing that failed, or that was cut off before the branch came up, says
// nothing about the branch. The sweep then asks about that one branch, and keeps
// its worktree when that gives no answer either.
func TestSweep_AsksPerBranchWhenTheListingIsNoAnswer(t *testing.T) {
	others := make([]string, 5000) // as many as the sweep asks for
	for i := range others {
		others[i] = fmt.Sprintf(`{"number":%d,"state":"MERGED","headRefName":"other-%d","headRefOid":"0"}`, i+100, i)
	}
	for name, listing := range map[string]string{
		"failed":  "",
		"cut off": "[" + strings.Join(others, ",") + "]",
	} {
		t.Run(name, func(t *testing.T) {
			r := newSweepRepo(t)
			landed, unanswered := r.add(t, "landed"), r.add(t, "unanswered")
			list := filepath.Join(r.root, "list.json")
			if listing != "" {
				if err := os.WriteFile(list, []byte(listing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.stubGH(t, fmt.Sprintf(`for last; do :; done
case "$2 $last" in
list*) cat '%s' ;;
"view landed") printf '%%s' '{"number":1,"state":"MERGED","headRefName":"landed","headRefOid":"%s"}' ;;
*) exit 1 ;;
esac
`, list, headOID(t, landed)))

			res, err := Sweep(SweepOptions{
				WorktreesBase: r.base, Execute: true, ActiveSessionsKnown: true, CheckPR: true,
				Now: func() time.Time { return time.Now().Add(24 * time.Hour) },
			}, NewRealSweepDeps(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(landed); !os.IsNotExist(err) {
				t.Errorf("gh says that its pull request is merged, and it was not removed: %v", err)
			}
			if _, err := os.Stat(unanswered); err != nil {
				t.Errorf("removed without an answer about its pull request: %v", err)
			}
			if len(res.Removed) != 1 || len(res.Failed) != 0 {
				t.Errorf("removed %v, failed %v; want only the landed one removed", res.Removed, res.Failed)
			}
		})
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
