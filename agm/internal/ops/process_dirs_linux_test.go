package ops

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const beProtectedProcess = "AGM_TEST_BE_PROTECTED_PROCESS"

// Login helpers and ssh-agent protect themselves from the user who runs them.
// They are on every desktop, and the sweep has to work beside them.
func TestProcessWorkingDirs_WorksBesideAProtectedProcess(t *testing.T) {
	if os.Getenv(beProtectedProcess) != "" {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("ready\n")
		_, _ = os.Stdin.Read(make([]byte, 1)) // until the parent closes it
		return
	}
	protected := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	protected.Env = append(os.Environ(), beProtectedProcess+"=1")
	stdin, err := protected.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := protected.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := protected.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = protected.Wait()
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the protected process says %q, %v", line, err)
	}

	if _, err := ProcessWorkingDirs(); err != nil {
		t.Errorf("one protected process stops every sweep: %v", err)
	}
}

// The kernel hides a process from its own user when it holds a capability that
// the reader lacks, as systemd's user manager does.
func TestStartedByThisUser(t *testing.T) {
	for name, tc := range map[string]struct {
		status string
		want   bool
	}{
		"no privileges":                 {"CapPrm:\t0000000000000000\n", true},
		"a capability nobody can have":  {"Name:\tsystemd\nCapPrm:\t8000000000000000\n", false},
		"privileges unknown":            {"Name:\tsleep\n", true},
		"it ended before the last look": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			process := addProcess(t, t.TempDir(), "103")
			if err := os.Symlink("/work", filepath.Join(process, "cwd")); err != nil {
				t.Fatal(err)
			}
			if tc.status != "" {
				if err := os.WriteFile(filepath.Join(process, "status"), []byte(tc.status), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if got := startedByThisUser(process); got != tc.want {
				t.Errorf("startedByThisUser = %v, want %v", got, tc.want)
			}
		})
	}
}
