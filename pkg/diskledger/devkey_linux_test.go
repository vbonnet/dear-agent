//go:build linux

package diskledger

import (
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
