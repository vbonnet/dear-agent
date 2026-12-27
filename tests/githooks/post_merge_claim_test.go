package githooks_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Bash handles the signal when mkdir finishes, before the hook can act on
// its exit status. Only a successful claim gives the hook ownership.
func TestRebuild_InterruptedDirectoryClaim(t *testing.T) {
	for _, tc := range []struct {
		name, exit  string
		wantEntries int
	}{
		{"owned", "0", 0}, {"contended", "1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := rebuildClone(t)
			root := realTempDir(t)
			stub := stubMkdir(t, `for last; do :; done; "$real" "$last" || exit 2; kill -TERM "$PPID"; exit `+tc.exit)
			cmd, output, _ := startRebuild(t, local, root, stub)
			stopped := make(chan error, 1)
			go func() { stopped <- cmd.Wait() }()
			select {
			case err := <-stopped:
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 143 {
					t.Fatalf("hook exit %v: %s", err, output.String())
				}
			case <-time.After(15 * time.Second):
				t.Fatal("hook ignored TERM during directory claim")
			}
			if got := dirEntries(t, root); len(got) != tc.wantEntries {
				t.Errorf("after interrupted mkdir, got %v, want %d entries", got, tc.wantEntries)
			}
		})
	}
}

func TestRebuild_MissingLockedCheckoutUnderSymlink(t *testing.T) {
	local := rebuildClone(t)
	root := realTempDir(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	cmd, output, ready := startRebuild(t, local, alias)
	waitForFile(t, ready, 30*time.Second, "the build never started", output)
	checkout := onlyBuildCheckout(t, local)
	git(t, local, "worktree", "lock", checkout)
	if err := os.Rename(checkout, filepath.Join(root, "offline")); err != nil {
		t.Fatal(err)
	}
	interrupt(t, cmd, syscall.SIGTERM)
	if got := linkedWorktrees(t, local); !slices.Equal(got, []string{checkout}) {
		t.Fatalf("want one locked registration, got %v", got)
	}
	if !strings.Contains(output.String(), "Kept "+checkout) {
		t.Errorf("locked checkout not reported: %s", output.String())
	}
}

// A post-checkout hook can fail after Git has registered the new worktree.
func TestRebuild_CleansUpFailedWorktreeAdd(t *testing.T) {
	local := rebuildClone(t)
	root := realTempDir(t)
	hooks := t.TempDir()
	witness := filepath.Join(hooks, "checkout")
	git(t, local, "config", "core.hooksPath", hooks)
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\npwd > \"$CHECKOUT_MARKER\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, output := runRebuildOutput(t, local, "TMPDIR="+root, "CHECKOUT_MARKER="+witness)
	path, err := os.ReadFile(witness)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(path)), root+string(os.PathSeparator)) {
		t.Fatalf("expected a failed checkout under %s, got %q, %v: %s", root, path, err, output)
	}
	if left := linkedWorktrees(t, local); len(left) != 0 {
		t.Errorf("failed add left registrations: %v", left)
	}
	if left := dirEntries(t, root); len(left) != 0 {
		t.Errorf("failed add left files: %v", left)
	}
}

func TestRebuild_RetriesOneContendedName(t *testing.T) {
	local := rebuildClone(t)
	root := realTempDir(t)
	marker := filepath.Join(t.TempDir(), "claimed")
	stub := stubMkdir(t, `if [ ! -e "$CLAIMED" ]; then for last; do :; done; "$real" "$last" || exit 2; printf %s "$last" >"$CLAIMED"; fi`)
	_, output := runRebuildWith(t, local, []string{stub}, "TMPDIR="+root, "CLAIMED="+marker)
	claimed, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirEntries(t, root); !slices.Equal(got, []string{filepath.Base(string(claimed))}) {
		t.Errorf("want only the other directory to remain, got %v", got)
	}
	if !strings.Contains(output, "Building from origin/main") || strings.Contains(output, "building working tree in place") {
		t.Fatalf("one collision lost the pinned build: %s", output)
	}
}

func TestRebuild_UnverifiableOwnerStays(t *testing.T) {
	local := rebuildClone(t)
	root := realTempDir(t)
	// An out-of-range PID cannot give positive evidence that an owner exited.
	var want []string
	for _, pid := range []string{"2147483648", "99999999999999999999999"} {
		wt := filepath.Join(root, "dear-agent-post-merge."+pid+".abc123", "build")
		git(t, local, "worktree", "add", "--quiet", "--detach", wt)
		want = append(want, wt)
	}
	runRebuildRecord(t, local, "TMPDIR="+root)
	got := linkedWorktrees(t, local)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("want both unverifiable checkouts %v, got %v", want, got)
	}
}
