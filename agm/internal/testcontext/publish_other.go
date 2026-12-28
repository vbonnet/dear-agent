//go:build !darwin && !linux

package testcontext

import "errors"

// Do not fall back to a rename that can overwrite a concurrent creator.
func publishEnvironment(stage, name string) error {
	return errors.ErrUnsupported
}
