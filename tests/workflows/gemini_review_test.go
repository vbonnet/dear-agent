package workflows_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// geminiReviewStep returns the shell of one named step of the workflow.
func geminiReviewStep(t *testing.T, name string) string {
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
		if step.Name == name && step.Run != "" {
			if _, err := exec.LookPath("jq"); err != nil {
				t.Skip("jq is required on hosted runners")
			}
			return step.Run
		}
	}
	t.Fatalf("missing step %q", name)
	return ""
}

// Replay the workflow's real shell and jq against GitHub review pages. Only
// the network boundary is replaced, so the verdict is the Actions step output.
func TestGeminiFallbackAttestation(t *testing.T) {
	script := geminiReviewStep(t, "Detect revision-bound Gemini fallback attestation")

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

// Google refused all 218 calls of this step from 2026-12-27 to 2026-12-29. The
// log named the quota but not its size, so a project that may send nothing
// looked like one that was only busy, and each run waited three minutes to fail.
func TestGeminiQuotaRefusal(t *testing.T) {
	script := geminiReviewStep(t, "Run Gemini PR review")
	regional := func(limit string) string {
		return `{"error":{"code":429,"message":"Quota exceeded for quota metric 'API requests'","status":"RESOURCE_EXHAUSTED",` +
			`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{` +
			`"quota_limit":"ApiRequestsPerMinutePerProjectPerRegion","quota_location":"us-west1"` + limit + `}},` +
			`{"@type":"type.googleapis.com/google.rpc.Help","links":[]}]}}`
	}
	perModel := func(value string) string {
		return `{"error":{"code":429,"message":"You exceeded your current quota.","details":[` +
			`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDay",` +
			`"quotaDimensions":{"location":"global"},"quotaValue":` + value + `}]}]}}`
	}
	const review = `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"No findings."}]}}]}`
	const reviewed, zero, busy = "reviewed", "quota above is zero", "remained unavailable"
	for _, tc := range []struct {
		name, refusal string
		status        string
		refusals      int
		log, outcome  string
		calls         int
	}{
		{"project allowed nothing", regional(`,"quota_limit_value":"0"`), "429", 9,
			"Quota ApiRequestsPerMinutePerProjectPerRegion allows 0, region us-west1.", zero, 1},
		{"model allowed nothing", perModel(`"0"`), "429", 9, "Quota GenerateRequestsPerDay allows 0, region global.", zero, 1},
		{"numeric zero", perModel(`0`), "429", 9, "allows 0, region global.", zero, 1},
		{"busy for good", regional(`,"quota_limit_value":"10"`), "429", 9, "allows 10, region us-west1.", busy, 4},
		{"busy, then free", regional(`,"quota_limit_value":"10"`), "429", 2, "allows 10, region us-west1.", reviewed, 3},
		{"size not given", regional(""), "429", 9, "allows unknown, region us-west1.", busy, 4},
		{"server error page", "<html>502</html>", "502", 9, "", busy, 4},
		{"server error, then free", "", "503", 1, "", reviewed, 2},
		{"first try works", "", "", 0, "", reviewed, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{"refusal": tc.refusal, "review": review, ".gemini/request.json": "{}"} {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Google and the clock are the only parts replaced.
			fakes := `sleep() { :; }
curl() {
  echo call >> calls
  if [ "$(wc -l < calls)" -le "$REFUSALS" ]; then cat refusal > .gemini/response.json; printf %s "$STATUS"
  else cat review > .gemini/response.json; printf 200; fi
}
`
			cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", fakes+script)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GEMINI_API_KEY=secret-key", "GEMINI_MODEL=gemini-test",
				"STATUS=" + tc.status, "REFUSALS=" + strconv.Itoa(tc.refusals)}
			out, runErr := cmd.CombinedOutput()
			log := string(out)

			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil {
				t.Fatalf("Google was never called: %v\n%s", err, log)
			}
			if got := strings.Count(string(calls), "call"); got != tc.calls {
				t.Errorf("called Google %d times, want %d", got, tc.calls)
			}
			if !strings.Contains(log, tc.log) {
				t.Errorf("log lacks %q:\n%s", tc.log, log)
			}
			if strings.Contains(log, "secret-key") {
				t.Error("log holds the API key")
			}
			body, err := os.ReadFile(filepath.Join(dir, ".gemini", "review.md"))
			if tc.outcome == reviewed {
				if runErr != nil || err != nil || string(body) != "No findings.\n" {
					t.Errorf("want a review, got %q (%v, %v):\n%s", body, runErr, err, log)
				}
				return
			}
			// A refusal must fail the step and leave nothing to post as a review.
			if runErr == nil || len(body) > 0 {
				t.Errorf("a refusal passed as a review: %v, %q", runErr, body)
			}
			if !strings.Contains(log, "::error title=Not reviewed by Gemini::") || !strings.Contains(log, tc.outcome) {
				t.Errorf("want a %q error titled as not reviewed:\n%s", tc.outcome, log)
			}
		})
	}
}
