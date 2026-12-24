//go:build unix

package claudecli

import (
	"os"
	"os/exec"
	"syscall"
)

// startOwnGroup puts the CLI in a new process group so an interrupt or kill
// reaches every process it starts (a version-manager shim, node, hooks), not
// only the direct child.
func startOwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// interruptGroup sends SIGINT to the CLI's process group.
func interruptGroup(p *os.Process) error {
	return syscall.Kill(-p.Pid, syscall.SIGINT)
}

// killGroup sends SIGKILL to whatever is left in the CLI's process group.
// The group is empty after a clean run, and the error is ignored.
func killGroup(p *os.Process) {
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
}
