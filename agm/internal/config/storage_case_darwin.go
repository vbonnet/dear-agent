package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Darwin supports both case modes. Ask the directory that will hold .agm,
// without creating a probe in the user's home.
func missingStorageAlias(a, b string) (bool, error) {
	if !strings.EqualFold(a, b) {
		return false, nil
	}
	parent := filepath.Dir(a)
	if other := filepath.Dir(b); parent != other {
		left, leftErr := os.Stat(parent)
		right, rightErr := os.Stat(other)
		if os.IsNotExist(leftErr) || os.IsNotExist(rightErr) {
			return false, nil
		}
		if leftErr != nil || rightErr != nil {
			return false, errors.Join(leftErr, rightErr)
		}
		if !os.SameFile(left, right) {
			return false, nil
		}
	}
	const pcCaseSensitive = 11 // Darwin sys/unistd.h: _PC_CASE_SENSITIVE
	mode, err := unix.Pathconf(parent, pcCaseSensitive)
	if err != nil {
		return false, err
	}
	if mode < 0 {
		return false, fmt.Errorf("cannot determine case sensitivity of %s", parent)
	}
	return mode == 0, nil
}
