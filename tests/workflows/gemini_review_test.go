package workflows_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Replay the workflow's real shell and jq against GitHub review pages. Only
// the network boundary is replaced, so the verdict is the Actions step output.
func TestGeminiFallbackAttestation(t *testing.T) {
	script := geminiStep(t, "attestation")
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
		// The form docs/policies/autonomous-merge.ai.md asks for.
		{"agent's review", "owner", head, "COMMENTED", strings.Replace(body, "Gemini quota fallback attestation", "Gemini review", 1), agy, true},
		{"another heading", "owner", head, "COMMENTED", strings.Replace(body, "Gemini quota fallback attestation", "Codex review", 1), agy, false},
		{"second approved model", "owner", head, "COMMENTED", strings.Replace(body, agy, "gemini-4-neon-medium", 1), agy + ",gemini-4-neon-medium", true},
		{"model prefix", "owner", head, "COMMENTED", body, agy + "er,gemini-4-neon-medium", false},
		{"spaced allowlist", "owner", head, "COMMENTED", body, "gemini-4-neon-medium, " + agy + "\n", true},
		{"web line endings", "owner", head, "COMMENTED", strings.ReplaceAll(strings.Replace(body, model, "Gemini Flash-Lite web", 1), "\n", "\r\n"), "", true},
		{"web", "owner", head, "COMMENTED", strings.Replace(body, model, "Gemini Flash-Lite web", 1), agy, true},
		{"Google's cloud", "owner", head, "COMMENTED", strings.Replace(body, model, "Gemini Pro via Antigravity cloud", 1), "", true},
		{"weaker model in Google's cloud", "owner", head, "COMMENTED", strings.Replace(body, model, "Gemini Flash via Antigravity cloud", 1), agy, false},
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

// A list that can't be read must fail the run. Taken for "no review", it would
// put a reviewed commit back to waiting.
func TestGeminiReviewListFailureFailsTheRun(t *testing.T) {
	script := geminiStep(t, "attestation")
	for name, gh := range map[string]string{
		"refused":  "echo '[]'; return 1",
		"not JSON": "echo 'Bad gateway'",
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "output")
			cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", "gh() { "+gh+"; }\n"+script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + out}
			if log, err := cmd.CombinedOutput(); err == nil {
				t.Errorf("the step passed: %s", log)
			}
			if got, _ := os.ReadFile(out); len(got) != 0 {
				t.Errorf("the step reported %q", got)
			}
		})
	}
}

func TestGeminiStatusWaitsForTheReview(t *testing.T) {
	script := geminiStep(t, "status")
	for valid, state := range map[string]string{"true": "success", "false": "pending", "": "pending"} {
		t.Run("valid="+valid, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", "gh() { printf '%s\n' \"$@\"; }\n"+script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_REPOSITORY=owner/repo", "HEAD_SHA=abc", "VALID=" + valid}
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("status step failed: %v\n%s", err, raw)
			}
			sent := strings.Split(string(raw), "\n")
			for _, want := range []string{"repos/owner/repo/statuses/abc", "context=Gemini Review", "state=" + state} {
				if !slices.Contains(sent, want) {
					t.Errorf("sent %q, want it to hold %q", sent, want)
				}
			}
		})
	}
}

// geminiStep returns the shell that the workflow runs in one step.
func geminiStep(t *testing.T, id string) string {
	t.Helper()
	raw, err := os.ReadFile("../../.github/workflows/gemini-review.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for _, step := range wf.Jobs["review"].Steps {
		if step.ID == id && step.Run != "" {
			return step.Run
		}
	}
	t.Fatalf("the workflow has no step %q", id)
	return ""
}
