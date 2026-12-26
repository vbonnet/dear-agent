//go:build unix

package validator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const failFirstHelperDir = "FAIL_FIRST_INTERRUPT_HELPER_DIR"

// TestHelperProcessProvesUntilInterrupted is not a test. It is the child half
// of TestFailFirstProof_EndsWithTheSignalThatStoppedIt.
func TestHelperProcessProvesUntilInterrupted(t *testing.T) {
	dir := os.Getenv(failFirstHelperDir)
	if dir == "" {
		t.Skip("run by TestFailFirstProof_EndsWithTheSignalThatStoppedIt")
	}
	mark := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Error(err)
		}
	}
	_ = untilInterrupted(func(ctx context.Context) error {
		mark("started")
		<-ctx.Done()
		mark("cleaned-up")
		return ctx.Err()
	})
	mark("carried-on")
}

func TestFailFirstProof_EndsWithTheSignalThatStoppedIt(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			exists := func(name string) bool {
				_, err := os.Stat(filepath.Join(dir, name))
				return err == nil
			}
			ctx, stop := context.WithTimeout(t.Context(), time.Minute)
			defer stop()
			helper := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperProcessProvesUntilInterrupted$")
			helper.Env = append(os.Environ(), failFirstHelperDir+"="+dir)
			if err := helper.Start(); err != nil {
				t.Fatal(err)
			}
			for !exists("started") && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			if err := helper.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}

			var exit *exec.ExitError
			if err := helper.Wait(); !errors.As(err, &exit) {
				t.Fatalf("the signal was swallowed: %v", err)
			}
			if status, ok := exit.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != sig {
				t.Errorf("ended with %v, want signal %v", exit, sig)
			}
			if !exists("cleaned-up") || exists("carried-on") {
				t.Errorf("cleaned up = %t, carried on = %t; want only the clean-up", exists("cleaned-up"), exists("carried-on"))
			}
		})
	}
}

// lockedText collects what a goroutine writes.
type lockedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestFailFirstProof_ReportsALongRun(t *testing.T) {
	var progress lockedText
	finished := reportRunning(&progress, "./calc TestAbs on HEAD", time.Millisecond)
	defer finished()
	if got := progress.String(); !strings.Contains(got, "running ./calc TestAbs on HEAD") {
		t.Errorf("the start was not reported: %q", got)
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(progress.String(), "./calc TestAbs on HEAD still running"); {
		if time.Now().After(deadline) {
			t.Fatal("a run that kept going was silent")
		}
		time.Sleep(time.Millisecond)
	}
}
