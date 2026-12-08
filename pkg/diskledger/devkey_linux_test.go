//go:build linux

package diskledger

import (
	"io/fs"
	"syscall"
	"testing"
	"time"
)

type statInfo struct{ st *syscall.Stat_t }

func (s statInfo) Name() string       { return "f" }
func (s statInfo) Size() int64        { return s.st.Size }
func (s statInfo) Mode() fs.FileMode  { return 0 }
func (s statInfo) ModTime() time.Time { return time.Time{} }
func (s statInfo) IsDir() bool        { return false }
func (s statInfo) Sys() any           { return s.st }

// Two mounts whose device numbers share their low 32 bits, each holding a file
// with the same inode number, are two files. Narrowing dev_t made them one key
// and dropped the second as a "hardlink".
func TestStatUsageKeepsFullLinuxDeviceNumber(t *testing.T) {
	low := statInfo{&syscall.Stat_t{Dev: 7, Ino: 42, Blocks: 8}}
	high := statInfo{&syscall.Stat_t{Dev: 1<<32 | 7, Ino: 42, Blocks: 8}}

	k1, _, ok1 := statUsage(low)
	k2, _, ok2 := statUsage(high)
	if !ok1 || !ok2 {
		t.Fatal("statUsage rejected a syscall.Stat_t")
	}
	if k1 == k2 {
		t.Errorf("devices 0x%x and 0x%x produced the same inode key %+v", uint64(7), uint64(1<<32|7), k1)
	}
}
