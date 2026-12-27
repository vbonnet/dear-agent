//go:build darwin || linux

package validator

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/git"
)

// TestValidateGitCommitStatusIsBoundedWhenGitStalls is the regression test for
// the BUILD and RETRO Git checks: with Git blocked on filesystem access or an
// fsmonitor integration, complete-phase must fail with a timeout instead of
// hanging, and must not read the stalled probe as "not a repository", which
// would silently skip the commit check.
func TestValidateGitCommitStatusIsBoundedWhenGitStalls(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatalf("write stalled git: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := git.ProbeTimeout
	git.ProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { git.ProbeTimeout = previous })

	dir := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- validateGitCommitStatus(dir, "BUILD") }()

	select {
	case err := <-done:
		if !errors.Is(err, git.ErrProbeTimedOut) {
			t.Fatalf("validateGitCommitStatus() = %v, want ErrProbeTimedOut", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("validateGitCommitStatus hung on a stalled git")
	}
}
