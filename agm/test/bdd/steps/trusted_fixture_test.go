//go:build darwin || linux

package steps

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// trustedFixtureParent returns a directory whose ancestry passes the check under
// test: the checkout, or the home directory when the checkout sits in a
// directory of another user.
func trustedFixtureParent(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("find home directory: %v", err)
	}
	var rejected []error
	for _, candidate := range []string{packageSpecBDDRepoRoot(), home} {
		candidate, err := filepath.EvalSymlinks(candidate)
		if err == nil {
			err = validateTrustedCanonicalAncestry("fixture parent", candidate)
		}
		if err == nil {
			return candidate
		}
		rejected = append(rejected, err)
	}
	t.Fatalf("no trusted parent for the executable fixture: %v", errors.Join(rejected...))
	return ""
}
