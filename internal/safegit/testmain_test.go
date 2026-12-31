package safegit

import (
	"os"
	"testing"
)

// TestMain clears the cloud-session marker so the suite tests the same routes
// on every machine; tests of the REST route set it themselves.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("CLAUDE_CODE_REMOTE")
	os.Exit(m.Run())
}
