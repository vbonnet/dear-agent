package config_test

import (
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/config"
	"github.com/vbonnet/dear-agent/pkg/llm/provider"
	"github.com/vbonnet/dear-agent/pkg/llm/router"
	"github.com/vbonnet/dear-agent/pkg/workflow/roles"
)

// TestRolesYAMLLoadsEverywhere puts the shipped table through both loaders
// that read it. The router once accepted only bare model ids while this file
// wrote each tier as an object, so workflow-run failed on a table that
// `workflow-roles validate` called fine.
func TestRolesYAMLLoadsEverywhere(t *testing.T) {
	reg, err := roles.LoadBytes(config.RolesYAML)
	if err != nil {
		t.Fatalf("roles.LoadBytes: %v", err)
	}
	cfg, err := router.ParseConfig(config.RolesYAML)
	if err != nil {
		t.Fatalf("router.ParseConfig: %v", err)
	}

	if len(cfg.Roles) != len(reg.Roles) {
		t.Errorf("router sees %d roles, registry sees %d", len(cfg.Roles), len(reg.Roles))
	}
	resolver := provider.NewResolver()
	for name, role := range reg.Roles {
		var want []string
		for _, tier := range []*roles.Tier{role.Primary, role.Secondary, role.Tertiary} {
			if tier != nil {
				want = append(want, tier.Model)
			}
		}
		got := cfg.Roles[name].Candidates()
		if !slices.Equal(got, want) {
			t.Errorf("role %q: router candidates = %v, registry tiers = %v", name, got, want)
		}
		for _, model := range got {
			if _, _, err := resolver.Resolve(model); err != nil {
				t.Errorf("role %q: %v", name, err)
			}
		}
	}
}
