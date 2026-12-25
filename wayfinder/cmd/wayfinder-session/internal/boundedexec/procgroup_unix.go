//go:build darwin || linux

package boundedexec

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// configureProcessGroup puts the command in its own process group so that
// cancellation can address the whole tree.
//
// exec.CommandContext's default cancel signals only the direct child. For the
// commands Wayfinder gates run, that child is a launcher: `go test` spawns
// per-package binaries, npm spawns a script, a provider CLI spawns a worker.
// Killing the launcher alone leaves those descendants running past the gate's
// own failure report, still holding the inherited output pipes and still
// mutating build caches. Bounding the caller's wait without this hides the leak.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessTree kills the command's whole process group.
func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	// The negative PID addresses the group. Safe here because os/exec invokes
	// Cancel before reaping, so the PID still names this group and cannot have
	// been recycled.
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		// Already gone. Reported distinctly because "nothing to kill" is not
		// the same as "we killed it", and the classification depends on that.
		return os.ErrProcessDone
	}
	return err
}

// terminateGroup kills whatever is left of the command's process group on the
// interrupt path, after Wait has returned.
//
// classifyOutcome deliberately does not do this on an ordinary exit, because a
// reaped leader's PID may no longer name its group. Here the kill is worth that
// narrow risk: while any member of the group is alive the kernel cannot reuse
// its ID, so a surviving worker is what the signal reaches, and a group with no
// members left simply reports ESRCH. Without it, an interrupted gate leaves the
// worker running and changing build output after the operator cancelled.
func terminateGroup(cmd *exec.Cmd) {
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// endedByCancellation reports whether the cancellation kill is what ended the
// process: cancellation must have reached it, and it must have died of the
// SIGKILL that killProcessTree sends. A tool that crashed on its own, say with
// SIGSEGV, just before the deadline is still signalled, and its group kill can
// still succeed against the unreaped zombie, so "signalled" alone would relabel
// that crash as a timeout and discard its real failure.
func endedByCancellation(state *os.ProcessState, cancelled bool) bool {
	if !cancelled {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		return !state.Exited()
	}
	return status.Signaled() && status.Signal() == syscall.SIGKILL
}

// reraiseGrace bounds how long reraise waits for a re-sent signal to end the
// process before exiting explicitly. Delivery to the current process is
// asynchronous in Go, so the wait is what keeps a default-disposition signal
// reported as itself rather than as an exit status.
const reraiseGrace = 2 * time.Second

// reraise re-sends the signal that this package absorbed, after the handler has
// been restored, so the interrupt still terminates Wayfinder itself and does so
// as the signal the supervisor actually sent.
//
// It never returns. A signal the process inherited as ignored is delivered and
// discarded, so if the re-sent signal has not ended the process within
// reraiseGrace, reraise exits with the conventional 128+signal status rather
// than letting the caller carry on after the operator cancelled it.
func reraise(sig os.Signal) {
	unixSig, ok := sig.(syscall.Signal)
	if !ok {
		unixSig = syscall.SIGINT
	}
	if err := syscall.Kill(os.Getpid(), unixSig); err == nil {
		time.Sleep(reraiseGrace)
	}
	os.Exit(signalExitCode(unixSig))
}

// signalExitCode is the conventional shell status for death by a signal.
func signalExitCode(sig syscall.Signal) int { return 128 + int(sig) }
