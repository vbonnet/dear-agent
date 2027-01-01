//go:build !darwin && !linux

package testcontext

import "errors"

// The FreeBSD canary checks compilation only. Inheritance needs both a
// no-replace rename and an open handle to the link itself for rollback.
func projectInheritedAuth(_, _ string) error {
	return errors.ErrUnsupported
}
