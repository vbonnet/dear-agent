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

// Pause the client at each step of a stop. The target is a real live session.
// Cancellation must prevent a subsequent stop request, and must not read as a
// fault of the server.
func TestArchiveCancellationKeepsSession(t *testing.T) {
	for step, hangs := range map[string]string{
		"asking for the process": `display-message) hang ;;`,
		"stopping the session":   `kill-session) hang ;;`,
		"confirming the stop":    `kill-session) : > "$REFUSED"; exit 1 ;; has-session) [ -e "$REFUSED" ] && hang ;;`,
	} {
		t.Run(step, func(t *testing.T) {
			agm, _ := tmuxServers(t)
			startSession(t, agm, "work")
			marker := filepath.Join(t.TempDir(), "prompt")
			t.Setenv("QUERY_MARKER", marker)
			t.Setenv("REFUSED", marker+"-refused")
			installArchiveClient(t, `#!/bin/sh
hang() { : > "$QUERY_MARKER"; exec sleep 30; }
case "$3" in
`+hangs+`
esac
exec "$REAL_TMUX" "$@"
`)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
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
			if !errors.Is(err, context.Canceled) {
				t.Errorf("reported a cancelled stop as %v", err)
			}
			// The later steps come after the signal that ends the session.
			if step == "asking for the process" && !slices.Equal(sessionsOf(agm), []string{"work"}) {
				t.Errorf("stop continued after cancellation, sessions %v", sessionsOf(agm))
			}
		})
	}
}

// The liveness and pane queries share a deadline. Either can exhaust it.
// Exercise the pane query separately when the stop is refused or loses its reply.
func TestArchiveStopWhenServerChanges(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		wantLive bool
	}{{"probe-timeout", true}, {"refused", true}, {"lost-reply", false}} {
		t.Run(tc.scenario, func(t *testing.T) {
			agm, _ := tmuxServers(t)
			startSession(t, agm, "work")
			t.Setenv("SCENARIO", tc.scenario)
			dir := t.TempDir()
			pane := filepath.Join(dir, "pane")
			stop := filepath.Join(dir, "stop")
			t.Setenv("PANE_QUERY", pane)
			t.Setenv("STOP_REQUEST", stop)
			script := `#!/bin/sh
case " $* " in
 *" display-message "*)
    : > "$PANE_QUERY"
    if [ "$SCENARIO" = probe-timeout ]; then exec sleep 30; fi
    exit 1 ;;
 *" kill-session "*)
    : > "$STOP_REQUEST"
    if [ "$SCENARIO" = lost-reply ]; then "$REAL_TMUX" "$@" || exit 2; fi
    exit 1 ;;
esac
exec "$REAL_TMUX" "$@"
`
			installArchiveClient(t, script)
			if tc.scenario == "probe-timeout" {
				old := tmux.GetTimeout()
				tmux.SetTimeout(500 * time.Millisecond)
				t.Cleanup(func() { tmux.SetTimeout(old) })
			}
			stopErr := killTmuxAndProcessGroup(t.Context(), workSession())
			_, requestErr := os.Stat(stop)
			if tc.scenario == "probe-timeout" {
				if !errors.Is(stopErr, context.DeadlineExceeded) {
					t.Errorf("want the shared deadline error, got %v", stopErr)
				}
				if requestErr == nil {
					t.Error("sent kill-session after the probe timed out")
				} else if !errors.Is(requestErr, os.ErrNotExist) {
					t.Fatal(requestErr)
				}
			} else {
				if _, err := os.Stat(pane); err != nil {
					t.Errorf("missing pane query: %v", err)
				}
				if requestErr != nil {
					t.Errorf("missing stop request: %v", requestErr)
				}
			}
			if live := slices.Contains(sessionsOf(agm), "work"); live != tc.wantLive || (stopErr != nil) != tc.wantLive {
				t.Fatalf("session live = %v, error = %v, want both %v", live, stopErr, tc.wantLive)
			}
		})
	}
}
