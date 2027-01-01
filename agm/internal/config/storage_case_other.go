//go:build !darwin

package config

// Keep bytewise comparison where no Darwin directory-mode query is available.
func missingStorageAlias(_, _ string) (bool, error) {
	return false, nil
}
