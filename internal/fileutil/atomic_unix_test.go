//go:build unix

package fileutil

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func requireUnreadableDir(t *testing.T, dir string) {
	t.Helper()
	if f, err := os.Open(dir); err == nil {
		_ = f.Close()
		t.Skip("directory can still be opened")
	} else if !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
}

func restoreReadAccess(t *testing.T, dirs ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, dir := range dirs {
			if err := os.Chmod(dir, 0o700); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Error(err)
			}
		}
	})
}

func TestMkdirAllDurable_UnreadableNewAncestor(t *testing.T) {
	for _, name := range []string{"direct", "through link"} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			first := filepath.Join(base, "new")
			path := filepath.Join(first, "nested")
			if name == "through link" {
				deep := filepath.Join(base, "target", "deep")
				if err := os.MkdirAll(deep, 0o700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(base, "link")
				if err := os.Symlink(deep, link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				first = filepath.Join(base, "target", "new")
				path = link + "/../new/nested"
			}
			restoreReadAccess(t, first, filepath.Join(first, "nested"))
			err := MkdirAllDurable(path, 0o300)
			requireUnreadableDir(t, first)
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("MkdirAllDurable = %v, want a denied sync of the newly created ancestor", err)
			}
		})
	}
}

func TestMkdirAllDurable_ThroughExistingSearchOnlyAncestor(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "new")
	guard := filepath.Join(base, "existing")
	writable := filepath.Join(guard, "writable")
	leaf := filepath.Join(writable, "leaf")
	if err := os.MkdirAll(writable, 0o700); err != nil {
		t.Fatal(err)
	}
	restoreReadAccess(t, missing, guard, leaf)
	if err := os.Chmod(guard, 0o111); err != nil {
		t.Fatal(err)
	}
	requireUnreadableDir(t, guard)
	// The first missing component need not start an entirely new subtree.
	if err := MkdirAllDurable(missing+"/../existing/writable/leaf", 0o300); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(leaf); err != nil || !info.IsDir() {
		t.Fatalf("leaf = %v, %v", info, err)
	}
}

func TestAtomicWrite_UmaskHidesNewAncestor(t *testing.T) {
	base := t.TempDir()
	if os.Getenv("FILEUTIL_UMASK_CHILD") != "1" {
		// Surface a privileged runner's skip in the parent test.
		probe := filepath.Join(base, "probe")
		if err := os.Mkdir(probe, 0o300); err != nil {
			t.Fatal(err)
		}
		restoreReadAccess(t, probe)
		requireUnreadableDir(t, probe)
		// umask is process-wide, even while other tests are running.
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestAtomicWrite_UmaskHidesNewAncestor$")
		cmd.Env = []string{"FILEUTIL_UMASK_CHILD=1", "TMPDIR=" + base}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated umask test: %v\n%s", err, out)
		}
		return
	}
	first := filepath.Join(base, "first")
	parent := filepath.Join(first, "parent")
	path := filepath.Join(parent, "state")
	restoreReadAccess(t, first, parent)
	old := syscall.Umask(0o400)
	err := AtomicWrite(path, []byte("state"), 0o600)
	syscall.Umask(old)
	requireUnreadableDir(t, first)
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("AtomicWrite = %v, want a denied directory sync", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("destination visible after denied ancestor sync, stat = %v", err)
	}
}
