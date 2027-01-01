package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/llm/router"
)

func writeRoles(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "roles.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCmdValidateOK(t *testing.T) {
	path := writeRoles(t, `
roles:
  research:
    primary:
      model: m
`)
	if got := cmdValidate([]string{path}); got != 0 {
		t.Errorf("exit = %d, want 0", got)
	}
}

func TestCmdValidateBadFile(t *testing.T) {
	path := writeRoles(t, `roles:
  bad:
    description: no tiers`)
	if got := cmdValidate([]string{path}); got != 1 {
		t.Errorf("exit = %d, want 1", got)
	}
}

// OK from validate means workflow-run's router can load the file too, so it
// has to refuse what the router refuses.
func TestCmdValidateAgreesWithRouter(t *testing.T) {
	const reader = "roles: {reader: {primary: m}}\n"
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"no version":           {reader, 0},
		"empty version":        {"version:\n" + reader, 0},
		"null version":         {"version: null\n" + reader, 0},
		"fractional version":   {"version: 1.5\n" + reader, 1},
		"float version":        {"version: 1.0\n" + reader, 1},
		"string version":       {"version: '1'\n" + reader, 1},
		"version 1":            {"version: 1\n" + reader, 0},
		"version 0":            {"version: 0\n" + reader, 1},
		"unsupported version":  {"version: 2\n" + reader, 1},
		"known default role":   {"default_role: reader\n" + reader, 0},
		"unknown default role": {"default_role: unknown\n" + reader, 1},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeRoles(t, tc.body)
			if got := cmdValidate([]string{path}); got != tc.want {
				t.Errorf("validate exit = %d, want %d", got, tc.want)
			}
			if _, err := router.LoadConfig(path); (err == nil) != (tc.want == 0) {
				t.Errorf("router error = %v, validate exit wanted %d", err, tc.want)
			}
		})
	}
}

func TestCmdValidateMissingArg(t *testing.T) {
	if got := cmdValidate(nil); got != 2 {
		t.Errorf("exit = %d, want 2", got)
	}
}

func TestCmdListUsesFile(t *testing.T) {
	path := writeRoles(t, `
roles:
  research:
    primary:
      model: m
`)
	if got := cmdList([]string{"--file", path}); got != 0 {
		t.Errorf("exit = %d", got)
	}
}

func TestCmdDescribeKnownRole(t *testing.T) {
	path := writeRoles(t, `
roles:
  research:
    description: "long-context"
    primary:
      model: m
`)
	if got := cmdDescribe([]string{"--file", path, "research"}); got != 0 {
		t.Errorf("exit = %d", got)
	}
}

func TestCmdDescribeUnknownRole(t *testing.T) {
	path := writeRoles(t, `
roles:
  research:
    primary:
      model: m
`)
	if got := cmdDescribe([]string{"--file", path, "ghost"}); got != 1 {
		t.Errorf("exit = %d", got)
	}
}

func TestCmdDescribeMissingArg(t *testing.T) {
	if got := cmdDescribe(nil); got != 2 {
		t.Errorf("exit = %d", got)
	}
}
