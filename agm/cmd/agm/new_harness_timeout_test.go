package main

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// Keep the real polling path unavailable in a private environment. Virtual time
// advances to the startup deadline without creating a pane or waiting on a host.
func TestClaudeComposerStartupBudget(t *testing.T) {
	private := t.TempDir()
	t.Setenv("HOME", private)
	t.Setenv("PATH", private)
	t.Setenv("AGM_TMUX_SOCKET", filepath.Join(private, "no-socket"))
	t.Setenv("AGM_READY_TIMEOUT_SECONDS", "30")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := waitForClaudeReady(context.Background(), "fixture-no-session", nil)
		if err == nil {
			t.Fatal("a pane with no process cannot be ready")
		}
		if got := time.Since(start); got != 30*time.Second {
			t.Errorf("composer returned after %s, want the configured 30s", got)
		}
	})
}
