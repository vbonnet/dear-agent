package githooks_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// interruptedRebuild starts the hook on a clone whose merge needs a rebuild,
// waits until the build is running inside its temporary checkout, then sends sig
// to the hook's whole process group, as a timeout or a closed terminal does.
// It returns once the hook has exited.
func interruptedRebuild(t *testing.T, repo, tmpDir string, sig syscall.Signal) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	goDir := stubGo(t, filepath.Join(t.TempDir(), "installed"))
	cmd := exec.Command("bash", hookPath(t))
	cmd.Dir = repo
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(gittest.Env(t),
		"HOME="+t.TempDir(),
		"TMPDIR="+tmpDir,
		"PATH="+goDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DEAR_AGENT_MANAGED_REPO_ROOTS="+repo,
		"AGM_POST_MERGE_SWEEP=0",
		"STUB_GO_BLOCK_PKG=./cmd/vroom-dispatch",
		"STUB_GO_BLOCK_READY="+ready,
		"STUB_GO_BLOCK_RELEASE="+filepath.Join(t.TempDir(), "never"),
	)
	output := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })

	waitForFile(t, ready, 30*time.Second, "the build never started", output)
	if got := linkedWorktrees(t, repo); len(got) != 1 {
		t.Fatalf("setup: want one build checkout while the build runs, got %v", got)
	}
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() // a signalled hook exits non-zero by design
}

// linkedWorktrees returns the paths of every worktree registered in repo other
// than its main checkout.
func linkedWorktrees(t *testing.T, repo string) []string {
	t.Helper()
	var paths []string
	for _, line := range strings.SplitSeq(gitOutput(t, repo, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		t.Fatal("git reported no worktrees at all")
	}
	return paths[1:]
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// realTempDir returns a temp dir with symlinks resolved, since git reports
// worktrees by their physical path.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A build checkout is a full copy of the repository. A merge that times out or
// whose terminal closes must not leave one behind (GITHOOK-21).
func TestRebuild_InterruptedBuildLeavesNoCheckout(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			local := cloneRepo(t, newRebuildRepo(t))
			mergeBranchChanging(t, local, map[string]string{"cmd/vroom-dispatch/main.go": "package main\n"})
			tmpDir := realTempDir(t)

			interruptedRebuild(t, local, tmpDir, sig)

			if got := linkedWorktrees(t, local); len(got) != 0 {
				t.Errorf("build checkout is still registered after %v: %v", sig, got)
			}
			if got := dirEntries(t, tmpDir); len(got) != 0 {
				t.Errorf("files left in TMPDIR after %v: %v", sig, got)
			}
		})
	}
}

// Nothing runs after SIGKILL, so the next hook has to reclaim that checkout. It
// must not touch a checkout whose hook is still running, or any other worktree
// (GITHOOK-22).
func TestRebuild_ReclaimsCheckoutOfKilledHook(t *testing.T) {
	local := cloneRepo(t, newRebuildRepo(t))
	mergeBranchChanging(t, local, map[string]string{"cmd/vroom-dispatch/main.go": "package main\n"})
	tmpDir := realTempDir(t)

	interruptedRebuild(t, local, tmpDir, syscall.SIGKILL)
	leaked := linkedWorktrees(t, local)
	if len(leaked) != 1 {
		t.Fatalf("setup: SIGKILL should leak exactly one checkout, got %v", leaked)
	}

	running := filepath.Join(tmpDir, fmt.Sprintf("dear-agent-post-merge.%d.abc123", os.Getpid()), "build")
	mine := filepath.Join(tmpDir, "my-work", "build")
	for _, wt := range []string{running, mine} {
		git(t, local, "worktree", "add", "--quiet", "--detach", wt)
	}

	runRebuildRecord(t, local, "TMPDIR="+tmpDir)

	got := linkedWorktrees(t, local)
	for _, p := range got {
		if p == leaked[0] {
			t.Errorf("the killed hook's checkout was not reclaimed: %s", p)
		}
	}
	if _, err := os.Stat(filepath.Dir(leaked[0])); !os.IsNotExist(err) {
		t.Errorf("the killed hook's temporary directory still exists (err=%v)", err)
	}
	for _, want := range []string{running, mine} {
		if _, err := os.Stat(want); err != nil {
			t.Errorf("worktree %s must be kept: %v", want, err)
		}
	}
	if len(got) != 2 {
		t.Errorf("want exactly the two kept worktrees registered, got %v", got)
	}
}
