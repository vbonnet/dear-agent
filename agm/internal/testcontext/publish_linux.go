package testcontext

import "golang.org/x/sys/unix"

func publishEnvironment(stage, name string) error {
	return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, name, unix.RENAME_NOREPLACE)
}
