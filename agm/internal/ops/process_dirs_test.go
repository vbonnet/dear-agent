package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeProc is a /proc in which process 100 works in /work.
func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	addProcess(t, root, "100")
	if err := os.Symlink("/work", filepath.Join(root, "100", "cwd")); err != nil {
		t.Fatal(err)
	}
	return root
}

func addProcess(t *testing.T, root, pid string) string {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProcessDirsFromProc_SkipsAProcessThatEnded(t *testing.T) {
	root := fakeProc(t)
	addProcess(t, root, "101")

	dirs, err := processDirsFromProc(root)

	if err != nil || !slices.Equal(dirs, []string{"/work"}) {
		t.Errorf("got %v, %v", dirs, err)
	}
}

// One process that is left out is one worktree that looks unused.
func TestProcessDirsFromProc_FailsWhenAProcessOfTheUserCannotBeRead(t *testing.T) {
	for name, hide := range map[string]func(t *testing.T, process string){
		"unreadable": func(t *testing.T, process string) {
			if err := os.WriteFile(filepath.Join(process, "cwd"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"permission denied": func(t *testing.T, process string) {
			if os.Geteuid() == 0 {
				t.Skip("root may read everything")
			}
			if err := os.Chmod(process, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(process, 0o700) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := fakeProc(t)
			hide(t, addProcess(t, root, "102"))

			dirs, err := processDirsFromProc(root)

			if err == nil || !strings.Contains(err.Error(), "process 102") {
				t.Errorf("got %v, %v, want an error that names process 102", dirs, err)
			}
		})
	}
}

// The kernel hides a process from its own user when it holds a capability that
// the reader lacks, as systemd's user manager does.
func TestStartedByThisUser(t *testing.T) {
	for name, tc := range map[string]struct {
		status string
		want   bool
	}{
		"no privileges":                {"CapPrm:\t0000000000000000\n", true},
		"a capability nobody can have": {"Name:\tsystemd\nCapPrm:\t8000000000000000\n", false},
		"privileges unknown":           {"Name:\tsleep\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			process := addProcess(t, t.TempDir(), "103")
			if err := os.Symlink("/work", filepath.Join(process, "cwd")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(process, "status"), []byte(tc.status), 0o600); err != nil {
				t.Fatal(err)
			}

			if got := startedByThisUser(process); got != tc.want {
				t.Errorf("startedByThisUser = %v, want %v", got, tc.want)
			}
		})
	}
}
