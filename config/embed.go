// Package config carries the configuration files dear-agent ships, so a
// binary has them wherever it runs.
package config

import _ "embed"

// RolesYAML is roles.yaml: which models each workflow role uses.
//
//go:embed roles.yaml
var RolesYAML []byte
