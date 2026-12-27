package diskledger

import (
	"errors"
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

func TestEvictionBetweenListingAndMeasurementPreservesRemainingFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"evicted", "retained"} {
		writeFile(t, filepath.Join(dir, name), 4096)
	}
	root, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "evicted"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, err := entries[0].Info(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected evicted entry, got %v", err)
	}
	var usage Usage
	visit := usage.visitor(dir, root)
	for _, entry := range entries {
		if err := visit(filepath.Join(dir, entry.Name()), entry, nil); err != nil {
			t.Fatal(err)
		}
	}
	if usage.Partial || usage.Files != 1 || usage.ApparentBytes != 4096 {
		t.Fatalf("eviction lost or degraded the remaining inventory: %+v", usage)
	}
}

func TestMeasureCountsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.bin"), 8192)
	writeFile(t, filepath.Join(dir, "sub", "b.bin"), 8192)

	got, err := Measure(dir)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if got.Files != 2 {
		t.Errorf("Files = %d, want 2", got.Files)
	}
	if got.ApparentBytes != 16384 {
		t.Errorf("ApparentBytes = %d, want 16384", got.ApparentBytes)
	}
	if got.Partial || got.Dirs != 2 {
		t.Errorf("incomplete regular file inventory: %+v", got)
	}
}

func TestMeasureMissingPathIsZeroNotError(t *testing.T) {
	got, err := Measure(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("Measure on missing path should not error, got %v", err)
	}
	if got.AllocatedBytes != 0 || got.Files != 0 {
		t.Errorf("missing path = %+v, want zero usage", got)
	}
	if !got.Missing {
		t.Error("Missing = false, want true for absent path")
	}
}

func TestMeasureDeduplicatesHardlinks(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig.bin")
	writeFile(t, orig, 65536)
	if err := os.Link(orig, filepath.Join(dir, "link.bin")); err != nil {
		t.Skipf("hardlink unsupported: %v", err)
	}

	got, err := Measure(dir)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if got.Files != 1 {
		t.Errorf("Files = %d, want 1 (hardlink must not double-count)", got.Files)
	}
	var want int64
	for _, name := range []string{dir, orig} {
		info, err := os.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatal("no block accounting available")
		}
		want += int64(stat.Blocks) * 512
	}
	if got.AllocatedBytes != want || got.ApparentBytes != 65536 || got.Dirs != 1 {
		t.Errorf("usage = %+v, want one directory plus one file (%d allocated bytes)", got, want)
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

	cloneUsage, err := Measure(dst)
	if err != nil {
		t.Fatalf("Measure clone: %v", err)
	}
	if cloneUsage.Files != 1 {
		t.Fatalf("clone Files = %d, want 1", cloneUsage.Files)
	}
	if cloneUsage.ApparentBytes != 1<<20 {
		t.Errorf("clone ApparentBytes = %d, want %d", cloneUsage.ApparentBytes, 1<<20)
	}
}

func TestMeasureIgnoresSymlinkTargets(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.bin")
	writeFile(t, outside, 1<<20)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	got, err := Measure(dir)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if got.Files != 0 || got.ApparentBytes != 0 || got.Dirs != 1 || got.Partial {
		t.Errorf("unexpected usage for a directory containing only a link: %+v", got)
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
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	allocated := int64(info.Sys().(*syscall.Stat_t).Blocks) * 512
	got, err := Measure(file)
	if err != nil || got.ApparentBytes != apparent || got.AllocatedBytes != allocated || got.Files != 1 || got.Partial {
		t.Fatalf("sparse file: got %+v, %v, want %d referenced bytes and %d apparent", got, err, allocated, apparent)
	}
	t.Logf("sparse file: %d referenced bytes, %d apparent", allocated, apparent)
}
