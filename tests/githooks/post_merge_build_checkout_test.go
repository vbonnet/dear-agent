package githooks_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// runRebuildRecord runs the hook with a stub `go` (and no agm) and returns the
// path to the record file capturing every `go install` invocation (pkg + the
// HEAD of the directory it built in).
func runRebuildRecord(t *testing.T, repo string, extraEnv ...string) string {
	t.Helper()
	record, _ := runRebuildOutput(t, repo, extraEnv...)
	return record
}

// runRebuildOutput is runRebuildRecord that also returns what the hook printed.
func runRebuildOutput(t *testing.T, repo string, extraEnv ...string) (record, output string) {
	t.Helper()
	return runRebuildWith(t, repo, nil, extraEnv...)
}

// runRebuildWith is runRebuildOutput with pathDirs in front of PATH.
func runRebuildWith(t *testing.T, repo string, pathDirs []string, extraEnv ...string) (record, output string) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	home := t.TempDir()
	record = filepath.Join(t.TempDir(), "installed")
	pathDirs = slices.Concat(pathDirs, []string{stubGo(t, record), os.Getenv("PATH")})
	cmd := exec.Command("bash", hookPath(t))
	cmd.Dir = repo
	cmd.Env = append(gittest.Env(t),
		"HOME="+home,
		"PATH="+strings.Join(pathDirs, string(os.PathListSeparator)),
		"DEAR_AGENT_MANAGED_REPO_ROOTS="+repo, // scope the hook to this temp repo
		"AGM_POST_MERGE_SWEEP=0",              // isolate Stage 1: no sweep
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hook must exit 0, got %v\n%s", err, out)
	}
	return record, string(out)
}

// startRebuild starts the hook, in a process group of its own, on a clone whose
// merge needs a rebuild. The stub signals readiness at the returned path,
// then blocks long enough for the test to interrupt it. It waits in one process:
// a shell that polls with sleep can go on after SIGINT if that sleep ended well.
func startRebuild(t *testing.T, repo, tmpDir string, pathDirs ...string) (*exec.Cmd, *lockedBuffer, string) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	pathDirs = slices.Concat(pathDirs, []string{stubGo(t, filepath.Join(t.TempDir(), "installed")), os.Getenv("PATH")})
	cmd := exec.Command("bash", hookPath(t))
	cmd.Dir = repo
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(gittest.Env(t),
		"HOME="+t.TempDir(),
		"TMPDIR="+tmpDir,
		"PATH="+strings.Join(pathDirs, string(os.PathListSeparator)),
		"DEAR_AGENT_MANAGED_REPO_ROOTS="+repo,
		"AGM_POST_MERGE_SWEEP=0",
		"STUB_GO_BLOCK_PKG=./cmd/vroom-dispatch",
		"STUB_GO_BLOCK_READY="+ready,
		"STUB_GO_BLOCK_RELEASE=",
	)
	output := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = output, output
	// A shell can start the test with INT ignored (background job) or
	// HUP ignored (nohup). Exec preserves ignored signals but resets caught
	// ones, so make them catchable for the hook just across Start.
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGHUP} {
		if signal.Ignored(sig) {
			signal.Notify(make(chan os.Signal, 1), sig)
			defer signal.Ignore(sig)
		}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return cmd, output, ready
}

// interrupt sends sig to the hook's whole process group, as a timeout or a
// closed terminal does, and returns once the hook has exited.
func interrupt(t *testing.T, cmd *exec.Cmd, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
		t.Fatal(err)
	}
	// Wait covers both the hook and the pipe shared with its children.
	const limit = 5 * time.Second
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		// The hook traps every signal but SIGKILL and exits with its number.
		var exit *exec.ExitError
		ended := errors.As(err, &exit) && exit.ExitCode() == 128+int(sig)
		if sig == syscall.SIGKILL && exit != nil {
			status, _ := exit.Sys().(syscall.WaitStatus)
			ended = status.Signal() == sig
		}
		if !ended {
			t.Fatalf("unexpected hook exit after %v: %v\n%s", sig, err, cmd.Stdout)
		}
	case <-time.After(limit):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// Give Wait a chance to reap the hook even if a pipe writer escaped.
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatalf("post-merge or its output pipe still open %s after %v (group %d)\n%s", limit, sig, cmd.Process.Pid, cmd.Stdout)
	}
}

// interruptedRebuild runs the hook until the build is running inside its
// temporary checkout, then ends it with sig. It returns that checkout.
func interruptedRebuild(t *testing.T, repo, tmpDir string, sig syscall.Signal) string {
	t.Helper()
	cmd, output, ready := startRebuild(t, repo, tmpDir)
	waitForFile(t, ready, 30*time.Second, "the build never started", output)
	checkout := onlyBuildCheckout(t, repo)
	interrupt(t, cmd, sig)
	return checkout
}

func onlyBuildCheckout(t *testing.T, repo string) string {
	t.Helper()
	checkouts := linkedWorktrees(t, repo)
	if len(checkouts) != 1 {
		t.Fatalf("setup: want one build checkout while the build runs, got %v", checkouts)
	}
	return checkouts[0]
}

// rebuildClone returns a clone whose last merge needs vroom-dispatch rebuilt.
func rebuildClone(t *testing.T) string {
	t.Helper()
	local := cloneRepo(t, newRebuildRepo(t))
	mergeBranchChanging(t, local, map[string]string{"cmd/vroom-dispatch/main.go": "package main\n"})
	return local
}

// linkedWorktrees returns the paths of every worktree registered in repo other
// than its main checkout.
func linkedWorktrees(t *testing.T, repo string) []string {
	t.Helper()
	var paths []string
	for line := range strings.SplitSeq(gitOutput(t, repo, "worktree", "list", "--porcelain"), "\n") {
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
			local := rebuildClone(t)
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
	local := rebuildClone(t)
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
	if _, err := os.Stat(filepath.Dir(leaked[0])); !errors.Is(err, os.ErrNotExist) {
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

// The temporary directory exists before the checkout in it does, and an
// interruption in between must not leave it (GITHOOK-21).
func TestRebuild_InterruptedSetupLeavesNoDirectory(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "adding")
	stub := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in *\" worktree add \"*) : > '" + ready + "'; exec sleep 60 ;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(stub, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd, output, _ := startRebuild(t, local, tmpDir, stub)
	waitForFile(t, ready, 30*time.Second, "the hook never made a checkout", output)
	if got := dirEntries(t, tmpDir); len(got) != 1 {
		t.Fatalf("setup: want the build's directory in TMPDIR, got %v", got)
	}
	interrupt(t, cmd, syscall.SIGTERM)

	if got := dirEntries(t, tmpDir); len(got) != 0 {
		t.Errorf("files left in TMPDIR: %v", got)
	}
}

// Git refuses to remove a locked checkout, and the hook must not delete behind
// its back, neither its own checkout nor one it reclaims (GITHOOK-23).
func TestRebuild_KeepsWhatGitRefusesToRemove(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	cmd, output, ready := startRebuild(t, local, tmpDir)
	waitForFile(t, ready, 30*time.Second, "the build never started", output)
	checkout := onlyBuildCheckout(t, local)
	git(t, local, "worktree", "lock", checkout)

	interrupt(t, cmd, syscall.SIGTERM)

	if _, err := os.Stat(filepath.Join(checkout, "cmd")); err != nil {
		t.Fatalf("the hook deleted its locked checkout: %v", err)
	}
	if got := linkedWorktrees(t, local); !slices.Equal(got, []string{checkout}) {
		t.Errorf("the interrupted hook lost the registration: %v", got)
	}
	if !strings.Contains(output.String(), "Kept "+checkout) {
		t.Errorf("the hook does not say what it kept:\n%s", output.String())
	}

	_, later := runRebuildOutput(t, local, "TMPDIR="+tmpDir)

	if _, err := os.Stat(filepath.Join(checkout, "cmd")); err != nil {
		t.Errorf("a later hook deleted the locked checkout: %v", err)
	}
	if !strings.Contains(later, "Kept "+checkout) {
		t.Errorf("a later hook does not say what it kept:\n%s", later)
	}
	if got := linkedWorktrees(t, local); len(got) != 1 || got[0] != checkout {
		t.Errorf("want only the locked checkout registered, got %v", got)
	}
}

// Only the exact shape this hook makes is its own (GITHOOK-22, GITHOOK-23).
func TestRebuild_ReclaimLeavesEverythingElse(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	leaked := interruptedRebuild(t, local, tmpDir, syscall.SIGKILL)
	parent := filepath.Dir(leaked)
	dead, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(parent), "dear-agent-post-merge."), ".")
	named := func(suffix string) string {
		return filepath.Join(tmpDir, "dear-agent-post-merge."+dead+suffix)
	}
	sibling := filepath.Join(parent, "notes.txt")
	if err := os.WriteFile(sibling, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := []string{
		filepath.Join(named(""), "build"),               // no random part
		filepath.Join(named(".abc123"), "sub", "build"), // deeper than the hook's
		filepath.Join(named(".abc124"), "build-notes"),
	}
	for _, wt := range keep {
		git(t, local, "worktree", "add", "--quiet", "--detach", wt)
	}
	onBranch := filepath.Join(named(".abc125"), "build")
	git(t, local, "worktree", "add", "--quiet", "-b", "someone-works-here", onBranch)
	gone := filepath.Join(named(".abc126"), "build")
	git(t, local, "worktree", "add", "--quiet", "--detach", gone)
	if err := os.RemoveAll(filepath.Dir(gone)); err != nil {
		t.Fatal(err)
	}

	// Its folder is gone, so only git's record can say that it has a branch.
	goneOnBranch := filepath.Join(named(".abc127"), "build")
	git(t, local, "worktree", "add", "--quiet", "-b", "someone-worked-here", goneOnBranch)
	if err := os.RemoveAll(filepath.Dir(goneOnBranch)); err != nil {
		t.Fatal(err)
	}

	runRebuildRecord(t, local, "TMPDIR="+tmpDir)

	got := linkedWorktrees(t, local)
	want := slices.Concat(keep, []string{onBranch, goneOnBranch})
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("registered worktrees:\n got %v\nwant %v", got, want)
	}
	for _, p := range slices.Concat(keep, []string{onBranch, sibling}) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s must be kept: %v", p, err)
		}
	}
	if _, err := os.Stat(leaked); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the killed hook's checkout was not reclaimed (err=%v)", err)
	}
}

// stubMkdir returns a PATH directory whose mkdir runs script, with $real as the
// system's mkdir, before the hook's own directory is made.
func stubMkdir(t *testing.T, script string) string {
	t.Helper()
	realMkdir, err := exec.LookPath("mkdir")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	body := "#!/bin/sh\nreal='" + realMkdir + "'\ncase \"$*\" in *dear-agent-post-merge.*) " + script + " ;; esac\nexec \"$real\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "mkdir"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A name that is taken belongs to whoever took it (GITHOOK-23).
func TestRebuild_LeavesADirectoryThatHasItsName(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	marker := filepath.Join(t.TempDir(), "claims")
	stub := stubMkdir(t, `for last; do :; done; "$real" "$last" && printf '%s\n' "${last##*/}" >> "$CLAIMS"`)

	runRebuildWith(t, local, []string{stub}, "TMPDIR="+tmpDir, "CLAIMS="+marker)

	names, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(string(names))
	slices.Sort(want)
	if got := dirEntries(t, tmpDir); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("TMPDIR holds %v, want every claimed directory %v", got, want)
	}
}

// A lock outlives the folder it is on, and then git has the only trace of the
// checkout. The hook must not say that it removed it (GITHOOK-23).
func TestRebuild_NamesALockedCheckoutWhoseFolderIsGone(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	checkout := interruptedRebuild(t, local, tmpDir, syscall.SIGKILL)
	git(t, local, "worktree", "lock", checkout)
	if err := os.RemoveAll(filepath.Dir(checkout)); err != nil {
		t.Fatal(err)
	}

	_, output := runRebuildOutput(t, local, "TMPDIR="+tmpDir)

	if !strings.Contains(output, "Kept "+checkout) || strings.Contains(output, "Removed a build checkout") {
		t.Errorf("the hook does not say that the checkout is still registered:\n%s", output)
	}
	if got := linkedWorktrees(t, local); !slices.Equal(got, []string{checkout}) {
		t.Errorf("registered worktrees = %v, want the locked one", got)
	}
}

// Until the hook has made its directory it owns nothing in TMPDIR, whatever a
// checkout there is called (GITHOOK-21).
func TestRebuild_InterruptedBeforeItsDirectoryLeavesOthersAlone(t *testing.T) {
	local := rebuildClone(t)
	tmpDir := realTempDir(t)
	other := filepath.Join(tmpDir, "build")
	git(t, local, "worktree", "add", "--quiet", "--detach", other)
	ready := filepath.Join(t.TempDir(), "making")
	stub := stubMkdir(t, ": > '"+ready+"'; exec sleep 60")

	cmd, output, _ := startRebuild(t, local, tmpDir, stub)
	waitForFile(t, ready, 30*time.Second, "the hook never made its directory", output)
	interrupt(t, cmd, syscall.SIGTERM)

	if got := linkedWorktrees(t, local); !slices.Equal(got, []string{other}) {
		t.Errorf("registered worktrees = %v, want %s untouched", got, other)
	}
	if got := dirEntries(t, tmpDir); !slices.Equal(got, []string{"build"}) {
		t.Errorf("TMPDIR holds %v, want only the other checkout", got)
	}
}
