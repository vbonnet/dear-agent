//go:build !unix && !windows

package main

import "os"

// singleLogFile declines default selection without proof of a single link.
// Explicit paths remain available.
func singleLogFile(string, os.FileInfo) bool { return false }
