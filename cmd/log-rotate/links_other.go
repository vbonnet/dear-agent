//go:build !unix && !windows

package main

import "os"

// Default selection requires proof of a single link. Explicit paths remain available.
func singleLogFile(string, os.FileInfo) bool { return false }
