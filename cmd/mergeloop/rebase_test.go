package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func runStreaming(ctx context.Context, timeout time.Duration, log io.Writer, name string, args ...string) error {
	return runWithOutput(ctx, timeout, log, os.Stdout, name, args...)
}

func TestRebaseHead(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\ntest \"$SAFE_REBASE_PRINT_HEAD\" = 1 || exit 13\necho \"$RESULT\"\n"
	if err := os.WriteFile(filepath.Join(dir, "safe-rebase"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	sha := strings.Repeat("b", 40)
	for out, want := range map[string]string{sha: sha, "": "", "old wrapper": ""} {
		t.Setenv("RESULT", out)
		if got, err := (&safeRebaser{}).RebaseHead(t.Context(), "example/fixture", 73); err != nil || got != want {
			t.Errorf("result %q: %q, %v", out, got, err)
		}
	}
}

// Run the actual adapter against a local executable. Its only inputs are
// the PR-mode arguments and this test's synthetic stderr and exit status.
func runFixtureRebase(t *testing.T, status, message string) error {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
test "$*" = "--pr 73 --repo example/fixture" || exit 24
printf '%s' "$FIXTURE_MESSAGE" >&2
exit "$FIXTURE_STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "safe-rebase"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("FIXTURE_STATUS", status)
	t.Setenv("FIXTURE_MESSAGE", message)
	log, err := os.CreateTemp(dir, "stderr")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = log
	defer func() { os.Stderr = previous }()
	result := (&safeRebaser{}).Rebase(t.Context(), "example/fixture", 73)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(log.Name()); err != nil || string(got) != message {
		t.Fatalf("live stderr changed: got %q, want %q (read error %v)", got, message, err)
	}
	return result
}

func TestSuccessfulRebaseStreamsProgress(t *testing.T) {
	if err := runFixtureRebase(t, "0", "rebasing\rdone\n"); err != nil {
		t.Fatal(err)
	}
}

func TestRebaseFailureDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name      string
		message   string
		want      string
		truncated bool
	}{
		{"ordinary ellipsis", "retry... later", "retry... later", false},
		{"cause", "progress\rhead changed\n  please retry\n", "progress head changed please retry", false},
		{"blank", "   \n", "", false},
		{"long blank", strings.Repeat(" ", 5000), "", false},
		{"bounded UTF-8", "a" + strings.Repeat("→", 2000) + "end", "→end", true},
		{"excerpt only", strings.Repeat("α", 501) + "retry", "..." + strings.Repeat("α", 495) + "retry", true},
		{"split rune", "→" + strings.Repeat(" ", 4089) + "retry", "...retry", true},
		{"late failure", strings.Repeat("progress\n", 800) + "head moved", "head moved", true},
		{"whitespace overflow", strings.Repeat(" ", 5000) + "late failure", "late failure", true},
		{"invalid UTF-8", "retry\xff", "retry", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runFixtureRebase(t, "17", tc.message)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 17 {
				t.Fatalf("lost child exit status: %v", err)
			}
			diagnostic := err.Error()
			if !utf8.ValidString(diagnostic) || strings.ContainsAny(diagnostic, "\r\n") {
				t.Fatalf("audit diagnostic must be a single UTF-8 line: %q", diagnostic)
			}
			_, excerpt, hasStatus := strings.Cut(diagnostic, "exit status 17")
			if tc.want == "" && excerpt != "" {
				t.Fatalf("unexpected detail for blank stderr: %q", diagnostic)
			}
			if !hasStatus || !strings.Contains(excerpt, tc.want) {
				t.Fatalf("missing cause or exit status: %q", diagnostic)
			}
			if len(excerpt) > 2048 || strings.HasPrefix(excerpt, ": ...") != tc.truncated {
				t.Fatalf("incorrect diagnostic truncation (%d bytes)", len(excerpt))
			}
		})
	}
}

// TestStderrCaptureIsBounded: runStreaming keeps a copy of the child's stderr
// for the error. That copy must stay bounded however much the child writes, or
// a runaway child grows the daemon's memory without limit. A short write would
// stop os/exec from draining subsequent diagnostics.
func TestStderrCaptureIsBounded(t *testing.T) {
	var c stderrCapture
	chunk := []byte(strings.Repeat("y", 64*1024))
	for range 64 { // 4 MiB in total
		n, err := c.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(chunk))
		}
	}
	if got := len(c.buf); got > maxStderrCapture {
		t.Fatalf("captured %d bytes, want at most %d", got, maxStderrCapture)
	}
	// The tail should fill up even when a single write exceeds the limit.
	if len(c.buf) != maxStderrCapture {
		t.Fatalf("captured %d bytes, want the final %d", len(c.buf), maxStderrCapture)
	}
}

func TestStderrTailAcrossSmallWrites(t *testing.T) {
	var capture stderrCapture
	for range 60 {
		if _, err := capture.Write([]byte(strings.Repeat("x", 100))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := capture.Write([]byte("final failure")); err != nil {
		t.Fatal(err)
	}
	got := capture.excerpt()
	if !strings.HasSuffix(got, "final failure") || !strings.HasPrefix(got, "...") || len(got) > maxStderrInError+len("...") {
		t.Fatalf("expected a bounded diagnostic ending in the cause, got %q", got)
	}
}

// A descendant holds stderr open. The POSIX shell keeps $$ equal to the
// original shell PID in the subshell. Notify the test only once the shell
// has been reaped, so cancellation happens during drain, never during startup.
const holdStderrAfterExit = `
(
    tries=0
    while kill -0 "$$" 2>/dev/null; do
        tries=$((tries+1))
        [ "$tries" -lt 1000 ] || exit 1
        sleep 0.01
    done
    : > "$1"
    exec sleep 2
) &
`

func TestSuccessfulRebaseWithInheritedStderr(t *testing.T) {
	err := runDuringDrain(t, "printf 'complete\\n' >&2; exit 0", true)
	if err != nil {
		t.Fatalf("successful command reported a failure: %v", err)
	}
}

func TestFailedRebaseWithInheritedStderr(t *testing.T) {
	err := runDuringDrain(t, `printf 'branch moved\n' >&2; exit 17`, true)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 || !strings.Contains(err.Error(), "branch moved") {
		t.Fatalf("lost cause or exit status: %v", err)
	}
}

func TestSignaledRebaseWithInheritedStderr(t *testing.T) {
	err := runDuringDrain(t, `printf 'interrupted\n' >&2; kill -TERM "$$"`, true)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Exited() || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("lost signal or diagnostic: %v", err)
	}
}

func TestRebaseTimeoutWhileChildIsRunning(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	// After the direct process is stopped its descendant still holds stderr.
	script := `(exec sleep 5) >&2 & : > "$1" && exec sleep 10`
	err := runStreaming(t.Context(), 2*time.Second, io.Discard, "sh", "-c", script, "fixture", marker)
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("fixture did not start: %v", statErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("running child exceeded its deadline: %v", err)
	}
}

func TestRebaseRespectsCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := runStreaming(ctx, time.Minute, io.Discard, "sh", "-c", "exit 0")
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "timed out") {
		t.Fatalf("caller cancellation reported as a timeout: %v", err)
	}
}

func TestCallerDeadlineDuringRebase(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	marker := filepath.Join(t.TempDir(), "started")
	err := runStreaming(ctx, time.Minute, io.Discard, "sh", "-c", `: > "$1" && exec sleep 10`, "fixture", marker)
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("fixture did not start: %v", statErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timed out after") {
		t.Fatalf("expected caller deadline, got %v", err)
	}
}

func TestCallerCancelsRunningRebase(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	marker := filepath.Join(t.TempDir(), "started")
	done := make(chan error, 1)
	go func() {
		done <- runStreaming(ctx, 15*time.Second, io.Discard, "sh", "-c", `: > "$1" && exec sleep 10`, "fixture", marker)
	}()
	waitForMarker(t, marker, done)
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "timed out") {
		t.Fatalf("lost caller cancellation: %v", err)
	}
}

// A blocked log reader keeps the copy in progress until the test releases
// it. Even when the runner takes longer than WaitDelay to observe the exit,
// the child result must survive cancellation or the operation deadline.
func runDuringDrain(t *testing.T, script string, cancelCaller bool) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	marker := filepath.Join(t.TempDir(), "exited")
	reader, writer := io.Pipe()
	defer reader.Close()
	timeout := 15 * time.Second
	if !cancelCaller {
		timeout = 3 * time.Second
	}
	done := make(chan error, 1)
	go func() {
		err := runStreaming(ctx, timeout, writer, "sh", "-c", holdStderrAfterExit+script, "fixture", marker)
		writer.Close()
		done <- err
	}()
	// Observe the first byte, leaving the rest of this diagnostic blocked.
	var first [1]byte
	if _, err := io.ReadFull(reader, first[:]); err != nil {
		t.Fatalf("no diagnostic: %v", err)
	}
	waitForMarker(t, marker, done)
	if cancelCaller {
		cancel()
	} else {
		// Keep the caller live until the command's own deadline has passed.
		<-time.After(timeout)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	return <-done
}

func TestRebaseDeadlineDuringDrain(t *testing.T) {
	err := runDuringDrain(t, `printf 'branch moved\n' >&2; exit 17`, false)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 || !strings.Contains(err.Error(), "branch moved") {
		t.Fatalf("exit lost while draining: %v", err)
	}
}

func TestRebaseSuccessfulDrainWithoutCancellation(t *testing.T) {
	err := runStreaming(t.Context(), 15*time.Second, io.Discard, "sh", "-c", "(exec sleep 3) >&2 & exit 0")
	if err != nil {
		t.Fatalf("successful exit with inherited stderr: %v", err)
	}
}

func waitForMarker(t *testing.T, marker string, done <-chan error) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("command returned before marker: %v", err)
		case <-deadline:
			t.Fatalf("fixture failed to report its state")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// A write to a closed service log must not decide the rebase outcome.
func TestRebaseWithClosedLog(t *testing.T) {
	log, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("success", func(t *testing.T) {
		if err := runStreaming(t.Context(), time.Minute, log, "sh", "-c", `printf 'progress\n' >&2`); err != nil {
			t.Fatalf("successful rebase reported as failed: %v", err)
		}
	})
	t.Run("failure", func(t *testing.T) {
		err := runStreaming(t.Context(), time.Minute, log, "sh", "-c", `printf 'branch moved\n' >&2; exit 17`)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 17 || !strings.Contains(err.Error(), "branch moved") {
			t.Fatalf("lost original failure: %v", err)
		}
	})
}
