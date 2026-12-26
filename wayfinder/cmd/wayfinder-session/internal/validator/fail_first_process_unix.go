//go:build unix

package validator

import (
	"errors"
	"os/exec"
	"syscall"
)

// ownProcessGroup makes cancelling cmd stop everything it started: go test
// killed on its own leaves the test binary running. Call the returned function
// once cmd has ended, to stop what a test left in the background.
func ownProcessGroup(cmd *exec.Cmd) (stop func()) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	return func() { _ = cmd.Cancel() } //nolint:errcheck // usually nothing is left to stop
}
