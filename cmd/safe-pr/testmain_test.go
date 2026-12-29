package main

import (
	"os"
	"testing"
)

// TestMain clears the cloud-session marker and gh's repository choice so the
// suite tests the same routes on every machine; tests of the REST route set them
// themselves.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("CLAUDE_CODE_REMOTE")
	_ = os.Unsetenv("GH_REPO")
	os.Exit(m.Run())
}
