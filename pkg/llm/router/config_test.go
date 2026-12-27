package router

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/llm/provider"
	"github.com/vbonnet/dear-agent/pkg/workflow/roles"
)

func TestRoleSpec_Candidates(t *testing.T) {
	cases := []struct {
		spec RoleSpec
		want []string
	}{
		{RoleSpec{}, nil},
		{RoleSpec{Primary: "a"}, []string{"a"}},
		{RoleSpec{Primary: "a", Tertiary: "c"}, []string{"a", "c"}},
		{RoleSpec{Primary: "a", Secondary: "b", Tertiary: "c"}, []string{"a", "b", "c"}},
		{RoleSpec{Secondary: "b"}, []string{"b"}},
	}
	for _, c := range cases {
		got := c.spec.Candidates()
		if len(got) != len(c.want) {
			t.Errorf("Candidates(%+v) length = %d, want %d", c.spec, len(got), len(c.want))
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("Candidates(%+v)[%d] = %q, want %q", c.spec, i, got[i], c.want[i])
			}
		}
	}
}

func TestParseConfig_Minimal(t *testing.T) {
	data := []byte(`version: 1
roles:
  research:
    primary: claude-opus-4-7
`)
	cfg, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1", cfg.Version)
	}
	if cfg.Roles["research"].Primary != "claude-opus-4-7" {
		t.Errorf("research.primary = %q", cfg.Roles["research"].Primary)
	}
}

// TestLoadConfig_ShippedTable loads the file dear-agent ships through both
// loaders that read it. The router once accepted only bare model ids while
// the shipped file wrote each tier as an object, so workflow-run failed on a
// table that `workflow-roles validate` called fine.
func TestLoadConfig_ShippedTable(t *testing.T) {
	path := filepath.Join("..", "..", "..", "config", "roles.yaml")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("router.LoadConfig: %v", err)
	}
	reg, err := roles.LoadFile(path)
	if err != nil {
		t.Fatalf("roles.LoadFile: %v", err)
	}

	if len(cfg.Roles) != len(reg.Roles) {
		t.Errorf("router sees %d roles, registry sees %d", len(cfg.Roles), len(reg.Roles))
	}
	resolver := provider.NewResolver()
	for name, role := range reg.Roles {
		want := []string{role.Primary.Model, role.Secondary.Model, role.Tertiary.Model}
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

func TestParseConfig_AcceptsBareIDsAndTierObjects(t *testing.T) {
	cfg, err := ParseConfig([]byte(`version: 1
roles:
  reviewer:
    description: "independent critic"
    capabilities: [reasoning]
    primary:
      model: gpt-6.3-astra
      effort: max
      cost_per_mtok: {input: 8, output: 40}
    secondary: claude-opus-5-6
`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	want := []string{"gpt-6.3-astra", "claude-opus-5-6"}
	if got := cfg.Roles["reviewer"].Candidates(); !slices.Equal(got, want) {
		t.Errorf("candidates = %v, want %v", got, want)
	}
}

// A tier that is written down but names no model is a typo, not an empty
// rung: skipping it would quietly shorten the fallback chain.
func TestParseConfig_RejectsTierWithoutModel(t *testing.T) {
	_, err := ParseConfig([]byte(`version: 1
roles:
  reviewer:
    primary: gpt-6.3-astra
    secondary: {effort: max}
`))
	if err == nil {
		t.Fatal("expected an error for a tier without a model")
	}
	for _, want := range []string{"reviewer", "secondary"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestParseConfig_EmptyVersionDefaultsToOne(t *testing.T) {
	cfg, err := ParseConfig([]byte("roles: {orchestrator: {primary: gpt-4o}}\n"))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1 (default)", cfg.Version)
	}
}

func TestParseConfig_RejectsUnknownVersion(t *testing.T) {
	_, err := ParseConfig([]byte("version: 99\nroles: {}"))
	if err == nil {
		t.Fatal("expected error for unsupported version")
	}
}

func TestParseConfig_RejectsRoleWithoutCandidates(t *testing.T) {
	_, err := ParseConfig([]byte("version: 1\nroles:\n  empty: {}\n"))
	if err == nil {
		t.Fatal("expected error for role with no candidates")
	}
}

func TestParseConfig_RejectsUnknownDefaultRole(t *testing.T) {
	data := []byte(`version: 1
default_role: missing
roles:
  research: {primary: gpt-4o}
`)
	if _, err := ParseConfig(data); err == nil {
		t.Fatal("expected error for default_role not in roles")
	}
}

func TestParseConfig_AcceptsKnownDefaultRole(t *testing.T) {
	data := []byte(`version: 1
default_role: research
roles:
  research: {primary: gpt-4o}
`)
	cfg, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.DefaultRole != "research" {
		t.Errorf("default_role = %q", cfg.DefaultRole)
	}
}

func TestLoadConfig_FromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "roles.yaml")
	const body = `version: 1
default_role: orchestrator
roles:
  orchestrator:
    primary: claude-sonnet-4-6
    secondary: gemini-2.5-flash
  implementer:
    primary: claude-opus-4-7
    tertiary: gpt-5.5-pro
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Roles["implementer"].Candidates(); len(got) != 2 || got[0] != "claude-opus-4-7" || got[1] != "gpt-5.5-pro" {
		t.Errorf("implementer candidates = %+v", got)
	}
}

func TestLoadConfig_MissingFile(t *testing.T) {
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "no-such-file.yaml")); err == nil {
		t.Fatal("expected error reading missing file")
	}
}
