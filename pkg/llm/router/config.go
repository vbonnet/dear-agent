// Package router implements role-based model routing on top of
// pkg/llm/provider. A workflow author names an intent ("research",
// "implementer") and the router picks a concrete model+provider, falling
// through a primary→secondary→tertiary chain when calls fail.
//
// See docs/adr/ADR-012-provider-transport-layer.md for the design.
package router

import (
	"fmt"
	"os"

	"github.com/vbonnet/dear-agent/pkg/workflow/roles"
)

// RoleSpec is the chain of models the router will try for one role.
// An empty rung is skipped; the router walks Primary → Secondary →
// Tertiary in order.
type RoleSpec struct {
	Primary   string `yaml:"primary,omitempty"`
	Secondary string `yaml:"secondary,omitempty"`
	Tertiary  string `yaml:"tertiary,omitempty"`
}

// Candidates returns the non-empty rungs of a RoleSpec in order.
// The router uses this to drive its fallback loop.
func (s RoleSpec) Candidates() []string {
	out := make([]string, 0, 3)
	for _, m := range [...]string{s.Primary, s.Secondary, s.Tertiary} {
		if m != "" {
			out = append(out, m)
		}
	}
	return out
}

// Config is what the router needs from a roles file: each role's models in
// order. Effort, context and cost stay with pkg/workflow/roles. Marshaled, it
// is a valid roles file of bare model ids; read one with ParseConfig, which
// also takes tier objects.
type Config struct {
	Version     int                 `yaml:"version,omitempty"`
	DefaultRole string              `yaml:"default_role,omitempty"`
	Roles       map[string]RoleSpec `yaml:"roles"`
}

// LoadConfig reads and validates a roles config file. The validation is
// intentionally lenient: an empty Roles map is allowed (the router will
// fall through to literal model ids on every call), and unknown fields
// are ignored so newer config files don't break older binaries.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("router: read roles config %q: %w", path, err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		return nil, fmt.Errorf("router: parse roles config %q: %w", path, err)
	}
	return cfg, nil
}

// ParseConfig parses roles config YAML from a byte slice. Useful for
// tests and for callers that have already loaded the file themselves
// (e.g. an embedded fs).
//
// The file format and its checks belong to pkg/workflow/roles. Loading through
// it keeps this package from refusing a file that `workflow-roles validate`
// accepts, or the reverse.
func ParseConfig(data []byte) (*Config, error) {
	reg, err := roles.LoadBytes(data)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Version:     reg.Version,
		DefaultRole: reg.DefaultRole,
		Roles:       make(map[string]RoleSpec, len(reg.Roles)),
	}
	for name, role := range reg.Roles {
		cfg.Roles[name] = RoleSpec{
			Primary:   modelOf(role.Primary),
			Secondary: modelOf(role.Secondary),
			Tertiary:  modelOf(role.Tertiary),
		}
	}
	return cfg, nil
}

func modelOf(tier *roles.Tier) string {
	if tier == nil {
		return ""
	}
	return tier.Model
}
