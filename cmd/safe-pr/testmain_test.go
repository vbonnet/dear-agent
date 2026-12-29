package main

import (
	"os"
	"testing"
)

// TestMain clears the cloud-session marker and gh's host and repository so the
// suite tests the same routes on every machine; tests of the REST route set them
// themselves.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("CLAUDE_CODE_REMOTE")
	_ = os.Unsetenv("GH_REPO")
	_ = os.Unsetenv("GH_HOST")
	os.Exit(m.Run())
}
