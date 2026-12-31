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
		switch {
		case os.IsNotExist(leftErr) && os.IsNotExist(rightErr):
			// On first use there are no directory entries to compare.
			alias, err := missingStorageAlias(a, b)
			if err != nil || !alias {
				return err
			}
		case os.IsNotExist(leftErr) || os.IsNotExist(rightErr):
			return nil
		case leftErr != nil || rightErr != nil:
			return errors.Join(leftErr, rightErr)
		case !os.SameFile(left, right):
			return nil
		}
	}
	return fmt.Errorf("local storage %q and centralized storage %q must not overlap", local, central)
}
