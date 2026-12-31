//go:build !unix

package claudecli

import (
	"os"
	"os/exec"
)

// startOwnGroup is a no-op where process groups are not available.
func startOwnGroup(*exec.Cmd) {}

// interruptGroup kills the direct child: there is no portable interrupt.
func interruptGroup(p *os.Process) error { return p.Kill() }

// killGroup is a no-op: interruptGroup already killed the child.
func killGroup(*os.Process) {}
