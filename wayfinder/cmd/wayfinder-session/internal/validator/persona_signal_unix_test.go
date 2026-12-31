//go:build unix

package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// Run in a child process so we test the exit status seen by a supervisor.
func TestGateReviewPreservesInterrupt(t *testing.T) {
	if mode := os.Getenv("WAYFINDER_TEST_REVIEW_SIGNAL"); mode != "" {
		runInterruptedReview(t, mode)
		t.Fatal("phase completion continued after an interrupt")
	}
	for _, tc := range []struct {
		mode string
		want syscall.Signal
	}{
		{"cli-int", syscall.SIGINT},
		{"cli-term", syscall.SIGTERM},
		{"after-deadline", syscall.SIGTERM},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGateReviewPreservesInterrupt$")
			cmd.Env = append(os.Environ(), "WAYFINDER_TEST_REVIEW_SIGNAL="+tc.mode, "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("expected signal %s, got %v: %s", tc.want, err, out)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != tc.want {
				t.Fatalf("expected signal %s, got %v: %s", tc.want, err, out)
			}
		})
	}
}

func runInterruptedReview(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	g := NewMultiPersonaGate(dir, &status.StatusV2{})
	cfg := &GateConfig{Tier: GateTierAdvisory, RequiredPersonas: []string{"tech-lead"}}
	timeout := time.Minute
	var reviewer personaReviewer
	if mode == "after-deadline" {
		timeout = 250 * time.Millisecond
		reviewer = funcReviewer{slots: 1, fn: func(ctx context.Context, _ string) (*Vote, error) {
			<-ctx.Done()
			// Simulate a signal while a timed-out reviewer is still unwinding.
			arrived := make(chan os.Signal, 1)
			signal.Notify(arrived, syscall.SIGTERM)
			defer signal.Stop(arrived)
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				return nil, err
			}
			<-arrived
			return nil, ctx.Err()
		}}
	} else {
		sig := "TERM"
		if mode == "cli-int" {
			sig = "INT"
		}
		installFakeClaude(t, fmt.Sprintf("kill -%s %d\nexec sleep 5", sig, os.Getpid()))
		writeDeliverable(t, dir, "SPEC-solution-requirements.md", "# SPEC")
		reviewer = newClaudeReviewer(t)
	}
	if err := g.run("SPEC", cfg, reviewer, timeout, nil); err != nil {
		t.Fatalf("ordinary validation error lost the signal: %v", err)
	}
}

// The reviewer's worker inherits standard output and error. Waiting only for
// the launcher can block on those pipes or return while the worker runs on.
func TestDefaultReviewStopsWorkerAtGateDeadline(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "worker")
	if err := exec.CommandContext(t.Context(), "mkfifo", fifo).Run(); err != nil {
		t.Fatal(err)
	}
	// The worker alone holds the FIFO open. Its read end closes on exit, even
	// when an orphaned process remains as a zombie in a Linux container.
	const script = `#!/bin/sh
(
  exec 3<> "$REVIEW_DIR/worker" || exit 1
  : > "$REVIEW_DIR/started"
  /bin/sleep 4
  : > "$REVIEW_DIR/expired"
) &
wait
`
	if err := os.WriteFile(filepath.Join(dir, "multi-persona-review"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("REVIEW_DIR", dir)
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	t.Setenv("VERTEX_PROJECT_ID", "")
	reviewer, reason, err := selectReviewer(os.Getenv)
	if err != nil || reviewer == nil {
		t.Fatalf("default reviewer unavailable: %s (%v)", reason, err)
	}
	g := NewMultiPersonaGate(dir, &status.StatusV2{})
	writeDeliverable(t, dir, "PLAN-design.md", "# PLAN")
	cfg := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: []string{"tech-lead"}}
	if err := g.run("PLAN", cfg, reviewer, time.Second, nil); err == nil || !strings.Contains(err.Error(), "CONDITIONAL") {
		t.Fatalf("a timeout must leave the blocking review incomplete, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err != nil {
		t.Fatalf("worker never started: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "expired")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("gate waited for the worker to finish naturally: %v", err)
	}
	if pipe, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		_ = pipe.Close()
		t.Error("worker survived the gate deadline")
	} else if !errors.Is(err, syscall.ENXIO) {
		t.Fatalf("cannot check worker exit: %v", err)
	}
}
