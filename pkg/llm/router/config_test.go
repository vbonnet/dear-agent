package router

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

// A tier that is written down but names no model is a mistake, not an empty
// rung: skipping it would quietly shorten the fallback chain.
func TestParseConfig_RejectsTierWithoutModel(t *testing.T) {
	for name, tier := range map[string]string{
		"object without a model": "{effort: max}",
		"empty model id":         `""`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConfig([]byte("roles:\n  reviewer:\n    primary: gpt-6.3-astra\n    secondary: " + tier + "\n"))
			if err == nil {
				t.Fatal("expected an error for a tier without a model")
			}
			for _, want := range []string{"reviewer", "secondary"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}

// A key with nothing after it leaves the rung unset.
func TestParseConfig_SkipsNullTier(t *testing.T) {
	cfg, err := ParseConfig([]byte(`roles:
  reviewer:
    primary: gpt-6.3-astra
    secondary:
    tertiary: claude-opus-5-6
`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	want := []string{"gpt-6.3-astra", "claude-opus-5-6"}
	if got := cfg.Roles["reviewer"].Candidates(); !slices.Equal(got, want) {
		t.Errorf("candidates = %v, want %v", got, want)
	}
}

func TestConfig_MarshalsToAFileItCanRead(t *testing.T) {
	want := &Config{
		Version:     1,
		DefaultRole: "reviewer",
		Roles: map[string]RoleSpec{
			"reviewer": {Primary: "gpt-6.3-astra", Tertiary: "claude-opus-5-6"},
		},
	}
	data, err := yaml.Marshal(want)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("ParseConfig of\n%s: %v", data, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}
}

// A Config built in code may leave Version unset, and the file it writes must
// not then claim version 0.
func TestConfig_MarshalsUnsetVersionAsMissing(t *testing.T) {
	data, err := yaml.Marshal(&Config{Roles: map[string]RoleSpec{"reader": {Primary: "m"}}})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("ParseConfig of\n%s: %v", data, err)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1", cfg.Version)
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
