package boundedexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRunReturnsWhenDescendantHoldsPipes is the regression test for the
// `wayfinder session complete-phase` hang: `go test ./...` leaves test binaries
// reparented to init that still hold the inherited output pipes, so killing the
// direct child at the deadline is not enough. Without WaitDelay, Wait blocks
// until the descendant exits on its own and the documented timeout never fires.
func TestRunReturnsWhenDescendantHoldsPipes(t *testing.T) {
	t.Parallel()

	// `sleep 30 &` inherits the output pipe and survives the kill of its
	// parent shell, exactly like an orphaned `go test` binary.
	cmd := Command{
		Label:     "descendant holdover",
		Name:      "sh",
		Args:      []string{"-c", "sleep 30 & sleep 30"},
		Timeout:   300 * time.Millisecond,
		WaitDelay: 300 * time.Millisecond,
		Heartbeat: time.Hour,
		Progress:  &bytes.Buffer{},
	}

	done := make(chan Result, 1)
	go func() { done <- cmd.Run() }()

	select {
	case res := <-done:
		if !res.TimedOut {
			t.Fatalf("expected TimedOut, got %+v", res)
		}
		if res.Err == nil {
			t.Fatal("expected an error for a killed command")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return: the deadline failed to release the wait")
	}
}

// TestRunEmitsProgress proves a slow gate is never silent.
func TestRunEmitsProgress(t *testing.T) {
	t.Parallel()

	var progress bytes.Buffer
	res := Command{
		Label:     "Gate 9 test",
		Name:      "sh",
		Args:      []string{"-c", "sleep 1"},
		Timeout:   30 * time.Second,
		Heartbeat: 100 * time.Millisecond,
		Progress:  &progress,
	}.Run()

	if res.Err != nil {
		t.Fatalf("unexpected error: %v (output %q)", res.Err, res.Output)
	}

	got := progress.String()
	for _, want := range []string{"Gate 9 test", "running", "still running", "completed in"} {
		if !strings.Contains(got, want) {
			t.Errorf("progress output missing %q; got:\n%s", want, got)
		}
	}
}

// TestRunProgressWriterIsSerialized pins that the heartbeat goroutine and the
// terminal line never write to the progress writer at the same time. A fast
// heartbeat over a short command makes the two collide reliably under -race.
func TestRunProgressWriterIsSerialized(t *testing.T) {
	t.Parallel()

	for range 5 {
		var progress bytes.Buffer
		res := Command{
			Label:     "racy heartbeat",
			Name:      "sh",
			Args:      []string{"-c", "sleep 0.2"},
			Timeout:   10 * time.Second,
			Heartbeat: time.Millisecond,
			Progress:  &progress,
		}.Run()
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		// Reading the buffer here is only safe because Run waits for the
		// heartbeat to stop before returning.
		if !strings.Contains(progress.String(), "completed in") {
			t.Fatalf("missing terminal line; got:\n%s", progress.String())
		}
	}
}

// TestRunDetachesStdin proves a gate never waits on a terminal that a
// non-interactive host session does not have.
func TestRunDetachesStdin(t *testing.T) {
	t.Parallel()

	done := make(chan Result, 1)
	go func() {
		done <- Command{
			Label:    "stdin drain",
			Name:     "sh",
			Args:     []string{"-c", "cat; echo drained"},
			Timeout:  10 * time.Second,
			Progress: &bytes.Buffer{},
		}.Run()
	}()

	select {
	case res := <-done:
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if !strings.Contains(res.Output, "drained") {
			t.Errorf("expected stdin to be at EOF immediately; output = %q", res.Output)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("command blocked reading stdin")
	}
}

// TestRunFeedsInput: a command can take a large input on standard input,
// past Linux's 128 KiB limit on a single argument.
func TestRunFeedsInput(t *testing.T) {
	t.Parallel()

	input := strings.Repeat("y", 200<<10)
	res := Command{
		Label:    "stdin feed",
		Name:     "sh",
		Args:     []string{"-c", "wc -c"},
		Input:    input,
		Timeout:  10 * time.Second,
		Progress: &bytes.Buffer{},
	}.Run()
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if got := strings.TrimSpace(res.Output); got != strconv.Itoa(len(input)) {
		t.Errorf("command read %s bytes, want %d", got, len(input))
	}
}

// TestRunStopsWhenTheCallerCancels: cancelling the caller's context after
// the command started ends it at once, not at its timeout.
func TestRunStopsWhenTheCallerCancels(t *testing.T) {
	t.Parallel()

	started := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Result, 1)
	go func() {
		done <- Command{
			Label:    "cancelled child",
			Name:     "sh",
			Args:     []string{"-c", `touch "$1"; sleep 30`, "sh", started},
			Timeout:  time.Minute,
			Context:  ctx,
			Progress: &bytes.Buffer{},
		}.Run()
	}()
	waitForFile(t, started)
	cancel()
	select {
	case res := <-done:
		if !errors.Is(res.Err, context.Canceled) || res.TimedOut {
			t.Errorf("cancelled run gave err %v, timed out %v", res.Err, res.TimedOut)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("command kept running after the caller cancelled")
	}
}

// TestRunNeverStartsForACancelledCaller: a command whose caller is already
// done must not start.
func TestRunNeverStartsForACancelledCaller(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "ran")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := Command{
		Label:    "never",
		Name:     "sh",
		Args:     []string{"-c", `touch "$1"`, "sh", marker},
		Context:  ctx,
		Progress: &bytes.Buffer{},
	}.Run()
	if !errors.Is(res.Err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", res.Err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran for a caller that was already cancelled")
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// TestRunReportsExitCode keeps failure reporting intact: a gate that bounds its
// command must still surface why the command failed.
func TestRunReportsExitCode(t *testing.T) {
	t.Parallel()

	res := Command{
		Label:    "failing gate",
		Name:     "sh",
		Args:     []string{"-c", "echo boom >&2; exit 3"},
		Timeout:  10 * time.Second,
		Progress: &bytes.Buffer{},
	}.Run()

	if res.TimedOut {
		t.Fatal("command failed on its own, it did not time out")
	}
	if got := res.ExitCode(); got != 3 {
		t.Errorf("ExitCode() = %d, want 3", got)
	}
	if !strings.Contains(res.Output, "boom") {
		t.Errorf("stderr not captured; output = %q", res.Output)
	}
}

// TestRunSucceedsWithoutTimeout covers the zero-Timeout path used by callers
// that only want the pipe and stdin guarantees.
func TestRunSucceedsWithoutTimeout(t *testing.T) {
	t.Parallel()

	res := Command{
		Label:    "unbounded",
		Name:     "sh",
		Args:     []string{"-c", "echo hi"},
		Progress: &bytes.Buffer{},
	}.Run()

	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.TimedOut {
		t.Error("TimedOut should be false with no deadline")
	}
	if !strings.Contains(res.Output, "hi") {
		t.Errorf("output = %q", res.Output)
	}
}

// TestCommandLine renders what an operator would retype.
func TestCommandLine(t *testing.T) {
	t.Parallel()

	got := Command{Name: "go", Args: []string{"test", "./..."}}.CommandLine()
	if got != "go test ./..." {
		t.Errorf("CommandLine() = %q", got)
	}
}

// TestCappedWriterTruncates bounds the memory a noisy gate command can consume
// while keeping both ends of the output.
func TestCappedWriterTruncates(t *testing.T) {
	t.Parallel()

	w := &cappedWriter{limit: 10}
	for _, chunk := range []string{"0123", "456789AB", "CDEF"} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	got := w.String()
	if !strings.HasPrefix(got, "01234") {
		t.Errorf("kept head = %q", got)
	}
	if !strings.HasSuffix(got, "BCDEF") {
		t.Errorf("kept tail = %q", got)
	}
	if strings.Contains(got, "56789A") {
		t.Errorf("the middle should have been dropped; got %q", got)
	}
	if !strings.Contains(got, "truncated: 6 bytes omitted") {
		t.Errorf("expected a truncation notice counting the dropped bytes; got %q", got)
	}
	if len(w.tail) > w.limit/2 || w.head.Len() > w.limit-w.limit/2 {
		t.Errorf("buffers exceed the limit: head=%d tail=%d", w.head.Len(), len(w.tail))
	}
}

// TestCappedWriterKeepsShortOutputWhole pins that nothing is dropped or marked
// below the limit, including output that fills the tail without wrapping it.
func TestCappedWriterKeepsShortOutputWhole(t *testing.T) {
	t.Parallel()

	w := &cappedWriter{limit: 10}
	if _, err := w.Write([]byte("0123456789")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := w.String(); got != "0123456789" {
		t.Errorf("String() = %q, want the output unchanged", got)
	}
}

// TestRunKeepsTheSummaryOfALongRun is the regression test for gates that parse
// results out of the captured output: a test run that logs more than
// MaxOutputBytes before its PASS lines must not lose them, or a successful run
// is rejected as "no tests found".
func TestRunKeepsTheSummaryOfALongRun(t *testing.T) {
	t.Parallel()

	res := Command{
		Label:     "verbose test run",
		Name:      "sh",
		Args:      []string{"-c", "head -c " + strconv.Itoa(MaxOutputBytes+(1<<20)) + " /dev/zero | tr '\\000' x; echo; echo '--- PASS: TestLast (0.00s)'; echo ok"},
		Timeout:   60 * time.Second,
		Heartbeat: time.Hour,
		Progress:  &bytes.Buffer{},
	}.Run()

	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if !strings.Contains(res.Output, "--- PASS: TestLast") {
		t.Fatal("the result line at the end of a long run was discarded")
	}
	if !strings.Contains(res.Output, "output truncated") {
		t.Fatal("expected the dropped middle to be reported")
	}
	if len(res.Output) > MaxOutputBytes+256 {
		t.Fatalf("captured %d bytes, more than the %d-byte bound", len(res.Output), MaxOutputBytes)
	}
}

// panicOnHeartbeat is a caller-supplied progress writer that fails only on the
// heartbeat line. Progress writers belong to callers, so a gate must survive a
// writer that panics on a background goroutine rather than take the whole
// `complete-phase` process down with it. Before panicking it creates marker, so
// the test can keep the command alive until the panic path has really run.
type panicOnHeartbeat struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	marker string
}

func (w *panicOnHeartbeat) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("still running")) {
		_ = os.WriteFile(w.marker, nil, 0o600)
		panic("progress writer failed on the heartbeat line")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *panicOnHeartbeat) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// TestRunSurvivesPanickingProgressWriter proves the progress path is guarded.
// Without a recover on the goroutine that writes progress, this panic is
// unrecoverable and kills the test binary, which is exactly what it would do to
// a gate: the hang fix would have traded an indefinite wait for a crash. The
// command waits for the writer's marker, so the heartbeat panic is exercised
// on every run instead of only when the ticker beats a fast exit.
func TestRunSurvivesPanickingProgressWriter(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "heartbeat-panicked")
	progress := &panicOnHeartbeat{marker: marker}
	res := Command{
		Label:     "hostile progress writer",
		Name:      "sh",
		Args:      []string{"-c", "while [ ! -e " + marker + " ]; do sleep 0.05; done"},
		Timeout:   20 * time.Second,
		Heartbeat: time.Millisecond,
		Progress:  progress,
	}.Run()

	if res.Err != nil {
		t.Fatalf("command outcome should be unaffected by the progress writer: %v", res.Err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the heartbeat panic path was never exercised: %v", err)
	}
	if !strings.Contains(progress.String(), "running `sh -c while") {
		t.Fatalf("missing start line; got:\n%s", progress.String())
	}
}

// TestRunKillsDescendantsOnTimeout is the regression test for the leak that
// bounding the wait alone leaves behind: CommandContext signals only the direct
// child, so a backgrounded descendant keeps running after the gate has reported
// failure. Repeated gate runs then accumulate concurrent test suites that go on
// mutating build caches and artifacts. The descendant must die with its group.
func TestRunKillsDescendantsOnTimeout(t *testing.T) {
	t.Parallel()

	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	res := Command{
		Label:     "descendant reaping",
		Name:      "sh",
		Args:      []string{"-c", "sleep 30 & echo $! > " + pidFile + "; sleep 30"},
		Timeout:   300 * time.Millisecond,
		WaitDelay: 300 * time.Millisecond,
		Heartbeat: time.Hour,
		Progress:  &bytes.Buffer{},
	}.Run()

	if !res.TimedOut {
		t.Fatalf("expected TimedOut, got %+v", res)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("ReadFile(%s) error: %v", pidFile, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse descendant pid %q: %v", raw, err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if !descendantIsRunning(t, pid) {
			return // the descendant is gone or defunct, which is the point
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant pid %d survived the timeout: the process group was not killed", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// descendantIsRunning reports whether pid is still executing.
//
// It deliberately does not use signal 0: where PID 1 does not promptly reap
// orphans (common in containers), a killed descendant lingers as a zombie and
// signal 0 still succeeds for it. That would make this test fail on a correct
// process-group kill. A zombie has already been terminated, so it counts as
// gone.
func descendantIsRunning(t *testing.T, pid int) bool {
	t.Helper()
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false // ps exits non-zero once the pid is gone entirely
	}
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

// blockingWriter models Wayfinder's stderr redirected into a full, undrained
// pipe: the write never returns.
type blockingWriter struct{ release chan struct{} }

func (w *blockingWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

// TestRunReturnsWhenProgressWriterBlocks guards against this package
// reintroducing the very hang it exists to prevent. The progress path is new
// code on the critical path of every gate; if a blocked writer can hold the
// heartbeat goroutine inside a write, then joining that goroutine holds
// complete-phase open regardless of the command timeout or WaitDelay.
func TestRunReturnsWhenProgressWriterBlocks(t *testing.T) {
	t.Parallel()

	writer := &blockingWriter{release: make(chan struct{})}
	defer close(writer.release) // let the stuck writer go at test end

	done := make(chan Result, 1)
	go func() {
		done <- Command{
			Label:     "blocked progress writer",
			Name:      "sh",
			Args:      []string{"-c", "exit 3"},
			Timeout:   10 * time.Second,
			Heartbeat: time.Millisecond,
			Progress:  writer,
		}.Run()
	}()

	select {
	case res := <-done:
		if res.ExitCode() != 3 {
			t.Fatalf("command result was lost: %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return: a blocked progress writer can hang the gate")
	}
}

// TestOrdinaryFailureIsNotReportedAsTimeout pins the classification contract at
// the deadline boundary. A command that failed on its own must keep its exit
// code and diagnostic: if it is relabelled a timeout merely because the context
// also expired, Gate 9 discards the real build or test error and advises
// raising the timeout instead. The deadline here is short enough that it
// expires around the time the command exits, which is the window that matters.
func TestOrdinaryFailureIsNotReportedAsTimeout(t *testing.T) {
	t.Parallel()

	for range 40 {
		res := Command{
			Label:     "boundary failure",
			Name:      "sh",
			Args:      []string{"-c", "exit 3"},
			Timeout:   15 * time.Millisecond,
			Heartbeat: time.Hour,
			Progress:  &bytes.Buffer{},
		}.Run()

		if res.ExitCode() == 3 && res.TimedOut {
			t.Fatalf("ordinary exit 3 was misclassified as a timeout: %+v", res)
		}
		if res.Err == nil && res.TimedOut {
			t.Fatalf("successful command was misclassified as a timeout: %+v", res)
		}
	}
}

// realProcessState runs a command to completion and returns its recorded state,
// so the classification tests work against genuine kernel-reported states
// rather than a fabrication.
func realProcessState(t *testing.T, script string) *os.ProcessState {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	_ = cmd.Run() // a non-zero exit is expected for some scripts
	if cmd.ProcessState == nil {
		t.Fatalf("no ProcessState recorded for %q", script)
	}
	return cmd.ProcessState
}

// TestClassifyOutcomePrefersProcessStateOverContextError pins the exact race
// reported against the previous revision: at the deadline boundary a child can
// already have exited while unreaped, killing its zombie group succeeds, and
// os/exec then replaces the real status with "context deadline exceeded".
// Classifying on that error alone marks a successful build as timed out and the
// gate rejects it. The recorded ProcessState is the truth.
func TestClassifyOutcomePrefersProcessStateOverContextError(t *testing.T) {
	t.Parallel()

	success := realProcessState(t, "exit 0")
	failure := realProcessState(t, "exit 3")

	t.Run("success survives a racing deadline", func(t *testing.T) {
		timedOut, err := classifyOutcome(success, context.DeadlineExceeded, true, context.DeadlineExceeded)
		if err != nil || timedOut {
			t.Fatalf("a successful command was reported as err=%v timedOut=%v", err, timedOut)
		}
	})

	t.Run("ordinary failure keeps its exit code", func(t *testing.T) {
		timedOut, err := classifyOutcome(failure, context.DeadlineExceeded, true, context.DeadlineExceeded)
		if timedOut {
			t.Fatal("an ordinary failure was reported as a timeout")
		}
		if code := (Result{Err: err}).ExitCode(); code != 3 {
			t.Fatalf("lost the exit status: got %d, want 3", code)
		}
	})

	t.Run("a signalled process is a timeout", func(t *testing.T) {
		killed := realProcessState(t, "kill -9 $$")
		timedOut, err := classifyOutcome(killed, context.DeadlineExceeded, true, context.DeadlineExceeded)
		if !timedOut {
			t.Fatalf("a killed process was not reported as a timeout: err=%v", err)
		}
	})

	t.Run("no deadline means no timeout", func(t *testing.T) {
		killed := realProcessState(t, "kill -9 $$")
		if timedOut, _ := classifyOutcome(killed, context.Canceled, true, context.Canceled); timedOut {
			t.Fatal("cancellation without a deadline was reported as a timeout")
		}
	})
}

// TestWaitDelayFailureIsNotLaunderedIntoSuccess covers the launcher that exits
// cleanly while a descendant keeps the output pipes open, for example an
// `npm run build` that backgrounds a worker. Wait gives up after WaitDelay, and
// the command's own status says success. Trusting that status alone would pass
// the gate on output it never received, with the descendant still running.
func TestWaitDelayFailureIsNotLaunderedIntoSuccess(t *testing.T) {
	t.Parallel()

	res := Command{
		Label:     "clean launcher, lingering descendant",
		Name:      "sh",
		Args:      []string{"-c", "sleep 30 & exit 0"},
		Timeout:   30 * time.Second, // generous: the deadline must not be involved
		WaitDelay: 300 * time.Millisecond,
		Heartbeat: time.Hour,
		Progress:  &bytes.Buffer{},
	}.Run()

	if res.TimedOut {
		t.Fatalf("no deadline fired, so this is not a timeout: %+v", res)
	}
	if res.Err == nil {
		t.Fatal("a launcher whose output was cut off short was reported as a clean pass")
	}
	if !errors.Is(res.Err, exec.ErrWaitDelay) {
		t.Fatalf("expected ErrWaitDelay, got %v", res.Err)
	}
}

// TestRunReportsTruncation lets callers that parse output as an inventory tell
// a partial capture from a complete one.
func TestRunReportsTruncation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		bytes int
		want  bool
	}{{1024, false}, {MaxOutputBytes + 1, true}} {
		res := Command{
			Label:     "truncation flag",
			Name:      "sh",
			Args:      []string{"-c", "head -c " + strconv.Itoa(tc.bytes) + " /dev/zero"},
			Timeout:   60 * time.Second,
			Heartbeat: time.Hour,
			Progress:  &bytes.Buffer{},
		}.Run()
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if res.Truncated != tc.want {
			t.Errorf("%d bytes: Truncated = %v, want %v", tc.bytes, res.Truncated, tc.want)
		}
	}
}

// TestRunSplitsStderrOnRequest covers both capture modes. Gates quote one
// combined transcript; callers that parse stdout need stderr kept out of it.
func TestRunSplitsStderrOnRequest(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		split               bool
		wantOut, wantStderr string
	}{
		{split: false, wantOut: "one\ntwo\nthree\n"},
		{split: true, wantOut: "one\nthree\n", wantStderr: "two\n"},
	} {
		res := Command{
			Label:       "stderr capture",
			Name:        "sh",
			Args:        []string{"-c", "echo one; echo two >&2; echo three"},
			Timeout:     60 * time.Second,
			Heartbeat:   time.Hour,
			Progress:    &bytes.Buffer{},
			SplitStderr: tc.split,
		}.Run()
		if res.Err != nil || res.Output != tc.wantOut || res.Stderr != tc.wantStderr {
			t.Errorf("SplitStderr=%v: Output %q, Stderr %q, Err %v; want %q, %q, nil",
				tc.split, res.Output, res.Stderr, res.Err, tc.wantOut, tc.wantStderr)
		}
	}
}

// TestRunKeepsStdoutWholeWhenStderrOverflows gives the two streams separate
// limits: a flood of diagnostics loses its own middle, and neither cuts stdout
// nor marks it as incomplete.
func TestRunKeepsStdoutWholeWhenStderrOverflows(t *testing.T) {
	t.Parallel()

	for _, exitCode := range []int{0, 17} {
		res := Command{
			Label: "stderr overflow",
			Name:  "sh",
			Args: []string{"-c", "echo clean-path; echo first >&2; head -c " + strconv.Itoa(MaxOutputBytes) +
				" /dev/zero | tr '\\000' x >&2; echo last >&2; exit " + strconv.Itoa(exitCode)},
			Timeout:     60 * time.Second,
			Heartbeat:   time.Hour,
			Progress:    &bytes.Buffer{},
			SplitStderr: true,
		}.Run()
		if res.ExitCode() != exitCode || res.Output != "clean-path\n" || res.Truncated {
			t.Errorf("exit %d: ExitCode %d, Output %q, Truncated %v; want stdout whole",
				exitCode, res.ExitCode(), res.Output, res.Truncated)
		}
		if !strings.HasPrefix(res.Stderr, "first\n") || !strings.HasSuffix(res.Stderr, "last\n") ||
			!strings.Contains(res.Stderr, "output truncated") {
			t.Errorf("exit %d: Stderr of %d bytes lost an end or its truncation note", exitCode, len(res.Stderr))
		}
	}
}

// TestRunOverridesInheritedEnvironment checks that Env replaces an inherited
// value and leaves the rest alone, including PWD, which follows Dir.
func TestRunOverridesInheritedEnvironment(t *testing.T) {
	t.Setenv("BOUNDEDEXEC_SET", "parent")
	t.Setenv("BOUNDEDEXEC_KEPT", "parent")
	dir := t.TempDir()

	res := Command{
		Dir:       dir,
		Label:     "environment",
		Name:      "sh",
		Args:      []string{"-c", `echo "$BOUNDEDEXEC_SET $BOUNDEDEXEC_KEPT $PWD"`},
		Timeout:   60 * time.Second,
		Env:       []string{"BOUNDEDEXEC_SET=child"},
		Heartbeat: time.Hour,
		Progress:  &bytes.Buffer{},
	}.Run()
	if want := "child parent " + dir + "\n"; res.Err != nil || res.Output != want {
		t.Errorf("Output %q, Err %v; want %q", res.Output, res.Err, want)
	}
}

// TestReplaceEnvDoesNotInherit: a caller that selects the whole environment
// gets exactly that, with nothing from the parent, while Env alone still
// overrides the inherited environment.
func TestReplaceEnvDoesNotInherit(t *testing.T) {
	t.Setenv("BOUNDEDEXEC_PARENT", "parent")
	t.Setenv("BOUNDEDEXEC_SELECTED", "inherited")
	run := func(c Command) string {
		c.Label, c.Name, c.Timeout, c.Progress = "env probe", "/bin/sh", 10*time.Second, &bytes.Buffer{}
		c.Args = []string{"-c", `printf '[%s][%s]' "$BOUNDEDEXEC_PARENT" "$BOUNDEDEXEC_SELECTED"`}
		res := c.Run()
		if res.Err != nil {
			t.Fatalf("env probe: %v", res.Err)
		}
		return res.Output
	}
	if got := run(Command{Env: []string{"BOUNDEDEXEC_SELECTED=selected"}}); got != "[parent][selected]" {
		t.Errorf("Env override gave %q", got)
	}
	if got := run(Command{ReplaceEnv: []string{"BOUNDEDEXEC_SELECTED=selected"}}); got != "[][selected]" {
		t.Errorf("ReplaceEnv gave %q, want [][selected]", got)
	}
	if got := run(Command{ReplaceEnv: []string{}, Env: []string{"BOUNDEDEXEC_PARENT=ignored"}}); got != "[][]" {
		t.Errorf("empty ReplaceEnv gave %q, want [][]", got)
	}
}
