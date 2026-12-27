//go:build unix

package main

import (
	"os"
	"syscall"
)

// singleLogFile excludes shared inodes because truncation affects every link.
func singleLogFile(_ string, info os.FileInfo) (bool, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return false, os.ErrInvalid
	}
	return stat.Nlink == 1, nil
}
