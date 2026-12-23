//go:build unix && !linux && !darwin

package diskledger

import "syscall"

// devKey returns the device number as an inode-key component, widened
// without narrowing so distinct devices never share a key.
func devKey(st *syscall.Stat_t) uint64 { return uint64(st.Dev) }
