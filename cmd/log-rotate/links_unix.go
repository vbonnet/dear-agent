//go:build unix

package main

import (
	"os"
	"syscall"
)

// singleLogFile excludes shared inodes because truncation affects every link.
func singleLogFile(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
