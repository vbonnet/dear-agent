//go:build !unix

package validator

import "os/exec"

// ownProcessGroup changes nothing here: cancelling cmd stops go test only, and
// the test binary runs on until its own -timeout.
func ownProcessGroup(*exec.Cmd) (stop func()) { return func() {} }
