package workflows_test

import (
	"os"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

type dependabotGroup struct {
	AppliesTo   string   `yaml:"applies-to"`
	Patterns    []string `yaml:"patterns"`
	UpdateTypes []string `yaml:"update-types"`
}

// dependabot-automerge.yml reads a grouped PR as its highest update type, so a
// major bump inside the group would stop every other bump in it. ADR-030 has
// the reason why only Go modules are grouped.
func TestDependabotGroupsMinorAndPatchGoModules(t *testing.T) {
	raw, err := os.ReadFile("../../.github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Updates []struct {
			Ecosystem string                     `yaml:"package-ecosystem"`
			Groups    map[string]dependabotGroup `yaml:"groups"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	groups := map[string]map[string]dependabotGroup{}
	for _, update := range config.Updates {
		groups[update.Ecosystem] = update.Groups
	}
	if got, ok := groups["github-actions"]; !ok || len(got) != 0 {
		t.Errorf("github-actions must be updated without a group, got %v", got)
	}
	if len(groups["gomod"]) != 1 {
		t.Fatalf("gomod has %d groups, want 1", len(groups["gomod"]))
	}
	for name, group := range groups["gomod"] {
		if group.AppliesTo != "version-updates" || !slices.Equal(group.Patterns, []string{"*"}) {
			t.Errorf("group %s covers %q %q, want every version update", name, group.AppliesTo, group.Patterns)
		}
		if !slices.Equal(group.UpdateTypes, []string{"minor", "patch"}) {
			t.Errorf("group %s takes %q, want minor and patch only", name, group.UpdateTypes)
		}
	}
}
