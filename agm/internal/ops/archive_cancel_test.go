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

	"github.com/vbonnet/dear-agent/agm/internal/tmux"
)

// Transactional callers must distinguish a missing backend from a missing
// session. Archive has its own policy for confirming a stopped server.
func TestArchiveStopBackendEvidence(t *testing.T) {
	agm, _ := tmuxServers(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if mayRun, err := tmux.SessionMayRun(ctx, "work"); !mayRun || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled probe returned %v, %v", mayRun, err)
	}
	if err := tmux.KillSessionChecked("work"); err == nil {
		t.Error("checked kill masked a missing server")
	}
	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err != nil {
		t.Errorf("archive of an ended session: %v", err)
	}
	startSession(t, agm, "work-next")
	if err := tmux.KillSessionChecked("work"); err != nil {
		t.Errorf("missing exact target on a live server: %v", err)
	}
	if got := sessionsOf(agm); !slices.Equal(got, []string{"work-next"}) {
		t.Errorf("expected the other session to survive: %v", got)
	}
}

func TestArchiveCancelledProbeGivesNoForceAdvice(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := checkActiveTmuxBlock(ctx, workSession(), false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost caller cancellation: %v", err)
	}
	var op *OpError
	if errors.As(err, &op) && op.Type == "archive/tmux_state_unknown" {
		t.Errorf("reported a cancelled operation as a server fault: %s", op.JSON())
	}
}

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

func installArchiveClient(t *testing.T, script string) {
	t.Helper()
	executable, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_TMUX", executable)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Pause the client while it asks for a PID. The target is a real live
// session, and cancellation must prevent a subsequent stop request.
func TestArchiveCancellationKeepsSession(t *testing.T) {
	agm, _ := tmuxServers(t)
	startSession(t, agm, "work")
	marker := filepath.Join(t.TempDir(), "prompt")
	t.Setenv("QUERY_MARKER", marker)
	script := `#!/bin/sh
case " $* " in
 *" display-message "*) : > "$QUERY_MARKER"; exec sleep 30 ;;
esac
exec "$REAL_TMUX" "$@"
`
	installArchiveClient(t, script)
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
	err := killTmuxAndProcessGroup(ctx, workSession())
	if ctx.Err() != context.Canceled {
		t.Fatalf("did not cancel the live query: %v", ctx.Err())
	}
	if got := sessionsOf(agm); !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"work"}) {
		t.Fatalf("stop continued after cancellation, sessions %v, error %v", got, err)
	}
}

// Exercise a real target after a successful liveness check. The client can
// lose its reply while stopping the session, or fail before it sends a stop.
func TestArchiveStopWhenServerChanges(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		wantLive bool
	}{{"pane-timeout", true}, {"refused", true}, {"lost-reply", false}} {
		t.Run(tc.scenario, func(t *testing.T) {
			agm, _ := tmuxServers(t)
			startSession(t, agm, "work")
			t.Setenv("SCENARIO", tc.scenario)
			dir := t.TempDir()
			witness := filepath.Join(dir, "reached")
			t.Setenv("WITNESS", witness)
			script := `#!/bin/sh
case " $* " in
 *" display-message "*)
    if [ "$SCENARIO" = pane-timeout ]; then
      : > "$WITNESS"
      exec sleep 30
    fi
    exit 1 ;;
 *" kill-session "*)
    case "$SCENARIO" in
     refused) : > "$WITNESS"; exit 1 ;;
     lost-reply) "$REAL_TMUX" "$@" || exit 2; : > "$WITNESS"; exit 1 ;;
    esac ;;
esac
exec "$REAL_TMUX" "$@"
`
			installArchiveClient(t, script)
			if tc.scenario == "pane-timeout" {
				old := tmux.GetTimeout()
				tmux.SetTimeout(500 * time.Millisecond)
				t.Cleanup(func() { tmux.SetTimeout(old) })
			}
			stopErr := killTmuxAndProcessGroup(t.Context(), workSession())
			if _, err := os.Stat(witness); err != nil {
				t.Fatalf("server condition not reached: %v", err)
			}
			if live := slices.Contains(sessionsOf(agm), "work"); live != tc.wantLive || (stopErr != nil) != tc.wantLive {
				t.Fatalf("session live = %v, error = %v, want both %v", live, stopErr, tc.wantLive)
			}
		})
	}
}
