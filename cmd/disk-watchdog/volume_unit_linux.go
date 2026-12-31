package main

import "golang.org/x/sys/unix"

func volumeUnit(s *unix.Statfs_t) int64 {
	// On Linux block counts use f_frsize. Older filesystems may only
	// provide f_bsize.
	if s.Frsize != 0 {
		return int64(s.Frsize)
	}
	return int64(s.Bsize)
}
