//go:build windows

package mergeloop

// lockFile is a no-op on Windows, where mergeloop is not deployed; within one
// process the budget's mutex still serializes reservations.
func lockFile(string) (func(), error) { return func() {}, nil }
