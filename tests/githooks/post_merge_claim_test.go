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
	checkout := linkedWorktrees(t, local)[0]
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
