package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Moving a directory underneath itself recreates it before rollback. Linking
// it to an ancestor creates a cycle. Compare at the shallower root's depth
// before any mutation, including aliases on case-insensitive volumes.
func checkStorageSeparation(local, central string) error {
	a, b := local, central
	sep := string(filepath.Separator)
	depth := strings.Count(a, sep) - strings.Count(b, sep)
	if depth < 0 {
		a, b, depth = b, a, -depth
	}
	for range depth {
		a = filepath.Dir(a)
	}
	if a != b {
		// Lstat keeps an existing, correctly targeted compatibility link
		// distinct from the central directory it points to.
		left, leftErr := os.Lstat(a)
		right, rightErr := os.Lstat(b)
		if os.IsNotExist(leftErr) || os.IsNotExist(rightErr) {
			return nil
		}
		if err := errors.Join(leftErr, rightErr); err != nil {
			return err
		}
		if !os.SameFile(left, right) {
			return nil
		}
	}
	return fmt.Errorf("local storage %q and centralized storage %q must not overlap", local, central)
}
