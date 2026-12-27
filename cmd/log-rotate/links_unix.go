//go:build unix

package main

import (
	"os"
	"syscall"
)

// Truncating a shared inode also changes every name outside the selected logs.
func singleLogFile(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
