//go:build !unix && !windows

package main

import (
	"errors"
	"os"
)

// singleLogFile declines default selection without proof of a single link.
// Explicit paths remain available.
func singleLogFile(string, os.FileInfo) (bool, error) { return false, errors.ErrUnsupported }
