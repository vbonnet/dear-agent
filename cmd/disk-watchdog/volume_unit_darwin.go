package main

import "golang.org/x/sys/unix"

func volumeUnit(s *unix.Statfs_t) int64 {
	return int64(s.Bsize)
}
