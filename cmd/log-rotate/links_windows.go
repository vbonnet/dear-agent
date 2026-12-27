//go:build windows

package main

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// singleLogFile checks the link count on a handle to the selected file.
func singleLogFile(path string, info os.FileInfo) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, current) {
		return false, errors.New("could not confirm the selected file's identity")
	}
	var data windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &data); err != nil {
		return false, err
	}
	return data.NumberOfLinks == 1, nil
}
