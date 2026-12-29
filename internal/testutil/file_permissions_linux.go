package testutil

import (
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// permissionOverrides are the capabilities that let root ignore a file's mode.
const permissionOverrides = uint32(1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_DAC_READ_SEARCH)

// EnforceFilePermissions makes the kernel apply file modes to the calling test
// even when it runs as root, so a test that expects a permission error checks
// the same thing for every user. Other users already get those errors, so for
// them it does nothing.
//
// The change covers only the test's own goroutine, which stays on one OS thread
// until the test ends. Work the test starts in another goroutine or process is
// not covered.
func EnforceFilePermissions(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		return
	}

	runtime.LockOSThread()
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var original [2]unix.CapUserData
	if err := unix.Capget(&header, &original[0]); err != nil {
		runtime.UnlockOSThread()
		t.Fatalf("read thread capabilities: %v", err)
	}
	limited := original
	limited[0].Effective &^= permissionOverrides
	if err := unix.Capset(&header, &limited[0]); err != nil {
		runtime.UnlockOSThread()
		t.Fatalf("drop file permission overrides: %v", err)
	}
	t.Cleanup(func() {
		// On failure the goroutine keeps its thread, and the Go runtime then
		// discards that thread instead of reusing it for another test.
		if err := unix.Capset(&header, &original[0]); err != nil {
			t.Errorf("restore thread capabilities: %v", err)
			return
		}
		runtime.UnlockOSThread()
	})
}
