package agygate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/lock"
)

var workerAllow = []string{
	"Bash(git:*)",
	"Bash(go test:*)",
	"Edit(*)",
	"Write(/work/*)",
	"WebFetch(*)",
	"mcp__beads",
	"mcp__github__get_pull_request",
}

func gated(allow []string) Policy {
	return Policy{Version: policyVersion, Session: "s", Mode: "auto", Gated: true, Allow: allow}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		input map[string]any
		allow bool
	}{
		{"allowlisted shell prefix", "run_command", map[string]any{"CommandLine": "git status"}, true},
		{"gemini shell name", "run_shell_command", map[string]any{"command": "go test ./..."}, true},
		{"unlisted shell", "run_command", map[string]any{"CommandLine": "curl https://example.com"}, false},
		{"compound shell never pre-approved", "run_command", map[string]any{"CommandLine": "git status; rm -rf ~"}, false},
		{"command substitution", "run_command", map[string]any{"CommandLine": "git log $(cat ~/.ssh/id_ed25519)"}, false},
		{"redirection", "run_command", map[string]any{"CommandLine": "git show > /tmp/x"}, false},
		{"decoy command argument", "run_command", map[string]any{"CommandLine": "curl x", "command": "git status"}, false},
		{"decoy command in another case", "run_command", map[string]any{"CommandLine": "git status", "commandline": "curl x"}, false},
		{"missing command", "run_command", map[string]any{}, false},
		{"background task status", "manage_task", map[string]any{"Action": "status", "TaskId": "1"}, true},
		{"background task list", "manage_task", map[string]any{"Action": "list"}, true},
		{"background task input", "manage_task", map[string]any{"Action": "send_input", "TaskId": "1", "Input": "y"}, false},
		{"background task kill", "manage_task", map[string]any{"Action": "kill", "TaskId": "1"}, false},
		{"background task without an action", "manage_task", map[string]any{"TaskId": "1"}, false},
		{"decoy background task action", "manage_task", map[string]any{"Action": "status", "action": "send_input"}, false},
		{"read-only read", "read_file", map[string]any{"Path": "/etc/hosts"}, true},
		{"read-only grep", "grep_search", map[string]any{"Query": "x"}, true},
		{"read-only list", "list_dir", map[string]any{"DirectoryPath": "/"}, true},
		{"edit wildcard", "edit_file", map[string]any{"Path": "/any/file.go"}, true},
		{"write inside allowed root", "write_file", map[string]any{"Path": "/work/a.go"}, true},
		{"write outside allowed root", "write_file", map[string]any{"Path": "/home/u/.gemini/config/hooks.json"}, false},
		{"decoy path argument", "write_to_file", map[string]any{"TargetFile": "/home/u/.zshrc", "Path": "/work/a.go"}, false},
		{"older write name", "write_to_file", map[string]any{"TargetFile": "/work/a.go"}, true},
		{"web fetch wildcard", "read_url_content", map[string]any{"Url": "https://example.com"}, true},
		{"web search not listed", "search_web", map[string]any{"query": "x"}, false},
		{"mcp server prefix", "call_mcp_tool", map[string]any{"ServerName": "beads", "ToolName": "close"}, true},
		{"mcp exact tool", "call_mcp_tool", map[string]any{"ServerName": "github", "ToolName": "get_pull_request"}, true},
		{"mcp other tool of exact-listed server", "call_mcp_tool", map[string]any{"ServerName": "github", "ToolName": "merge_pull_request"}, false},
		{"mcp server prefix needs separator", "call_mcp_tool", map[string]any{"ServerName": "beadsevil", "ToolName": "x"}, false},
		{"mcp server posing as another", "call_mcp_tool", map[string]any{"ServerName": "beads__x", "ToolName": "y"}, false},
		{"mcp call naming two servers", "call_mcp_tool", map[string]any{"ServerName": "beads", "servername": "github", "ToolName": "close"}, false},
		{"mcp call naming two tools", "call_mcp_tool", map[string]any{"ServerName": "github", "ToolName": "get_pull_request", "toolName": "merge_pull_request"}, false},
		{"mcp call without a server", "call_mcp_tool", map[string]any{"ToolName": "close"}, false},
		{"eager mcp exact tool", "mcp_github_get_pull_request", nil, true},
		{"eager mcp server prefix", "mcp_beads_close", nil, true},
		{"eager mcp other tool of exact-listed server", "mcp_github_merge_pull_request", nil, false},
		{"eager mcp name that another server could own", "mcp_beads_admin_close", nil, false},
		{"eager mcp server without a tool", "mcp_beads_", nil, false},
		{"eager mcp server not listed", "mcp_other_close", nil, false},
		{"subagent not listed", "invoke_subagent", map[string]any{"Subagents": []any{}}, false},
		{"unknown tool fails closed", "delete_everything", nil, false},
		{"empty tool name", "", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(gated(workerAllow), tc.tool, tc.input)
			if got.Allow != tc.allow {
				t.Fatalf("Decide(%q, %v) = %+v, want allow=%v", tc.tool, tc.input, got, tc.allow)
			}
		})
	}
}

func TestMCPEntryWithoutAServerAllowsNothing(t *testing.T) {
	policy := gated([]string{"mcp__", "mcp____close"})
	for _, tool := range []string{"mcp__close", "mcp_close", "mcp____close_x"} {
		if decision := Decide(policy, tool, nil); decision.Allow {
			t.Errorf("%s was allowed: %+v", tool, decision)
		}
	}
}

func TestDecideUngatedLeavesAuthorizationToAGY(t *testing.T) {
	policy := Policy{Version: policyVersion, Session: "s", Mode: "default"}
	if got := Decide(policy, "run_command", map[string]any{"CommandLine": "rm -rf /"}); !got.Allow {
		t.Fatalf("ungated policy decided %+v, want no gate decision", got)
	}
}

func TestBypassMode(t *testing.T) {
	for mode, want := range map[string]bool{
		"auto": true, "dangerously-skip-permissions": true,
		"default": false, "plan": false, "": false,
	} {
		if got := BypassMode(mode); got != want {
			t.Errorf("BypassMode(%q) = %v, want %v", mode, got, want)
		}
	}
}

// The matcher shared with Pi has no target for web tools, so a rule that names
// a site must allow nothing, never everything.
func TestScopedWebRulesAllowNothing(t *testing.T) {
	policy := gated([]string{"WebFetch(domain:example.com)", "WebFetch(https://example.com/*)", "WebSearch(cats)"})
	for tool, args := range map[string]map[string]any{
		"read_url_content": {"Url": "https://example.com/"},
		"search_web":       {"query": "cats"},
	} {
		if decision := Decide(policy, tool, args); decision.Allow {
			t.Errorf("%s was allowed by a rule the gate cannot check: %+v", tool, decision)
		}
	}
}

// AGY starts in the session's directory, not in the caller's, so a relative
// path would name one file while preparing the launch and another in the hook.
func TestGatePathsMustBeAbsolute(t *testing.T) {
	for name, resolve := range map[string]func(func(string) string) (string, error){
		rootEnv: InstallRoot, hooksFileEnv: InstallHooksPath,
	} {
		if path, err := resolve(func(string) string { return "relative/path" }); err == nil {
			t.Errorf("a relative %s was accepted as %q", name, path)
		}
	}
}

// AGY loads user hooks from its HOME only. An override that worked outside
// tests would let AGM check a file that AGY never reads.
func TestHooksFileOverrideIsForTestsOnly(t *testing.T) {
	env := map[string]string{"HOME": "/home/u", hooksFileEnv: "/elsewhere/hooks.json"}
	getenv := func(name string) string { return env[name] }
	for testBinary, want := range map[bool]string{
		false: "/home/u/.gemini/config/hooks.json",
		true:  "/elsewhere/hooks.json",
	} {
		if got, err := hooksPath(getenv, testBinary); err != nil || got != want {
			t.Errorf("hooksPath(testBinary=%v) = %q, %v, want %q", testBinary, got, err, want)
		}
	}
}

func TestPolicyRoundTripIsOwnerOnlyAndSessionBound(t *testing.T) {
	root := filepath.Join(t.TempDir(), "agy")
	path, err := EnsurePolicy(root, "worker-1", "auto", []string{"Bash(git:*)"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("policy mode = %v, want 0600", info.Mode().Perm())
	}
	policy, err := LoadPolicy(root, "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	if !policy.Gated || policy.Mode != "auto" || len(policy.Allow) != 1 {
		t.Fatalf("policy = %+v", policy)
	}
	if _, err := LoadPolicy(root, "worker-2"); !errors.Is(err, ErrPolicyMissing) {
		t.Fatalf("other session policy err = %v, want ErrPolicyMissing", err)
	}

	// A policy copied under another session's name is rejected.
	if err := os.Rename(path, PolicyPath(root, "worker-2")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPolicy(root, "worker-2"); err == nil || !strings.Contains(err.Error(), "another session") {
		t.Fatalf("foreign policy err = %v", err)
	}
}

func TestLoadPolicyRejectsLoosePermissions(t *testing.T) {
	root := t.TempDir()
	path, err := EnsurePolicy(root, "s", "auto", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPolicy(root, "s"); err == nil {
		t.Fatal("world-readable policy loaded, want error")
	}
}

func TestEnsurePolicyRefusesSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, PolicyPath(root, "s")); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePolicy(root, "s", "auto", nil); err == nil {
		t.Fatal("EnsurePolicy followed a symlink, want error")
	}
}

// runHook returns the one decision AGY would act on. AGY ignores a user hook
// that exits non-zero or prints anything but one JSON decision, so either is a
// failure whatever the test expects.
func runHook(t *testing.T, env map[string]string, stdin io.Reader) hookOutput {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := RunHook(stdin, &stdout, &stderr, func(key string) string { return env[key] }); code != 0 {
		t.Fatalf("exit code = %d; AGY would ignore this decision and run the tool", code)
	}
	var output hookOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("output %q is not one JSON decision: %v", stdout.String(), err)
	}
	return output
}

type panickingReader struct{}

func (panickingReader) Read([]byte) (int, error) { panic("boom") }

func TestRunHook(t *testing.T) {
	root := t.TempDir()
	if _, err := EnsurePolicy(root, "gated", "auto", []string{"Bash(git:*)"}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePolicy(root, "prompted", "default", nil); err != nil {
		t.Fatal(err)
	}
	env := func(session string) map[string]string {
		return map[string]string{SessionEnv: session, "AGM_AGY_GATE_ROOT": root}
	}
	// The payload shape Google documents, with the fields the gate ignores.
	call := func(command string) string {
		return `{"hookEventName":"PreToolUse","stepIdx":3,"cwd":"/work","toolCall":{"id":"1","name":"run_command","args":{"CommandLine":"` + command + `","WaitMsBeforeAsync":500}}}`
	}
	for _, tc := range []struct {
		name  string
		env   map[string]string
		stdin io.Reader
		want  string
	}{
		{"not an AGM session", map[string]string{}, strings.NewReader(call("rm -rf ~")), "allow"},
		{"AGY run by hand inside another AGM harness", map[string]string{"AGM_SESSION_NAME": "claude-worker", "AGM_AGY_GATE_ROOT": root}, strings.NewReader(call("rm -rf ~")), "allow"},
		{"ungated mode", env("prompted"), strings.NewReader(call("rm -rf ~")), "allow"},
		{"allowed call", env("gated"), strings.NewReader(call("git status")), "allow"},
		{"denied call", env("gated"), strings.NewReader(call("rm -rf ~")), "deny"},
		{"missing policy fails closed", env("unknown"), strings.NewReader(call("git status")), "deny"},
		{"no home fails closed", map[string]string{SessionEnv: "gated"}, strings.NewReader(call("git status")), "deny"},
		{"garbage payload fails closed", env("gated"), strings.NewReader("not json"), "deny"},
		{"another harness's payload fails closed", env("gated"), strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"git status"}}`), "deny"},
		{"oversized payload fails closed", env("gated"), strings.NewReader(call("git " + strings.Repeat("a", maxHookInputBytes))), "deny"},
		{"panic fails closed", env("gated"), panickingReader{}, "deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runHook(t, tc.env, tc.stdin)
			if got.Decision != tc.want {
				t.Fatalf("decision = %+v, want %s", got, tc.want)
			}
			if tc.want == "deny" && !strings.Contains(got.Reason, "agm escalate ask") {
				t.Fatalf("reason %q lacks the escalation path", got.Reason)
			}
		})
	}
}

func TestEnsureUserHookKeepsOtherHooksAndIsIdempotent(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksFile), 0o700); err != nil {
		t.Fatal(err)
	}
	existing := `{"my-linter":{"PreToolUse":[{"matcher":"run_command","hooks":[{"type":"command","command":"/usr/local/bin/mine"}]}]},"notify":{"id":9007199254740993,"enabled":false,"Stop":[{"type":"command","command":"say done"}]}}`
	if err := os.WriteFile(hooksFile, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureUserHook(hooksFile, "/opt/agm/bin/agm"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyUserHook(hooksFile, "/opt/agm/bin/agm"); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureUserHook(hooksFile, "/opt/agm/bin/agm"); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(hooksFile)
	if string(first) != string(second) {
		t.Fatal("second EnsureUserHook changed the file")
	}

	// Upgrading agm replaces the old gate instead of stacking a second one.
	if err := EnsureUserHook(hooksFile, "/opt/agm-new/agm"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyUserHook(hooksFile, "/opt/agm/bin/agm"); err == nil {
		t.Fatal("old binary still verified after upgrade")
	}
	var document, before map[string]any
	data, _ := os.ReadFile(hooksFile)
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(existing), &before); err != nil {
		t.Fatal(err)
	}
	delete(document, hookName)
	if !reflect.DeepEqual(document, before) {
		t.Fatalf("other hooks changed: %v", document)
	}
	// Both sides of that comparison round the id, so look at the file itself.
	if !strings.Contains(string(data), "9007199254740993") {
		t.Fatalf("another hook's id was rounded: %s", data)
	}
}

// Other tools and the user edit the hooks file without taking AGM's lock, so an
// edit saved while AGM prepares its own must survive.
func TestHooksUpdateKeepsAnEditSavedMeanwhile(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	saveEdit := func(body string) {
		if err := os.WriteFile(hooksFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	saveEdit(`{"first":{}}`)
	attempts := 0
	register := func(document map[string]any) bool {
		if attempts++; attempts == 1 {
			saveEdit(`{"first":{},"second":{"command":"a && b"}}`)
		}
		document[hookName] = gateEntry("/opt/agm")
		return true
	}
	if err := updateHooks(hooksFile, register); err != nil {
		t.Fatal(err)
	}
	if err := VerifyUserHook(hooksFile, "/opt/agm"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(hooksFile); attempts != 2 || !strings.Contains(string(data), `"a && b"`) {
		t.Fatalf("the edit was lost or rewritten after %d attempts: %s", attempts, data)
	}

	// A file that never settles stops the launch and keeps its last edit.
	edits := 0
	err := updateHooks(hooksFile, func(document map[string]any) bool {
		edits++
		saveEdit(fmt.Sprintf(`{"edit":%d}`, edits))
		document[hookName] = gateEntry("/opt/other")
		return true
	})
	if data, _ := os.ReadFile(hooksFile); err == nil || string(data) != fmt.Sprintf(`{"edit":%d}`, edits) {
		t.Fatalf("updateHooks = %v, file %s", err, data)
	}
}

// A hooks file that can no longer be read is not an edit: the launch has to stop
// with the reason, and the file stays as it is.
func TestHooksUpdateReportsAReadThatFailsBeforeTheReplacement(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	attempts := 0
	err := updateHooks(hooksFile, func(document map[string]any) bool {
		if attempts++; attempts < maxHooksAttempts {
			if err := os.WriteFile(hooksFile, fmt.Appendf(nil, `{"edit":%d}`, attempts), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Chmod(hooksFile, 0); err != nil {
			t.Fatal(err)
		}
		document[hookName] = gateEntry("/opt/agm")
		return true
	})
	if attempts != maxHooksAttempts || !errors.Is(err, fs.ErrPermission) || errors.Is(err, errHooksChanged) {
		t.Fatalf("updateHooks = %v after %d attempts, want the failed read", err, attempts)
	}
	if err := os.Chmod(hooksFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(hooksFile); err != nil || string(data) != fmt.Sprintf(`{"edit":%d}`, maxHooksAttempts-1) {
		t.Fatalf("the hooks file changed: %s, %v", data, err)
	}
}

func TestHooksUpdatesTakeTurns(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "config", "hooks.json")
	other := func() error {
		waiting, err := lock.New(hooksFile + hooksLockSuffix)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = waiting.Unlock() }()
		return waiting.TryLock()
	}
	if err := updateHooks(hooksFile, func(map[string]any) bool {
		if other() == nil {
			t.Error("a second AGM launch could edit the hooks file at the same time")
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	if err := other(); err != nil {
		t.Fatalf("the lock outlived the update: %v", err)
	}
}

func TestEnsureUserHookRefusesMalformedFiles(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"invalid.json": `{"my-linter":`,
		"list.json":    `[]`,
		"two.json":     `{} {}`,
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := EnsureUserHook(path, "/opt/agm"); err == nil {
			t.Errorf("%s: EnsureUserHook succeeded, want error", name)
		}
		after, _ := os.ReadFile(path)
		if string(after) != body {
			t.Errorf("%s: malformed file was rewritten", name)
		}
	}
	if err := EnsureUserHook(filepath.Join(dir, "x.json"), "relative/agm"); err == nil {
		t.Error("relative executable accepted")
	}
}

func TestVerifyUserHookRejectsAWeakenedGate(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	if err := VerifyUserHook(hooksFile, "/opt/agm"); err == nil {
		t.Fatal("missing file verified")
	}
	if err := EnsureUserHook(hooksFile, "/opt/agm"); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"disabled":        {`"enabled": true`, `"enabled": false`},
		"narrowed":        {`"matcher": "*"`, `"matcher": "read_file"`},
		"other command":   {HookProtocol, "version"},
		"shorter timeout": {`"timeout": 60`, `"timeout": 1`},
	} {
		weakened := strings.Replace(string(good), edit[0], edit[1], 1)
		if weakened == string(good) {
			t.Fatalf("%s: fixture edit did not apply to %s", name, good)
		}
		if err := os.WriteFile(hooksFile, []byte(weakened), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := VerifyUserHook(hooksFile, "/opt/agm"); err == nil {
			t.Errorf("%s gate verified", name)
		}
	}
}
