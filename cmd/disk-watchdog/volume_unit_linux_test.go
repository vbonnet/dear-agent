package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestAvailableSpaceUsesFilesystemAllocationUnit(t *testing.T) {
	for _, tc := range []struct {
		stat unix.Statfs_t
		want int64
	}{
		{unix.Statfs_t{Bsize: 8192, Frsize: 4096}, 4096},
		{unix.Statfs_t{Bsize: 8192}, 8192},
	} {
		if got := volumeUnit(&tc.stat); got != tc.want {
			t.Errorf("available-space multiplier = %d, want %d", got, tc.want)
		}
	}
}
