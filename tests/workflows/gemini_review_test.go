package workflows_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// Submitting, editing or dismissing a review that the check accepts has to run
// the check again, or a withdrawn review keeps it green. Three expressions
// decide that, so evaluate all three as GitHub would.
func TestGeminiReviewChangesRerunTheCheck(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/gemini-review.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Concurrency struct{ Group string }
		Jobs        map[string]struct {
			Name  string
			Steps []struct {
				ID  string
				Env map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	selectors := map[string]string{"concurrency group": wf.Concurrency.Group, "job name": wf.Jobs["review"].Name}
	for _, step := range wf.Jobs["review"].Steps {
		if step.ID == "gate" {
			selectors["gate"] = step.Env["APPLICABLE_EVENT"]
		}
	}
	if len(selectors) != 3 {
		t.Fatal("missing the gate step")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required on hosted runners")
	}

	review := func(heading string) string {
		return "Reviewed head: 0123\n\n" + heading + "\nReviewer: gemini-4-neon-high via Agy\nInput: complete exact diff\nBase SHA: abcd\n\nNo findings."
	}
	draft, fallback := review("Gemini review"), review("Gemini quota fallback attestation")
	for _, tc := range []struct {
		name, action, login, state, body, before string
		reruns                                   bool
	}{
		{"draft review submitted", "submitted", "owner", "commented", draft, "", true},
		{"draft review edited away", "edited", "owner", "commented", "Withdrawn.", draft, true},
		{"draft review edited in", "edited", "owner", "commented", draft, "Pending.", true},
		{"draft review dismissed", "dismissed", "owner", "dismissed", draft, "", true},
		{"fallback submitted", "submitted", "owner", "commented", fallback, "", true},
		{"fallback edited away", "edited", "owner", "commented", "Withdrawn.", fallback, true},
		{"fallback dismissed", "dismissed", "owner", "dismissed", fallback, "", true},
		{"another reviewer", "submitted", "outsider", "commented", draft, "", false},
		{"approval", "submitted", "owner", "approved", draft, "", false},
		{"ordinary comment", "submitted", "owner", "commented", "Looks good.", "", false},
	} {
		event := map[string]any{
			"github": map[string]any{"event_name": "pull_request_review", "event": map[string]any{
				"action":  tc.action,
				"review":  map[string]any{"user": map[string]string{"login": tc.login}, "state": tc.state, "body": tc.body},
				"changes": map[string]any{"body": map[string]string{"from": tc.before}},
			}},
			"vars": map[string]string{"GEMINI_FALLBACK_REVIEWER": "owner"},
		}
		for selector, expression := range selectors {
			t.Run(tc.name+"/"+selector, func(t *testing.T) {
				if got := selectsEvent(t, expression, event); got != tc.reruns {
					t.Errorf("selected = %v, want %v", got, tc.reruns)
				}
			})
		}
	}
}

var (
	lastExpression  = regexp.MustCompile(`(?s)\$\{\{((?:[^}]|\}[^}])*)\}\}\s*$`)
	chosenValues    = regexp.MustCompile(`(?s)&&\s*'[^']*'\s*\|\|\s*(?:'[^']*'|[\w.]+)\s*$`)
	textFunction    = regexp.MustCompile(`(startsWith|contains)\(([\w.]+), ('[^']*')\)`)
	contextVariable = regexp.MustCompile(`\b(github|vars)\.`)
)

// selectsEvent evaluates the condition of a GitHub expression by rewriting it
// in jq. The value that the condition chooses, such as a job name, is dropped.
func selectsEvent(t *testing.T, expression string, event map[string]any) bool {
	t.Helper()
	found := lastExpression.FindStringSubmatch(expression)
	if found == nil {
		t.Fatalf("no expression in %q", expression)
	}
	filter := chosenValues.ReplaceAllString(found[1], "")
	filter = textFunction.ReplaceAllString(filter, `($2 | $1($3))`)
	filter = contextVariable.ReplaceAllString(filter, ".$1.")
	filter = strings.NewReplacer("startsWith", "startswith", "'", `"`, "&&", "and", "||", "or").Replace(filter)
	input, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "jq", filter)
	cmd.Stdin = strings.NewReader(string(input))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("evaluate %s: %v\n%s", filter, err, out)
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true
	case "false":
		return false
	}
	t.Fatalf("condition returned %q", out)
	return false
}
