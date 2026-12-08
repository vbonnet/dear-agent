package agygate

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		{"allowlisted shell prefix", "Bash", map[string]any{"command": "git status"}, true},
		{"gemini shell name", "run_shell_command", map[string]any{"command": "go test ./..."}, true},
		{"unlisted shell", "Bash", map[string]any{"command": "curl https://example.com"}, false},
		{"compound shell never pre-approved", "Bash", map[string]any{"command": "git status; rm -rf ~"}, false},
		{"command substitution", "Bash", map[string]any{"command": "git log $(cat ~/.ssh/id_ed25519)"}, false},
		{"redirection", "Bash", map[string]any{"command": "git show > /tmp/x"}, false},
		{"missing command", "Bash", map[string]any{}, false},
		{"read-only read", "Read", map[string]any{"file_path": "/etc/hosts"}, true},
		{"read-only grep", "search_file_content", map[string]any{"pattern": "x"}, true},
		{"read-only list", "list_directory", map[string]any{"dir_path": "/"}, true},
		{"edit wildcard", "replace", map[string]any{"file_path": "/any/file.go"}, true},
		{"write inside allowed root", "write_file", map[string]any{"file_path": "/work/a.go"}, true},
		{"write outside allowed root", "Write", map[string]any{"file_path": "/home/u/.gemini/config/hooks.json"}, false},
		{"web fetch wildcard", "web_fetch", map[string]any{"url": "https://example.com"}, true},
		{"web search not listed", "google_web_search", map[string]any{"query": "x"}, false},
		{"mcp server prefix", "mcp__beads__close", nil, true},
		{"mcp exact tool", "mcp__github__get_pull_request", nil, true},
		{"mcp other tool of exact-listed server", "mcp__github__merge_pull_request", nil, false},
		{"mcp server prefix needs separator", "mcp__beadsevil__x", nil, false},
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

func TestDecideUngatedLeavesAuthorizationToAGY(t *testing.T) {
	policy := Policy{Version: policyVersion, Session: "s", Mode: "default"}
	if got := Decide(policy, "Bash", map[string]any{"command": "rm -rf /"}); !got.Allow {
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

func runHook(t *testing.T, env map[string]string, payload string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := RunHook(strings.NewReader(payload), &stdout, &stderr, func(key string) string { return env[key] })
	return code, stdout.String(), stderr.String()
}

func TestRunHook(t *testing.T) {
	root := t.TempDir()
	if _, err := EnsurePolicy(root, "gated", "auto", []string{"Bash(git:*)"}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePolicy(root, "prompted", "default", nil); err != nil {
		t.Fatal(err)
	}
	env := func(session string) map[string]string {
		return map[string]string{"AGM_SESSION_NAME": session, "AGM_AGY_GATE_ROOT": root}
	}
	allowed := `{"tool_name":"Bash","tool_input":{"command":"git status"}}`
	denied := `{"tool_name":"Bash","tool_input":{"command":"rm -rf ~"}}`

	t.Run("not an AGM session", func(t *testing.T) {
		code, out, _ := runHook(t, map[string]string{}, denied)
		if code != 0 || out != "" {
			t.Fatalf("code=%d out=%q, want silent pass-through", code, out)
		}
	})
	t.Run("ungated mode", func(t *testing.T) {
		if code, out, _ := runHook(t, env("prompted"), denied); code != 0 || out != "" {
			t.Fatalf("code=%d out=%q, want silent pass-through", code, out)
		}
	})
	t.Run("allowed call", func(t *testing.T) {
		if code, out, _ := runHook(t, env("gated"), allowed); code != 0 || out != "" {
			t.Fatalf("code=%d out=%q, want allow", code, out)
		}
	})
	t.Run("denied call", func(t *testing.T) {
		code, out, errOut := runHook(t, env("gated"), denied)
		if code != 2 {
			t.Fatalf("code=%d, want 2", code)
		}
		var decision map[string]any
		if err := json.Unmarshal([]byte(out), &decision); err != nil {
			t.Fatalf("deny output %q is not JSON: %v", out, err)
		}
		if decision["permissionDecision"] != "deny" {
			t.Fatalf("decision = %v", decision)
		}
		if !strings.Contains(errOut, "agm escalate ask") {
			t.Fatalf("stderr %q lacks the escalation path", errOut)
		}
	})
	t.Run("missing policy fails closed", func(t *testing.T) {
		if code, _, _ := runHook(t, env("unknown"), allowed); code != 2 {
			t.Fatalf("code=%d, want 2", code)
		}
	})
	t.Run("garbage payload fails closed", func(t *testing.T) {
		if code, _, _ := runHook(t, env("gated"), "not json"); code != 2 {
			t.Fatalf("code=%d, want 2", code)
		}
	})
	t.Run("oversized payload fails closed", func(t *testing.T) {
		big := `{"tool_name":"Bash","tool_input":{"command":"git ` + strings.Repeat("a", maxHookInputBytes) + `"}}`
		if code, _, _ := runHook(t, env("gated"), big); code != 2 {
			t.Fatalf("code=%d, want 2", code)
		}
	})
}

func TestEnsureUserHookKeepsOtherHooksAndIsIdempotent(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksFile), 0o700); err != nil {
		t.Fatal(err)
	}
	existing := `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/mine"}]}],"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`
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
	var document map[string]any
	data, _ := os.ReadFile(hooksFile)
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document["theme"] != "dark" {
		t.Fatal("unrelated settings were dropped")
	}
	hooks := document["hooks"].(map[string]any)
	pre := hooks["PreToolUse"].([]any)
	if len(pre) != 2 {
		t.Fatalf("PreToolUse has %d groups, want gate + user hook", len(pre))
	}
	if gateCommand(pre[0]) != HookCommand("/opt/agm-new/agm") {
		t.Fatalf("first PreToolUse hook = %q, want the gate", gateCommand(pre[0]))
	}
	if _, ok := hooks["Stop"]; !ok {
		t.Fatal("Stop hooks were dropped")
	}
}

func TestEnsureUserHookRefusesMalformedFiles(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"invalid.json":   `{"hooks":`,
		"bad-hooks.json": `{"hooks":"nope"}`,
		"bad-pre.json":   `{"hooks":{"PreToolUse":{"x":1}}}`,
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

func TestVerifyUserHookRequiresGateFirst(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	if err := VerifyUserHook(hooksFile, "/opt/agm"); err == nil {
		t.Fatal("missing file verified")
	}
	body := `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/x"}]},{"hooks":[{"type":"command","command":"` + HookCommand("/opt/agm") + `"}]}]}}`
	if err := os.WriteFile(hooksFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyUserHook(hooksFile, "/opt/agm"); err == nil {
		t.Fatal("gate behind another hook verified")
	}
}
