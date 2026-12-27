//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// singleLogFile checks the link count on a handle to the selected file.
func singleLogFile(path string, info os.FileInfo) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return false
	}
	var data windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &data) == nil && data.NumberOfLinks == 1
}
