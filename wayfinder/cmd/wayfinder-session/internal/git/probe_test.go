//go:build darwin || linux

package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// installStalledGit puts a `git` on PATH that never answers, standing in for a
// Git blocked on filesystem access or an fsmonitor integration, and shortens
// ProbeTimeout so the test observes the bound quickly.
func installStalledGit(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nexec sleep 600\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stalled git: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := ProbeTimeout
	ProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { ProbeTimeout = previous })
}

// TestGetModifiedSourceFilesIsBoundedWhenGitStalls is the regression test for
// the planning-phase boundary check: PROBLEM through SETUP call
// GetModifiedSourceFiles before any toolchain gate, so an unbounded Git there
// hangs complete-phase. A stalled probe must return ErrProbeTimedOut, not hang
// and not be mistaken for "not a repository", which would skip the check.
func TestGetModifiedSourceFilesIsBoundedWhenGitStalls(t *testing.T) {
	dir := t.TempDir()
	installStalledGit(t)

	type outcome struct {
		files []string
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		files, err := New(dir).GetModifiedSourceFiles(dir)
		done <- outcome{files, err}
	}()

	select {
	case got := <-done:
		if !errors.Is(got.err, ErrProbeTimedOut) {
			t.Fatalf("GetModifiedSourceFiles() = %v, %v; want ErrProbeTimedOut", got.files, got.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("GetModifiedSourceFiles hung on a stalled git")
	}
}
