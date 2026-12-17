//go:build linux

package diskledger

import "syscall"

// devKey returns the device number as an inode-key component.
//
// Linux dev_t is 64 bits and is used whole: narrowing it would let two mounts
// whose device numbers share their low 32 bits collide, and the second file
// with a matching inode number would then be dropped as a "hardlink".
func devKey(st *syscall.Stat_t) uint64 { return st.Dev }
