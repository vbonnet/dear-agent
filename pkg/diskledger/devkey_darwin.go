//go:build darwin

package diskledger

import "syscall"

// devKey returns the device number as an inode-key component.
//
// darwin dev_t is an int32. Reinterpreting its bits as unsigned is lossless,
// which is all an identity used only as a map key needs.
func devKey(st *syscall.Stat_t) uint64 {
	return uint64(uint32(st.Dev)) //nolint:gosec // lossless bit reinterpretation of darwin's int32 dev_t
}
