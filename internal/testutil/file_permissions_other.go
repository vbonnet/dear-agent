//go:build !linux

package testutil

import "testing"

// EnforceFilePermissions makes file modes apply to the calling test. Only Linux
// can take the override away from root for one test, so elsewhere root skips.
func EnforceFilePermissions(t *testing.T) {
	t.Helper()
	SkipIfRoot(t)
}
