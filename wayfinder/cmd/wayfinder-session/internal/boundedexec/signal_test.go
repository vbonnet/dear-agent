//go:build darwin || linux

package boundedexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const helperEnv = "BOUNDEDEXEC_SIGNAL_HELPER_PIDFILE"

// TestHelperProcessRunsBoundedCommand is not a test. It is the child half of
// TestInterruptEndsWayfinderAndTheProcessGroup, re-executed through the test
// binary so the signal path runs in a real process rather than in-process.
func TestHelperProcessRunsBoundedCommand(t *testing.T) {
	pidFile := os.Getenv(helperEnv)
	if pidFile == "" {
		t.Skip("not the helper process")
	}
	Command{
		Label:     "helper",
		Name:      "sh",
		Args:      []string{"-c", "sleep 60 & echo $! > " + pidFile + "; sleep 60"},
		Timeout:   60 * time.Second,
		Heartbeat: time.Hour,
		Progress:  os.Stderr,
	}.Run()
	// Stand in for the rest of complete-phase: more work after the interrupted
	// command. If Run swallowed the signal, the helper is still alive here and
	// the parent's wait times out, which is exactly the defect under test.
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

// TestInterruptEndsWayfinderAndTheProcessGroup proves both halves of the
// interrupt contract that this package has to honour. Setpgid takes the command
// out of the caller's foreground process group, so the package owns what Ctrl-C
// now means: the toolchain must die with its group, and the interrupt must
// still end the caller instead of being consumed so that complete-phase carries
// on to complete the phase.
func TestInterruptEndsWayfinderAndTheProcessGroup(t *testing.T) {
	pidFile := t.TempDir() + "/descendant.pid"

	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessRunsBoundedCommand", "-test.timeout=120s")
	helper.Env = append(os.Environ(), helperEnv+"="+pidFile)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // isolate from our own group
	if err := helper.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL) })

	descendant := waitForPid(t, pidFile)

	if err := helper.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("interrupt helper: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- helper.Wait() }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("the interrupt was swallowed: the caller kept running after Ctrl-C")
	}

	deadline := time.Now().Add(10 * time.Second)
	for descendantIsRunning(t, descendant) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant pid %d survived the interrupt: the group was not killed", descendant)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForPid(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper never recorded a descendant pid in %s", pidFile)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestInterruptPreservesTheSignal checks that a supervisor's SIGTERM comes back
// as SIGTERM. Wayfinder runs under supervisors that read the exit status, so
// collapsing every signal into SIGINT/130 misreports why it stopped.
func TestInterruptPreservesTheSignal(t *testing.T) {
	pidFile := t.TempDir() + "/descendant.pid"

	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessRunsBoundedCommand", "-test.timeout=120s")
	helper.Env = append(os.Environ(), helperEnv+"="+pidFile)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL) })

	waitForPid(t, pidFile)
	if err := helper.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("terminate helper: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- helper.Wait() }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("SIGTERM was swallowed: the caller kept running")
	}

	status, ok := helper.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatal("no wait status recorded")
	}
	if !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("SIGTERM was not preserved: signaled=%v signal=%v exit=%d",
			status.Signaled(), status.Signal(), status.ExitStatus())
	}
}

// TestProgressSinkCloseIsIdempotent covers the double close on the interrupt
// path: Run closes the sink before re-raising, and its deferred close still runs
// if the process outlives the re-raise.
func TestProgressSinkCloseIsIdempotent(t *testing.T) {
	sink := newProgressSink(&bytes.Buffer{})
	sink.close()
	sink.close()
}

const ignoredHelperEnv = "BOUNDEDEXEC_IGNORED_SIGNAL_HELPER"

// TestHelperProcessReraisesIgnoredSignal is not a test. It is the child half of
// TestReraiseOfAnIgnoredSignalStillEndsTheProcess.
func TestHelperProcessReraisesIgnoredSignal(t *testing.T) {
	if os.Getenv(ignoredHelperEnv) == "" {
		t.Skip("not the helper process")
	}
	signal.Ignore(syscall.SIGINT)
	reraise(syscall.SIGINT)
	// Stand in for the rest of complete-phase. Reaching this line means the
	// interrupt was absorbed.
	os.Exit(0)
}

// TestReraiseOfAnIgnoredSignalStillEndsTheProcess pins that cancellation cannot
// be absorbed. A Wayfinder started as a background job inherits SIGINT as
// ignored; signal.Notify enables it while a command runs, so the interrupt
// kills the command, but re-raising after signal.Stop is discarded. Returning
// from reraise would let complete-phase carry on after the operator stopped it.
func TestReraiseOfAnIgnoredSignalStillEndsTheProcess(t *testing.T) {
	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessReraisesIgnoredSignal", "-test.timeout=60s")
	helper.Env = append(os.Environ(), ignoredHelperEnv+"=1")
	err := helper.Run()
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("the ignored interrupt was absorbed: helper exited with %v", err)
	}
	if got, want := exitErr.ExitCode(), signalExitCode(syscall.SIGINT); got != want {
		t.Fatalf("exit code = %d, want %d (128+SIGINT)", got, want)
	}
}

const (
	pipeHolderEnv        = "BOUNDEDEXEC_PIPE_HOLDER_PIDFILE"
	lateInterruptEnv     = "BOUNDEDEXEC_LATE_INTERRUPT_PIDFILE"
	lateInterruptTimeout = 500 * time.Millisecond
)

// TestHelperProcessHoldsPipes is not a test. It leaves the command's process
// group, so the deadline kill cannot reach it, and keeps the inherited output
// pipes open, which holds Run in its WaitDelay drain after the deadline. It
// records its pid once the kill has taken its parent shell, so a recorded pid
// means that Run is in that drain.
func TestHelperProcessHoldsPipes(t *testing.T) {
	pidFile := os.Getenv(pipeHolderEnv)
	if pidFile == "" {
		t.Skip("not the helper process")
	}
	shell := os.Getppid()
	if _, err := syscall.Setsid(); err != nil {
		os.Exit(3)
	}
	for os.Getppid() == shell {
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(4)
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

// TestHelperProcessTimesOutThenIsInterrupted is not a test. It is the child half
// of TestInterruptAfterTheDeadlineIsNotSwallowed. On a busy machine the deadline
// can kill the holder before it has left the group, and then there is no drain to
// interrupt, so it tries again with twice the time.
func TestHelperProcessTimesOutThenIsInterrupted(t *testing.T) {
	pidFile := os.Getenv(lateInterruptEnv)
	if pidFile == "" {
		t.Skip("not the helper process")
	}
	holder := os.Args[0] + " -test.run=TestHelperProcessHoldsPipes -test.timeout=120s"
	for timeout := lateInterruptTimeout; !fileExists(pidFile); timeout *= 2 {
		Command{
			Label:     "late interrupt",
			Name:      "sh",
			Args:      []string{"-c", "env " + pipeHolderEnv + "=" + pidFile + " " + holder + " & sleep 60"},
			Timeout:   timeout,
			WaitDelay: 4 * time.Second,
			Heartbeat: time.Hour,
			Progress:  os.Stderr,
		}.Run()
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

func fileExists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// TestInterruptAfterTheDeadlineIsNotSwallowed covers an interrupt that lands
// after the deadline has expired but while Wait is still draining the pipes. The
// combined context already reports DeadlineExceeded then, so a check on it alone
// treats the consumed interrupt as a plain timeout, and a timed-out advisory
// review becomes an abstention that lets complete-phase carry on.
func TestInterruptAfterTheDeadlineIsNotSwallowed(t *testing.T) {
	pidFile := t.TempDir() + "/holder.pid"

	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessTimesOutThenIsInterrupted", "-test.timeout=120s")
	helper.Env = append(os.Environ(), lateInterruptEnv+"="+pidFile)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL) })

	// The pid appears after the deadline, and the holder keeps Run in its
	// WaitDelay drain from then on.
	holder := waitForPid(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
	if err := helper.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("interrupt helper: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- helper.Wait() }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("an interrupt after the deadline was swallowed: the caller kept running")
	}
	status, ok := helper.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Fatalf("helper did not end by the interrupt: %v", helper.ProcessState)
	}
}

// TestClassifyOutcomeKeepsACrashNextToTheDeadline pins that only the kill this
// package sends counts as cancellation. A tool that crashes with SIGSEGV just
// before its deadline is signalled too, and the group kill can still succeed
// against its zombie, so cancelled is true; relabelling the crash a timeout
// would discard the real failure.
func TestClassifyOutcomeKeepsACrashNextToTheDeadline(t *testing.T) {
	crashed := realProcessState(t, "kill -SEGV $$")
	timedOut, err := classifyOutcome(crashed, context.DeadlineExceeded, true, context.DeadlineExceeded)
	if timedOut {
		t.Fatal("a SIGSEGV crash was reported as a timeout")
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("lost the crash status: %v", err)
	}
	if ws, _ := exitErr.Sys().(syscall.WaitStatus); ws.Signal() != syscall.SIGSEGV {
		t.Fatalf("crash status = %v, want SIGSEGV", exitErr)
	}
}

const drainInterruptEnv = "BOUNDEDEXEC_DRAIN_INTERRUPT_MARKER"

// wedgedWriter never returns from Write, like stderr redirected into a full,
// undrained pipe, so Run spends its whole progress drain grace on it.
type wedgedWriter struct{}

func (wedgedWriter) Write([]byte) (int, error) { select {} }

// TestHelperProcessInterruptedDuringProgressDrain is not a test. It is the
// child half of TestInterruptDuringProgressDrainIsNotSwallowed.
func TestHelperProcessInterruptedDuringProgressDrain(t *testing.T) {
	marker := os.Getenv(drainInterruptEnv)
	if marker == "" {
		t.Skip("not the helper process")
	}
	Command{
		Label:     "wedged progress",
		Name:      "sh",
		Args:      []string{"-c", "touch " + marker},
		Timeout:   60 * time.Second,
		Heartbeat: time.Hour,
		Progress:  wedgedWriter{},
	}.Run()
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

// TestInterruptDuringProgressDrainIsNotSwallowed covers an interrupt that lands
// after the command has finished, while Run waits for a wedged progress writer.
// The handlers are still registered then, so the signal is consumed; unless it
// is checked after the drain, Run returns and complete-phase carries on.
func TestInterruptDuringProgressDrainIsNotSwallowed(t *testing.T) {
	marker := t.TempDir() + "/command-finished"

	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessInterruptedDuringProgressDrain", "-test.timeout=120s")
	helper.Env = append(os.Environ(), drainInterruptEnv+"="+marker)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL) })

	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper's command never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The command has exited; Run is now in its progressDrainGrace wait on the
	// wedged writer. Interrupt well inside that window.
	time.Sleep(progressDrainGrace / 4)
	if err := helper.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("interrupt helper: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- helper.Wait() }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("an interrupt during the progress drain was swallowed: the caller kept running")
	}
	status, ok := helper.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Fatalf("helper did not end by the interrupt: %v", helper.ProcessState)
	}
}

const orphanWorkerEnv = "BOUNDEDEXEC_ORPHAN_WORKER_PIDFILE"

// TestHelperProcessLauncherExitsLeavingWorker is not a test. Its launcher
// backgrounds a worker that keeps the output pipes and then exits at once, so
// Run is still draining the pipes when the interrupt arrives.
func TestHelperProcessLauncherExitsLeavingWorker(t *testing.T) {
	pidFile := os.Getenv(orphanWorkerEnv)
	if pidFile == "" {
		t.Skip("not the helper process")
	}
	Command{
		Label:     "orphan worker",
		Name:      "sh",
		Args:      []string{"-c", "sleep 60 & echo $! > " + pidFile},
		Timeout:   60 * time.Second,
		WaitDelay: 5 * time.Second,
		Heartbeat: time.Hour,
		Progress:  os.Stderr,
	}.Run()
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

// TestInterruptKillsAWorkerItsLauncherLeftBehind: once the launcher has been
// reaped, os/exec no longer calls Cancel, so an interrupt during the pipe drain
// must still kill the worker before Wayfinder re-raises it.
func TestInterruptKillsAWorkerItsLauncherLeftBehind(t *testing.T) {
	pidFile := t.TempDir() + "/worker.pid"

	helper := exec.Command(os.Args[0], "-test.run=TestHelperProcessLauncherExitsLeavingWorker", "-test.timeout=120s")
	helper.Env = append(os.Environ(), orphanWorkerEnv+"="+pidFile)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL) })

	worker := waitForPid(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(worker, syscall.SIGKILL) })
	// Give the launcher time to exit, so Run is in its drain.
	time.Sleep(time.Second)
	if err := helper.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("interrupt helper: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- helper.Wait() }()
	select {
	case <-waited:
	case <-time.After(30 * time.Second):
		t.Fatal("the interrupt was swallowed: the caller kept running")
	}

	deadline := time.Now().Add(10 * time.Second)
	for descendantIsRunning(t, worker) {
		if time.Now().After(deadline) {
			t.Fatalf("worker pid %d survived the interrupt after its launcher exited", worker)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
