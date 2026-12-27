//go:build unix

package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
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
