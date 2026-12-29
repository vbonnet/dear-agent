//go:build linux

package procguard

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func TestApplyNprocLimit(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "10")
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start sleep process: %v", err)
	}
	defer cmd.Process.Kill()

	pid := cmd.Process.Pid

	err := ApplyNprocLimit(pid, 128)
	if err != nil {
		t.Fatalf("ApplyNprocLimit failed: %v", err)
	}
	var got unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_NPROC, nil, &got); err != nil {
		t.Fatalf("read RLIMIT_NPROC of pid %d: %v", pid, err)
	}
	if got.Cur != 128 || got.Max != 128 {
		t.Fatalf("RLIMIT_NPROC of pid %d = %+v, want 128", pid, got)
	}
}

func TestApplyNprocLimit_InvalidPID(t *testing.T) {
	err := ApplyNprocLimit(999999, 128)
	if err == nil {
		t.Fatal("expected error for invalid PID")
	}
}

func TestApplyNprocLimit_CurrentProcess(t *testing.T) {
	// Raising the hard limit takes a privilege that even root can lack, for
	// example in a container. Every process may set the one it already has.
	var current unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &current); err != nil {
		t.Fatalf("read own RLIMIT_NPROC: %v", err)
	}
	t.Cleanup(func() {
		if err := unix.Setrlimit(unix.RLIMIT_NPROC, &current); err != nil {
			t.Errorf("restore own RLIMIT_NPROC: %v", err)
		}
	})
	// Start just below it, so that a call that does nothing is noticed.
	lower := unix.Rlimit{Cur: max(current.Max, 1) - 1, Max: current.Max}
	if err := unix.Setrlimit(unix.RLIMIT_NPROC, &lower); err != nil {
		t.Fatalf("lower own RLIMIT_NPROC: %v", err)
	}
	if err := ApplyNprocLimit(os.Getpid(), current.Max); err != nil {
		t.Fatalf("ApplyNprocLimit on self failed: %v", err)
	}
	var got unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &got); err != nil {
		t.Fatalf("read own RLIMIT_NPROC: %v", err)
	}
	if got.Cur != current.Max || got.Max != current.Max {
		t.Fatalf("own RLIMIT_NPROC = %+v, want %d", got, current.Max)
	}
}
