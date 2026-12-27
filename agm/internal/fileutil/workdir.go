package fileutil

import (
	"fmt"
	"os"
)

// WorkingDir returns the folder this process runs in, or an error when that
// folder is gone. os.Getwd alone does not tell: macOS goes on naming a folder
// after it was deleted, and what is started there fails.
func WorkingDir() (string, error) {
	return workingDir(os.Getwd)
}

func workingDir(getwd func() (string, error)) (string, error) {
	dir, err := getwd()
	if err != nil {
		return "", err
	}
	here, err := os.Stat(".")
	if err != nil {
		return "", err
	}
	named, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !os.SameFile(here, named) { // deleted, and made again since
		return "", fmt.Errorf("%s is no longer the folder this process runs in", dir)
	}
	return dir, nil
}
