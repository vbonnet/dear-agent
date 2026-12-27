//go:build darwin || linux

package main

import (
	"fmt"
	"math"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// Use a single open directory on both sides, even if a path is moved or
// replaced. Bavail excludes space reserved for privileged writers.
func availableBytes(dir *os.File) (int64, error) {
	var stat unix.Statfs_t
	err := unix.Fstatfs(int(dir.Fd()), &stat)
	runtime.KeepAlive(dir)
	if err != nil {
		return 0, err
	}
	return checkedAvailable(stat.Bavail, volumeUnit(&stat))
}

func checkedAvailable(blocks uint64, size int64) (int64, error) {
	if size <= 0 || blocks > math.MaxInt64 {
		return 0, fmt.Errorf("invalid available-space measurement")
	}
	count := int64(blocks)
	if count > math.MaxInt64/size {
		return 0, fmt.Errorf("available byte count overflows int64")
	}
	return count * size, nil
}
