package infra

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReadmePostApplyRulesetIDAssertion(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	infraDir := filepath.Dir(file)
	readme, err := os.ReadFile(filepath.Join(infraDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}

	// Exercise the runbook between the state read and the live plan. The
	// assertions may change shell syntax without changing their contract.
	_, block, ok := strings.Cut(string(readme), "## Post-apply verification\n")
	if !ok {
		t.Fatal("missing post-apply verification")
	}
	_, rest, ok := strings.Cut(block, "tofu state show ")
	if !ok {
		t.Fatal("missing ruleset state read")
	}
	_, rest, _ = strings.Cut(rest, "\n")
	assertions, _, ok := strings.Cut(rest, "\ntofu plan ")
	if !ok || strings.Contains(assertions, "```") {
		t.Fatal("expected assertions before the plan in the same code block")
	}

	pinned, err := os.ReadFile(filepath.Join(infraDir, "testdata", "github_repository_ruleset_state.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Early matches with a large tail used to kill the writer under pipefail.
	script := `set -euo pipefail
state="$(<"$1")"
` + assertions
	for _, tc := range []struct{ name, from, to string }{
		{"pinned state", "", ""},
		{"wrong repository", `"dear-agent"`, `"foreign"`},
		{"wrong resource id", `"18061003"`, `"99"`},
		{"wrong provider id", "= 18061003", "= 99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := strings.Replace(string(pinned), tc.from, tc.to, 1)
			if tc.from != "" && state == string(pinned) {
				t.Fatalf("fixture missing %q", tc.from)
			}
			dir := t.TempDir()
			fixture := filepath.Join(dir, "state.txt")
			if err := os.WriteFile(fixture, []byte(state+strings.Repeat("# padding\n", 128*1024)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", script, "post-apply-verification", fixture)
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "TMPDIR=" + dir}
			output, err := cmd.CombinedOutput()
			if tc.from == "" && err != nil {
				t.Fatalf("rejected pinned state: %v: %s", err, output)
			}
			if tc.from != "" && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1) {
				t.Fatalf("expected a mismatch, got %v: %s", err, output)
			}
		})
	}
}

func TestReadmeRequiresIndependentExactPlanAttestation(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	readmeBytes, err := os.ReadFile(filepath.Join(filepath.Dir(file), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(readmeBytes)

	if got := strings.Count(readme, `printf 'plan_sha256=%s\n'`); got != 3 {
		t.Fatalf("documented plan digest emissions = %d, want 3", got)
	}
	if got := strings.Count(readme, `: "${ATTESTED_PLAN_SHA256:?independent exact-plan attestation required}"`); got != 3 {
		t.Fatalf("documented independent attestation gates = %d, want 3", got)
	}
	for _, required := range []string{
		"without human approval",
		"plan contains a destroy, replacement, state migration, irreversible change",
		"ambiguous effect",
	} {
		if !strings.Contains(readme, required) {
			t.Fatalf("dark-factory saved-plan guidance does not retain %q", required)
		}
	}
	for _, prohibited := range []string{"human reviews exact plan", "plan has been human-reviewed", "human must review a saved plan"} {
		if strings.Contains(readme, prohibited) {
			t.Fatalf("routine saved-plan guidance still requires a human gate via %q", prohibited)
		}
	}
}
