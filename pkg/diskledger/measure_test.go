//go:build unix

package diskledger

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func statForTest(t *testing.T, path string) *syscall.Stat_t {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		t.Fatalf("no block accounting for %s", path)
	}
	return stat
}

func referencedBytes(t *testing.T, paths ...string) int64 {
	t.Helper()
	var total int64
	for _, path := range paths {
		total += int64(statForTest(t, path).Blocks) * 512
	}
	return total
}

func TestWalkWhileNamesChange(t *testing.T) {
	for _, action := range []string{"evict", "rename"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			writeFile(t, a, 4096)
			writeFile(t, b, 4096)
			root, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var u Usage
			visit := u.visitor(t.Context(), dir, root)
			for i, entry := range entries {
				if i == 0 && action == "evict" {
					err = os.Rename(a, a+".gone")
				}
				if i == 1 && action == "rename" {
					err = os.Rename(a, b)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := visit(filepath.Join(dir, entry.Name()), entry, nil); err != nil {
					t.Fatal(err)
				}
			}
			if u.Partial || u.Files != 1 || u.ApparentBytes != 4096 {
				t.Fatalf("expected one file after %s: %+v", action, u)
			}
		})
	}
}

func TestMeasureCountsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "sub", "b")
	writeFile(t, a, 8192)
	writeFile(t, b, 8192)
	got, err := Measure(dir)
	want := referencedBytes(t, dir, a, filepath.Dir(b), b)
	if err != nil || got.Files != 2 || got.Dirs != 2 || got.ApparentBytes != 16384 || got.AllocatedBytes != want || got.Partial {
		t.Fatalf("expected two files, two directories and %d referenced bytes: %+v, %v", want, got, err)
	}
}

func TestMeasureMissingPathIsZeroNotError(t *testing.T) {
	got, err := Measure(filepath.Join(t.TempDir(), "missing"))
	if err != nil || got != (Usage{Missing: true}) {
		t.Fatalf("missing root: %+v, %v", got, err)
	}
}

func TestMeasureCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := MeasureContext(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled walk: %v", err)
	}
}

func TestFileCannotBeUsedAsDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, 8192)
	for _, suffix := range []string{"/", "/.//"} {
		if u, err := Measure(file + suffix); !errors.Is(err, syscall.ENOTDIR) || u != (Usage{}) {
			t.Errorf("regular file with %q: got %+v, %v", suffix, u, err)
		}
	}
}

func TestCancelBetweenFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a"), 4096)
	writeFile(t, filepath.Join(dir, "b"), 8192)
	root, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var u Usage
	visit := u.visitor(ctx, dir, root)
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		err := visit(path, entry, walkErr)
		if u.Files == 1 {
			cancel()
		}
		return err
	})
	if !errors.Is(err, context.Canceled) || !u.Partial || u.Files != 1 || u.ApparentBytes != 4096 {
		t.Fatalf("cancel after one file: %+v, %v", u, err)
	}
}

func TestForeignMountIsNotCharged(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	mount, err := os.Stat("/dev")
	if err != nil || statForTest(t, "/dev").Dev == statForTest(t, dir).Dev {
		t.Skip("requires a separate device filesystem")
	}
	var u Usage
	err = u.visitor(t.Context(), dir, root)("/dev", fs.FileInfoToDirEntry(mount), nil)
	if !errors.Is(err, filepath.SkipDir) || u != (Usage{}) {
		t.Fatalf("foreign mount: got %+v, %v", u, err)
	}
}

func TestMeasureDeduplicatesHardlinks(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig")
	writeFile(t, orig, 65536)
	if err := os.Link(orig, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	got, err := Measure(dir)
	want := referencedBytes(t, dir, orig)
	if err != nil || got.Files != 1 || got.Dirs != 1 || got.ApparentBytes != 65536 || got.AllocatedBytes != want {
		t.Fatalf("expected one directory and one inode with %d referenced bytes: %+v, %v", want, got, err)
	}
}

// The same file length must be reported even if APFS shares its extents.
func TestMeasureReportsCloneLength(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("clonefile is APFS/darwin-specific")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeFile(t, filepath.Join(src, "big.bin"), 1<<20)

	dst := filepath.Join(dir, "clone")
	if err := exec.Command("cp", "-c", "-R", src, dst).Run(); err != nil {
		t.Skipf("cp -c (clonefile) unavailable: %v", err)
	}

	got, err := Measure(dst)
	want := referencedBytes(t, dst, filepath.Join(dst, "big.bin"))
	if err != nil || got.Files != 1 || got.ApparentBytes != 1<<20 || got.AllocatedBytes != want {
		t.Fatalf("clone: %+v, %v, want %d referenced bytes", got, err, want)
	}
}

func TestMeasureIgnoresSymlinkTargets(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.bin")
	writeFile(t, outside, 1<<20)
	for name, target := range map[string]string{"file": outside, "dir": filepath.Dir(outside)} {
		link := filepath.Join(dir, name)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		for _, spelling := range []string{link, link + "/", link + "/.//"} {
			if got, err := Measure(spelling); err != nil || got != (Usage{}) {
				t.Errorf("root symlink %q: %+v, %v", spelling, got, err)
			}
		}
	}
	got, err := Measure(dir)
	if err != nil || got != (Usage{Dirs: 1, AllocatedBytes: referencedBytes(t, dir)}) {
		t.Errorf("directory containing only links: %+v, %v", got, err)
	}
}

func TestMeasurePreservesReadableSiblings(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "a")
	writeFile(t, filepath.Join(blocked, "hidden"), 16384)
	writeFile(t, filepath.Join(dir, "z"), 8192)
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
	if _, err := os.ReadDir(blocked); !errors.Is(err, os.ErrPermission) {
		t.Skipf("requires an unreadable subtree, got %v", err)
	}
	got, err := Measure(dir)
	if err != nil || !got.Partial || got.Missing || got.Files != 1 || got.ApparentBytes != 8192 {
		t.Fatalf("expected only the readable sibling and a partial result, got %+v, %v", got, err)
	}
}

func TestMeasureSparseFileUsesReportedBlocks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sparse")
	writeFile(t, file, 4096)
	const apparent = 64 << 20
	if err := os.Truncate(file, apparent); err != nil {
		t.Fatal(err)
	}
	allocated := referencedBytes(t, file)
	got, err := Measure(file)
	if err != nil || got.ApparentBytes != apparent || got.AllocatedBytes != allocated || got.Files != 1 || got.Partial {
		t.Fatalf("sparse file: got %+v, %v, want %d referenced bytes and %d apparent", got, err, allocated, apparent)
	}
	t.Logf("sparse file: %d referenced bytes, %d apparent", allocated, apparent)
}
