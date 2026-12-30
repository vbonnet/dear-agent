package workflows_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Replay the workflow's real shell and jq against GitHub review pages. Only
// the network boundary is replaced, so the verdict is the Actions step output.
func TestGeminiFallbackAttestation(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/gemini-review.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, step := range wf.Jobs["review"].Steps {
		if step.ID == "attestation" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("missing review attestation step")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required on hosted runners")
	}

	const head = "0123456789012345678901234567890123456789"
	const base = "abcdef0123456789abcdef0123456789abcdef01"
	const agy = "gemini-4-neon-high"
	const model = agy + " via Agy"
	const body = "Reviewed head: " + head + "\n\nGemini quota fallback attestation\nReviewer: " + model +
		"\nInput: complete exact diff\nBase SHA: " + base + "\n\nNo actionable findings."
	for _, tc := range []struct {
		name, reviewer, commit, state, text, configured string
		valid                                           bool
	}{
		{"current Agy", "owner", head, "COMMENTED", body, agy, true},
		// The form docs/policies/autonomous-merge.ai.md asks for on a draft.
		{"review of a draft", "owner", head, "COMMENTED", strings.Replace(body, "Gemini quota fallback attestation", "Gemini review", 1), agy, true},
		{"another heading", "owner", head, "COMMENTED", strings.Replace(body, "Gemini quota fallback attestation", "Codex review", 1), agy, false},
		{"second approved model", "owner", head, "COMMENTED", strings.Replace(body, agy, "gemini-4-neon-medium", 1), agy + ",gemini-4-neon-medium", true},
		{"model prefix", "owner", head, "COMMENTED", body, agy + "er,gemini-4-neon-medium", false},
		{"spaced allowlist", "owner", head, "COMMENTED", body, "gemini-4-neon-medium, " + agy + "\n", true},
		{"web line endings", "owner", head, "COMMENTED", strings.ReplaceAll(strings.Replace(body, model, "Gemini Flash-Lite web", 1), "\n", "\r\n"), "", true},
		{"web", "owner", head, "COMMENTED", strings.Replace(body, model, "Gemini Flash-Lite web", 1), agy, true},
		{"unconfigured Agy", "owner", head, "COMMENTED", body, "", false},
		{"changed Agy model", "owner", head, "COMMENTED", strings.Replace(body, agy, "gemini-4-carbon-high", 1), "gemini-4-carbon-high", true},
		{"non-Gemini model", "owner", head, "COMMENTED", strings.Replace(body, agy, "other-model", 1), "other-model", false},
		{"no review text", "owner", head, "COMMENTED", strings.TrimSuffix(body, "No actionable findings."), agy, false},
		{"wrong reviewer", "outsider", head, "COMMENTED", body, agy, false},
		{"no reviewer configured", "", head, "COMMENTED", body, agy, false},
		{"wrong review commit", "owner", base, "COMMENTED", body, agy, false},
		{"wrong claimed head", "owner", head, "COMMENTED", strings.Replace(body, head, base, 1), agy, false},
		{"stale base", "owner", head, "COMMENTED", strings.Replace(body, base, head, 1), agy, false},
		{"base prefix", "owner", head, "COMMENTED", strings.Replace(body, base, base+"0", 1), agy, false},
		{"dismissed", "owner", head, "DISMISSED", body, agy, false},
		{"other model", "owner", head, "COMMENTED", strings.Replace(body, model, "unknown via Agy", 1), agy, false},
		{"partial input", "owner", head, "COMMENTED", strings.Replace(body, "complete exact", "partial", 1), agy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := json.Marshal([]any{map[string]any{
				"user": map[string]string{"login": "owner"}, "commit_id": tc.commit, "state": tc.state, "body": tc.text,
			}})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			out := filepath.Join(dir, "output")
			cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", "gh() { cat; }\n"+script)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + out, "GITHUB_REPOSITORY=owner/repo",
				"PR_NUMBER=1", "AGY_MODELS=" + tc.configured, "REVIEWER=" + tc.reviewer, "HEAD_SHA=" + head, "BASE_SHA=" + base}
			cmd.Stdin = strings.NewReader("[]\n" + string(page))
			if log, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("review step failed: %v\n%s", err, log)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := "valid=false\n"
			if tc.valid {
				want = "valid=true\n"
			}
			if string(got) != want {
				t.Errorf("step returned %q, want %q", got, want)
			}
		})
	}
}
