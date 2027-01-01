package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// testHome is a home directory that is deliberately not under any temp-dir
// carveout, so paths beneath it are judged by the policy rather than waved
// through as scratch space. It need not exist on disk.
const testHome = "/Users/tester"

// supervisorEnv is the environment of a supervisor session spawned the way
// vroom-dispatch spawns one: `agm session new vroom-meta-orchestrator`, which
// sets the session name and not AGM_SUPERVISOR_ID.
func supervisorEnv(key string) string {
	switch key {
	case "HOME":
		return testHome
	case "AGM_SESSION_NAME":
		return "vroom-meta-orchestrator"
	}
	return ""
}

// workerEnv is an ordinary worker session: same home, no supervisor marker.
func workerEnv(key string) string {
	switch key {
	case "HOME":
		return testHome
	case "AGM_SESSION_NAME":
		return "worker-ce-1234"
	}
	return ""
}

func runHook(t *testing.T, envelope string, getenv func(string) string) (int, string, string) {
	t.Helper()
	// fsguard.New() resolves the home from the process environment, so the
	// test process's HOME must match the one the fake getenv reports.
	t.Setenv("HOME", testHome)
	var stdout, stderr bytes.Buffer
	code := run(strings.NewReader(envelope), &stdout, &stderr, getenv)
	return code, stdout.String(), stderr.String()
}

func wantPass(t *testing.T, envelope string, getenv func(string) string) {
	t.Helper()
	code, stdout, stderr := runHook(t, envelope, getenv)
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("want silent pass, got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func wantGuidance(t *testing.T, reason, attempt string) {
	t.Helper()
	for _, want := range []string{attempt, "Delegate", "vroom-dispatch-direct", "permission prompt"} {
		if !strings.Contains(reason, want) {
			t.Errorf("guidance is missing %q; got:\n%s", want, reason)
		}
	}
}

// Claude and Codex consume refusal guidance on stderr, never on stdout.
func wantTextRefusal(t *testing.T, envelope string, getenv func(string) string, attempt string) string {
	t.Helper()
	code, stdout, stderr := runHook(t, envelope, getenv)
	if code != 2 || stdout != "" {
		t.Fatalf("want exit 2 and empty stdout, got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	wantGuidance(t, stderr, attempt)
	return stderr
}

// TestSupervisorEditIsBlocked is the end-to-end regression for the incident:
// the Meta-Orchestrator tried to Edit SPEC.md and wedged on a permission modal.
// Through the hook, that call is refused before a modal can appear.
func TestSupervisorEditIsBlocked(t *testing.T) {
	envelope := `{
		"tool_name": "Edit",
		"cwd": "/Users/tester/worktrees/dear-agent/b",
		"tool_input": {"file_path": "/Users/tester/worktrees/dear-agent/b/SPEC.md"}
	}`

	wantTextRefusal(t, envelope, supervisorEnv, "SPEC.md")
}

// TestWorkerIsUnaffected is the other half of the contract: the identical call
// from a worker session passes through, so the guard cannot slow delivery.
func TestWorkerIsUnaffected(t *testing.T) {
	envelopes := []struct {
		name string
		json string
	}{
		{"patch", `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch"}}`},
		{"agy", `{"toolCall":{"name":"run_command","args":{"CommandLine":"git commit"}}}`},
		{"edit", `{"tool_name":"Edit","cwd":"/Users/tester/worktrees/dear-agent/b",
			"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/SPEC.md"}}`},
		{"write", `{"tool_name":"Write","cwd":"/Users/tester/worktrees/dear-agent/b",
			"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/NEW.md"}}`},
		{"commit", `{"tool_name":"Bash","cwd":"/Users/tester/worktrees/dear-agent/b",
			"tool_input":{"command":"git commit -m wip"}}`},
		{"redirect", `{"tool_name":"Bash","cwd":"/Users/tester/worktrees/dear-agent/b",
			"tool_input":{"command":"echo x > SPEC.md"}}`},
	}

	for _, e := range envelopes {
		t.Run(e.name, func(t *testing.T) {
			wantPass(t, e.json, workerEnv)
		})
	}
}

func TestSupervisorToolCoverage(t *testing.T) {
	tests := []struct {
		name     string
		envelope string
		attempt  string // empty for a silent pass
	}{
		{"Codex patch", `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Add File: a.go\n+package a\n*** End Patch"}}`, "apply_patch"},
		// PSG-08 covers the operation itself, even when its body is unreadable.
		{"unreadable Codex patch", `{"tool_name":"apply_patch","tool_input":"patch"}`, "apply_patch"},
		{"missing Codex patch", `{"tool_name":"apply_patch"}`, "apply_patch"},
		{"MultiEdit", `{"tool_name":"MultiEdit","tool_input":{"file_path":"/repo/one.go"}}`, "one.go"},
		{
			name: "Write into a worktree is blocked",
			envelope: `{"tool_name":"Write","cwd":"/Users/tester/worktrees/dear-agent/b",
				"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/NEW.md"}}`,
			attempt: "NEW.md",
		},
		{
			name: "NotebookEdit is blocked through notebook_path",
			envelope: `{"tool_name":"NotebookEdit","cwd":"/Users/tester/worktrees/dear-agent/b",
				"tool_input":{"notebook_path":"/Users/tester/worktrees/dear-agent/b/a.ipynb"}}`,
			attempt: "a.ipynb",
		},
		{
			name: "a git commit is blocked",
			envelope: `{"tool_name":"Bash","cwd":"/Users/tester/worktrees/dear-agent/b",
				"tool_input":{"command":"git commit -am wip"}}`,
			attempt: "git commit",
		},
		{
			name: "a shell write is blocked",
			envelope: `{"tool_name":"Bash","cwd":"/Users/tester/worktrees/dear-agent/b",
				"tool_input":{"command":"sed -i '' s/a/b/ SPEC.md"}}`,
			attempt: "sed",
		},
		{
			name: "the heartbeat still runs",
			envelope: `{"tool_name":"Bash","cwd":"/Users/tester",
				"tool_input":{"command":"agm supervisor heartbeat --id vroom-meta-orchestrator"}}`,
		},
		{
			name: "the ready queue still runs",
			envelope: `{"tool_name":"Bash","cwd":"/Users/tester",
				"tool_input":{"command":"bd --db ~/beads/context-engine/.beads --dolt-auto-commit on ready --json"}}`,
		},
		{
			name: "dispatch still runs",
			envelope: `{"tool_name":"Bash","cwd":"/Users/tester",
				"tool_input":{"command":"~/go/bin/vroom-dispatch-direct -db ~/beads/context-engine/.beads -repo vbonnet/dear-agent"}}`,
		},
		{
			name: "reading a repository file is untouched",
			envelope: `{"tool_name":"Read","cwd":"/Users/tester/worktrees/dear-agent/b",
				"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/SPEC.md"}}`,
		},
		{
			name: "writing the heartbeat file is allowed",
			envelope: `{"tool_name":"Write","cwd":"/Users/tester",
				"tool_input":{"file_path":"/Users/tester/.agm/vroom/heartbeat/meta-o.json"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.attempt == "" {
				wantPass(t, tt.envelope, supervisorEnv)
			} else {
				wantTextRefusal(t, tt.envelope, supervisorEnv, tt.attempt)
			}
		})
	}
}

// AGY reads a JSON decision on stdout. Exit 2 or guidance on stderr cannot
// communicate a refusal to that harness.
func TestAGYSupervisorToolCoverage(t *testing.T) {
	t.Setenv("FSGUARD_ENFORCEMENT", "ask")
	for _, tc := range []struct{ name, envelope, attempt string }{
		{"run_command", `{"toolCall":{"name":"run_command","args":{"CommandLine":"git commit"}}}`, "git commit"},
		{"edit_file", `{"toolCall":{"name":"edit_file","args":{"Path":"/repo/edit.go"}}}`, "edit.go"},
		{"write_file", `{"toolCall":{"name":"write_file","args":{"Path":"/repo/new.go"}}}`, "new.go"},
		{"write_to_file", `{"toolCall":{"name":"write_to_file","args":{"TargetFile":"/repo/spec.md"}}}`, "spec.md"},
		{"replace_file_content", `{"toolCall":{"name":"replace_file_content","args":{"TargetFile":"/repo/one.go"}}}`, "one.go"},
		{"multi_replace_file_content", `{"toolCall":{"name":"multi_replace_file_content","args":{"TargetFile":"/repo/many.go"}}}`, "many.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runHook(t, tc.envelope, supervisorEnv)
			if code != 0 || stderr != "" {
				t.Fatalf("want exit 0 and empty stderr, got exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			var reply map[string]string
			if err := json.Unmarshal([]byte(stdout), &reply); err != nil {
				t.Fatalf("invalid AGY response %q: %v", stdout, err)
			}
			if reply["decision"] != "deny" {
				t.Fatalf("want AGY deny decision, got %q", stdout)
			}
			wantGuidance(t, reply["reason"], tc.attempt)
		})
	}
	t.Run("allowed command", func(t *testing.T) {
		wantPass(t, `{"toolCall":{"name":"run_command","args":{"CommandLine":"git status"}}}`, supervisorEnv)
	})
	t.Run("heartbeat write", func(t *testing.T) {
		wantPass(t, `{"toolCall":{"name":"write_file","args":{"Path":"/Users/tester/.agm/vroom/heartbeat/meta-o.json"}}}`, supervisorEnv)
	})
}

// PSG-06 permits unreadable envelopes and empty inputs. A recognized Codex
// apply_patch is covered separately by PSG-08.
func TestFailsOpen(t *testing.T) {
	tests := []struct {
		name     string
		envelope string
		getenv   func(string) string
	}{
		{"malformed JSON", `{not json`, supervisorEnv},
		{"empty input", ``, supervisorEnv},
		{"unknown tool", `{"tool_name":"WebFetch","tool_input":{"url":"https://example.com"}}`, supervisorEnv},
		{"missing tool input", `{"tool_name":"Edit"}`, supervisorEnv},
		{"malformed tool input", `{"tool_name":"Write","tool_input":"invalid"}`, supervisorEnv},
		{"missing path", `{"tool_name":"Edit","cwd":"/Users/tester","tool_input":{}}`, supervisorEnv},
		{"empty path", `{"tool_name":"Edit","tool_input":{"file_path":""}}`, supervisorEnv},
		{"missing command", `{"tool_name":"Bash","tool_input":{}}`, supervisorEnv},
		{"empty command", `{"tool_name":"Bash","cwd":"/Users/tester","tool_input":{"command":""}}`, supervisorEnv},
		{"AGY other tool", `{"toolCall":{"name":"read_file","args":{"Path":"/repo/a.go"}}}`, supervisorEnv},
		{"AGY malformed args", `{"toolCall":{"name":"write_file","args":"invalid"}}`, supervisorEnv},
		{"AGY missing args", `{"toolCall":{"name":"edit_file"}}`, supervisorEnv},
		{"AGY missing path", `{"toolCall":{"name":"write_file","args":{}}}`, supervisorEnv},
		{"AGY empty path", `{"toolCall":{"name":"edit_file","args":{"Path":""}}}`, supervisorEnv},
		{"AGY empty target", `{"toolCall":{"name":"replace_file_content","args":{"TargetFile":""}}}`, supervisorEnv},
		{"AGY missing command", `{"toolCall":{"name":"run_command","args":{}}}`, supervisorEnv},
		{"AGY empty command", `{"toolCall":{"name":"run_command","args":{"CommandLine":""}}}`, supervisorEnv},
		{
			"unparseable command",
			`{"tool_name":"Bash","cwd":"/Users/tester","tool_input":{"command":"echo \"unterminated"}}`,
			supervisorEnv,
		},
		{"no environment markers", `{"tool_name":"Edit","cwd":"/Users/tester",
			"tool_input":{"file_path":"/Users/tester/worktrees/x/a.go"}}`, func(string) string { return "" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantPass(t, tt.envelope, tt.getenv)
		})
	}
}

// TestBlockIsNeverAnAsk is the property that separates this hook from the write
// guards: it must never emit a permission decision that raises a modal, because
// a modal in a detached supervisor is the failure being prevented. A block is
// exit 2 with guidance on stderr and nothing on stdout.
func TestBlockIsNeverAnAsk(t *testing.T) {
	t.Setenv("FSGUARD_ENFORCEMENT", "ask")

	envelope := `{"tool_name":"Edit","cwd":"/Users/tester/worktrees/dear-agent/b",
		"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/SPEC.md"}}`

	stderr := wantTextRefusal(t, envelope, supervisorEnv, "SPEC.md")
	if strings.Contains(stderr, "permissionDecision") {
		t.Errorf("hook emitted a permission decision; it must hard-block:\n%s", stderr)
	}
}

// TestSupervisorRunSpawnPathIsDetected covers the other spawn path: `agm
// supervisor run` marks the child with AGM_SUPERVISOR_ID and no session name,
// and must be guarded identically.
func TestSupervisorRunSpawnPathIsDetected(t *testing.T) {
	getenv := func(key string) string {
		switch key {
		case "HOME":
			return testHome
		case "AGM_SUPERVISOR_ID":
			return "vroom-overseer"
		}
		return ""
	}

	envelope := `{"tool_name":"Edit","cwd":"/Users/tester/worktrees/dear-agent/b",
		"tool_input":{"file_path":"/Users/tester/worktrees/dear-agent/b/SPEC.md"}}`

	stderr := wantTextRefusal(t, envelope, getenv, "SPEC.md")
	if !strings.Contains(stderr, "vroom-overseer") {
		t.Errorf("guidance should name the supervisor; got:\n%s", stderr)
	}
}
