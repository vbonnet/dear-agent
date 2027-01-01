package testcontext

import "golang.org/x/sys/unix"

func publishEnvironment(stage, name string) error {
	return unix.RenamexNp(stage, name, unix.RENAME_EXCL)
}
