package safegit

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestIsProtectedBranch(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"main", true},
		{"master", true},
		{"develop", false},
		{"release", false},
		{"feature/add-login", false},
		{"fix-safety-regressions", false},
		{"hotfix-123", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsProtectedBranch("", tc.name); got != tc.want {
			t.Errorf("IsProtectedBranch(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSafeRebase_RefusesProtectedBranch(t *testing.T) {
	// SafeRebase should refuse to rebase protected branches even before
	// attempting any git operations. We test this by pointing at a non-repo
	// dir — the protected-branch check should fire before the git call.
	cfg := RebaseConfig{
		RepoDir: t.TempDir(),
	}
	// Create a minimal git repo on "main" to trigger the protection check.
	setupGitRepo(t, cfg.RepoDir, "main")

	_, err := SafeRebase(cfg)
	if err == nil {
		t.Fatal("expected error when rebasing main, got nil")
	}
	if got := err.Error(); !contains(got, "refusing to rebase") {
		t.Errorf("error = %q, want substring 'refusing to rebase'", got)
	}
}

func TestSafeRebase_DryRun(t *testing.T) {
	dir := t.TempDir()
	setupGitRepo(t, dir, "feature-x")
	cfg := RebaseConfig{
		RepoDir: dir,
		DryRun:  true,
	}
	// Dry run should succeed without network ops (fetch will fail but
	// the branch protection check passes first for non-protected branches).
	// We expect a fetch error since there's no remote.
	_, err := SafeRebase(cfg)
	if err == nil {
		// If no error, dry-run completed — that's fine too
		return
	}
	// Expected: fetch fails because no remote
	if !contains(err.Error(), "fetch") {
		t.Errorf("unexpected error: %v", err)
	}
}

// The PATH here holds git and nothing else, like a machine that has neither
// timeout nor gtimeout.
func TestSafeRebase_NeedsNoTimeoutCommand(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	sandbox := gittest.New(t)
	remote, dir := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	sandbox.Run(t, dir, "init", "--bare", "-b", "main", remote)
	sandbox.Run(t, dir, "init", "-b", "main")
	sandbox.HardenRepo(t, dir)
	sandbox.Run(t, dir, "remote", "add", "origin", remote)
	commitFile(t, sandbox, dir, "base")
	sandbox.Run(t, dir, "branch", "feature-x")
	commitFile(t, sandbox, dir, "newer-main")
	sandbox.Run(t, dir, "push", "origin", "main")
	sandbox.Run(t, dir, "checkout", "feature-x")
	commitFile(t, sandbox, dir, "feature")
	sandbox.Run(t, dir, "push", "origin", "feature-x")
	fakeGit(t, `exec '`+realGit+`' "$@"`)

	res, err := SafeRebase(RebaseConfig{RepoDir: dir})
	if err != nil {
		t.Fatalf("SafeRebase: %v", err)
	}
	if res.CommitsAfter != 1 {
		t.Errorf("commits ahead after rebase = %d, want 1", res.CommitsAfter)
	}
	if _, err := os.Stat(filepath.Join(dir, "newer-main")); err != nil {
		t.Errorf("branch is not on the newest main: %v", err)
	}

	if err := forcePushFeatureBranch(dir, "feature-x", time.Minute); err != nil {
		t.Fatalf("forcePushFeatureBranch: %v", err)
	}
	local, err := exec.Command(realGit, "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := exec.Command(realGit, "-C", remote, "rev-parse", "feature-x").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(pushed) != string(local) {
		t.Errorf("remote branch = %s, want the rebased %s", pushed, local)
	}
}

func TestRunNetworkGit_StopsAtTimeout(t *testing.T) {
	fakeGit(t, "exec /bin/sleep 60")
	start := time.Now()
	err := runNetworkGit(200*time.Millisecond, "fetch")
	if err == nil || !strings.Contains(err.Error(), "exceeded 200ms") || !strings.Contains(err.Error(), "did not complete") {
		t.Errorf("error = %v, want one that names the timeout and says git did not complete", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("stopped after %s", took)
	}
}

func TestRunNetworkGit_InterruptEndsHelpersThatIgnoreSignals(t *testing.T) {
	// The helper alone holds this pipe open, so end of file means it is gone.
	lifeline := filepath.Join(t.TempDir(), "lifeline")
	if err := syscall.Mkfifo(lifeline, 0o600); err != nil {
		t.Fatal(err)
	}
	// It ends by itself after about 30 seconds, should the test fail.
	fakeGit(t, `(trap '' TERM INT
exec 3>"`+lifeline+`"
i=0; while [ $i -lt 300 ]; do /bin/sleep 0.1; i=$((i+1)); done) &
wait`)

	helperUp, helperGone := make(chan struct{}), make(chan struct{})
	go func() {
		pipe, err := os.Open(lifeline) // blocks until the helper opens it
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = pipe.Close() }()
		close(helperUp)
		if _, err := io.Copy(io.Discard, pipe); err != nil {
			t.Error(err)
		}
		close(helperGone)
	}()
	done := make(chan error, 1)
	go func() { done <- runNetworkGit(time.Minute, "fetch") }()

	await(t, helperUp, "the helper to start")
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("error = %v, want one that says it was interrupted", err)
	}
	await(t, helperGone, "the helper to end")
}

// fakeGit makes PATH a directory with only a git, which runs the shell script.
func fakeGit(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func await(t *testing.T, event <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(20 * time.Second):
		t.Fatalf("gave up waiting for %s", what)
	}
}

func commitFile(t *testing.T, sandbox *gittest.Sandbox, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	sandbox.Run(t, dir, "add", name)
	sandbox.Run(t, dir, "commit", "-m", name)
}

func setupGitRepo(t *testing.T, dir, branch string) {
	t.Helper()
	gittest.Run(t, dir, "init", "-b", branch)
	gittest.Run(t, dir, "config", "user.email", "test@test.com")
	gittest.Run(t, dir, "config", "user.name", "Test")
	gittest.Run(t, dir, "commit", "--allow-empty", "-m", "initial")
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		findSubstring(s, sub))
}

func findSubstring(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
