package config_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/config"
	"github.com/vbonnet/dear-agent/pkg/costtrack"
	"github.com/vbonnet/dear-agent/pkg/llm/provider"
	"github.com/vbonnet/dear-agent/pkg/llm/router"
	"github.com/vbonnet/dear-agent/pkg/workflow/roles"
)

func TestRolesYAMLReturnsIndependentData(t *testing.T) {
	first := config.RolesYAML()
	if len(first) == 0 {
		t.Fatal("shipped role data is empty")
	}
	original := bytes.Clone(first)
	first[0] ^= 1
	if !bytes.Equal(config.RolesYAML(), original) {
		t.Fatal("editing a local copy changed the shipped role data")
	}
}

// TestRolesYAMLLoadsEverywhere puts the shipped table through both loaders
// that read it. The router once accepted only bare model ids while this file
// wrote each tier as an object, so workflow-run failed on a table that
// `workflow-roles validate` called fine.
func TestRolesYAMLLoadsEverywhere(t *testing.T) {
	reg, err := roles.LoadBytes(config.RolesYAML())
	if err != nil {
		t.Fatalf("roles.LoadBytes: %v", err)
	}
	cfg, err := router.ParseConfig(config.RolesYAML())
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

// The providers price a call from pkg/costtrack, and the role resolver's
// budget filter reads cost_per_mtok. A model with no costtrack row is recorded
// as costing nothing, which also blinds the budget breaker.
func TestRolesYAMLPricesMatchCostTracking(t *testing.T) {
	reg, err := roles.LoadBytes(config.RolesYAML())
	if err != nil {
		t.Fatalf("roles.LoadBytes: %v", err)
	}
	for name, role := range reg.Roles {
		for _, tier := range []*roles.Tier{role.Primary, role.Secondary, role.Tertiary} {
			if tier == nil {
				continue
			}
			price, ok := costtrack.PricingTable[tier.Model]
			if !ok {
				t.Errorf("role %q: %s has no price in pkg/costtrack", name, tier.Model)
				continue
			}
			if got := (roles.CostPerMTok{Input: price.Input, Output: price.Output}); got != tier.CostPerMTok {
				t.Errorf("role %q: %s costs %+v in roles.yaml and %+v in pkg/costtrack", name, tier.Model, tier.CostPerMTok, got)
			}
		}
	}
}
