//go:build darwin || linux

package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// availableBytes samples the same open directory before and after a trim.
// Bavail excludes space reserved for privileged writers.
func availableBytes(dir *os.File) (int64, error) {
	var stat unix.Statfs_t
	var err error
	for {
		err = unix.Fstatfs(int(dir.Fd()), &stat)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	runtime.KeepAlive(dir)
	if err != nil {
		return 0, fmt.Errorf("read available blocks: %w", err)
	}
	return checkedAvailable(stat.Bavail, volumeUnit(&stat))
}

func checkedAvailable(blocks uint64, size int64) (int64, error) {
	if size <= 0 || blocks > math.MaxInt64 {
		return 0, fmt.Errorf("invalid available-space measurement (%d blocks of %d bytes)", blocks, size)
	}
	count := int64(blocks)
	if count > math.MaxInt64/size {
		return 0, fmt.Errorf("available byte count overflows int64 (%d blocks of %d bytes)", blocks, size)
	}
	return count * size, nil
}
