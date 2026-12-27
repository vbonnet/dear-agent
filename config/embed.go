// Package config carries the configuration files dear-agent ships, so a
// binary has them wherever it runs.
package config

import _ "embed"

//go:embed roles.yaml
var rolesYAML string

// RolesYAML returns a private copy of the shipped role definitions.
func RolesYAML() []byte { return []byte(rolesYAML) }
