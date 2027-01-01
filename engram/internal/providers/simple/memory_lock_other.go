//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package simple

import (
	"os"
	"path/filepath"

	"github.com/rogpeppe/go-internal/lockedfile"
)

// Windows requires a regular file for the lock. Keep the sidecar in place
// across releases so waiting writers always share the same file identity.
func lockNamespace(path string) (func(), error) {
	lock := filepath.Join(filepath.Dir(path), ".memory.lock")
	f, err := lockedfile.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
