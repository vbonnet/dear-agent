package workflows_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type dependabotGroup struct {
	AppliesTo   string   `yaml:"applies-to"`
	Patterns    []string `yaml:"patterns"`
	Excluded    []string `yaml:"exclude-patterns"`
	UpdateTypes []string `yaml:"update-types"`
}

// dependabot-automerge.yml reads a grouped PR as its highest update type, so a
// major bump inside the group would stop every other bump in it. ADR-030 has
// the reasons why only Go modules are grouped and why tailscale.com is left out.
func TestDependabotGroupsMinorAndPatchGoModules(t *testing.T) {
	raw, err := os.ReadFile("../../.github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDependabotGroups(raw); err != nil {
		t.Error(err)
	}
}

func TestDependabotGroupsCheckReadsEveryEntry(t *testing.T) {
	const (
		actions     = "{package-ecosystem: github-actions}"
		goModules   = "{package-ecosystem: gomod, groups: {go: {applies-to: version-updates, patterns: ['*'], exclude-patterns: [tailscale.com], update-types: [minor, patch]}}}"
		allModules  = "{package-ecosystem: gomod, groups: {go: {applies-to: version-updates, patterns: ['*'], update-types: [minor, patch]}}}"
		moreLeftOut = "{package-ecosystem: gomod, groups: {go: {applies-to: version-updates, patterns: ['*'], exclude-patterns: [tailscale.com, 'golang*'], update-types: [minor, patch]}}}"
		withMajors  = "{package-ecosystem: gomod, groups: {go: {applies-to: version-updates, patterns: ['*'], exclude-patterns: [tailscale.com]}}}"
		someModules = "{package-ecosystem: gomod, groups: {go: {applies-to: version-updates, patterns: ['golang*'], update-types: [minor, patch]}}}"
		grouped     = "{package-ecosystem: github-actions, groups: {all: {patterns: ['*']}}}"
	)
	for _, tc := range []struct {
		name    string
		entries []string
		want    string
	}{
		{"both as they should be", []string{goModules, actions, goModules}, ""},
		{"majors in the first entry", []string{withMajors, goModules, actions}, "want minor and patch only"},
		{"some modules only", []string{someModules, actions}, "want every version update"},
		{"tailscale.com inside the group", []string{allModules, actions}, "want only tailscale.com"},
		{"another module left out too", []string{moreLeftOut, actions}, "want only tailscale.com"},
		{"grouped Actions in the first entry", []string{grouped, actions, goModules}, "without a group"},
		{"no Actions", []string{goModules}, "github-actions is not updated"},
		{"no Go modules", []string{actions}, "gomod is not updated"},
	} {
		err := checkDependabotGroups([]byte("updates: [" + strings.Join(tc.entries, ", ") + "]"))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

func checkDependabotGroups(raw []byte) error {
	var config struct {
		Updates []struct {
			Ecosystem string                     `yaml:"package-ecosystem"`
			Groups    map[string]dependabotGroup `yaml:"groups"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return err
	}
	missing := []string{"github-actions", "gomod"}
	for _, update := range config.Updates {
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == update.Ecosystem })
		switch update.Ecosystem {
		case "github-actions":
			if len(update.Groups) != 0 {
				return fmt.Errorf("github-actions must be updated without a group, got %v", update.Groups)
			}
		case "gomod":
			if len(update.Groups) != 1 {
				return fmt.Errorf("a gomod entry has %d groups, want 1", len(update.Groups))
			}
		}
		for name, group := range update.Groups {
			if group.AppliesTo != "version-updates" || !slices.Equal(group.Patterns, []string{"*"}) {
				return fmt.Errorf("group %s covers %q %q, want every version update", name, group.AppliesTo, group.Patterns)
			}
			if !slices.Equal(group.Excluded, []string{"tailscale.com"}) {
				return fmt.Errorf("group %s leaves out %q, want only tailscale.com", name, group.Excluded)
			}
			if !slices.Equal(group.UpdateTypes, []string{"minor", "patch"}) {
				return fmt.Errorf("group %s takes %q, want minor and patch only", name, group.UpdateTypes)
			}
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("%s is not updated", missing[0])
	}
	return nil
}
