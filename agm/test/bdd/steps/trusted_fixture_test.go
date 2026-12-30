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
	var rejected []error
	for _, locate := range []func() (string, error){
		func() (string, error) { return packageSpecBDDRepoRoot(), nil },
		os.UserHomeDir,
	} {
		candidate, err := locate()
		if err == nil {
			candidate, err = filepath.EvalSymlinks(candidate)
		}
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
