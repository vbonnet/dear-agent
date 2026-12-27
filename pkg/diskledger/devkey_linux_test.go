//go:build linux

package diskledger

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDeviceIdentityKeepsHighBits(t *testing.T) {
	low := syscall.Stat_t{Dev: 7}
	high := syscall.Stat_t{Dev: 1<<32 | 7}
	if sameDevice(&low, &high) {
		t.Fatal("two distinct Linux devices received the same identity")
	}
}

func TestForeignMountIsNotCharged(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	mount, err := os.Stat("/proc")
	if err != nil || statForTest(t, "/proc").Dev == statForTest(t, dir).Dev {
		t.Skip("requires a separate proc filesystem")
	}
	var u Usage
	err = u.visitor(t.Context(), dir, root)("/proc", fs.FileInfoToDirEntry(mount), nil)
	if !errors.Is(err, filepath.SkipDir) || u != (Usage{}) {
		t.Fatalf("foreign mount: got %+v, %v", u, err)
	}
}
