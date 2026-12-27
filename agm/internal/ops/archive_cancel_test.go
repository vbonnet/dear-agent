package ops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestArchiveUnknownRetainsBackendError(t *testing.T) {
	tmuxServers(t)
	unreadableSocket(t)
	err := checkActiveTmuxBlock(t.Context(), workSession(), false)
	var op *OpError
	var backend *exec.ExitError
	if !errors.As(err, &op) || op.Code != ErrCodeVerificationFailed || !errors.As(err, &backend) {
		t.Fatalf("OPS-92: want verification failure wrapping the tmux exit, got %v", err)
	}
	if !strings.Contains(string(op.JSON()), "archive/tmux_state_unknown") {
		t.Error("lost the stable archive error type")
	}
}

// Pause the client while it asks for a PID. The target is a real live
// session, and cancellation must prevent a subsequent stop request.
func TestArchiveCancellationKeepsSession(t *testing.T) {
	agm, _ := tmuxServers(t)
	startSession(t, agm, "work")
	executable, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "prompt")
	t.Setenv("QUERY_MARKER", marker)
	t.Setenv("REAL_TMUX", executable)
	script := `#!/bin/sh
case " $* " in
 *" display-message "*) : > "$QUERY_MARKER"; exec sleep 30 ;;
esac
exec "$REAL_TMUX" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if _, err := os.Stat(marker); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	err = killTmuxAndProcessGroup(ctx, workSession())
	if ctx.Err() != context.Canceled {
		t.Fatalf("did not cancel the live query: %v", ctx.Err())
	}
	if got := sessionsOf(agm); !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"work"}) {
		t.Fatalf("stop continued after cancellation, sessions %v, error %v", got, err)
	}
}
