//go:build linux

package diskledger

import (
	"syscall"
	"testing"
)

func TestDeviceIdentityKeepsHighBits(t *testing.T) {
	if sameDevice(&syscall.Stat_t{Dev: 7}, &syscall.Stat_t{Dev: 1<<32 | 7}) {
		t.Fatal("two distinct Linux devices received the same identity")
	}
}
