package hookparity_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

type hookSettings struct {
	Hooks map[string][]hookGroup `json:"hooks"`
}

type hookGroup struct {
	Matcher string      `json:"matcher,omitempty"`
	Hooks   []hookEntry `json:"hooks"`
}

type hookEntry struct {
	Command string `json:"command"`
	Type    string `json:"type"`
}

func TestHookHarnessesExposeRequiredGuardrails(t *testing.T) {
	root := repoRoot(t)
	harnesses := map[string]string{
		"claude-code":  filepath.Join(root, ".claude", "settings.json"),
		"codex-cli":    filepath.Join(root, ".codex", "hooks.json"),
		"agy":          filepath.Join(root, ".agents", "hooks.json"),
		"opencode-cli": filepath.Join(root, ".opencode", "hooks.json"),
		"pi-cli":       filepath.Join(root, ".pi", "hooks.json"),
	}

	for harness, manifestPath := range harnesses {
		t.Run(harness, func(t *testing.T) {
			settings := readHookSettings(t, manifestPath)
			commands := allCommands(settings)

			for _, required := range []string{
				"pretool-spawn-routing",
				"pretool-bead-close-guard",
				"pretool-bypass-guard",
				"pretool-pr-guard",
			} {
				if !hasCommandContaining(commands, required) {
					t.Fatalf("%s missing PreToolUse guardrail %q in %s", harness, required, manifestPath)
				}
			}

			for _, event := range []string{"Stop", "SubagentStop"} {
				if !eventHasCommandContaining(settings, event, "stop-guardrail-feedback") {
					t.Fatalf("%s missing %s stop guardrail feedback hook", harness, event)
				}
			}
		})
	}
}

func TestNonClaudeHookHarnessesExposeBeadsLifecycleHooks(t *testing.T) {
	root := repoRoot(t)
	harnesses := map[string]struct {
		path   string
		prefix string
	}{
		"codex-cli":    {path: filepath.Join(root, ".codex", "hooks.json"), prefix: "codex"},
		"agy":          {path: filepath.Join(root, ".agents", "hooks.json"), prefix: "antigravity"},
		"opencode-cli": {path: filepath.Join(root, ".opencode", "hooks.json"), prefix: "opencode"},
		// Beads does not yet publish pi-hook; the managed Pi extension projects
		// the same lifecycle events through the stable Codex adapter.
		"pi-cli": {path: filepath.Join(root, ".pi", "hooks.json"), prefix: "codex"},
	}

	for harness, cfg := range harnesses {
		t.Run(harness, func(t *testing.T) {
			settings := readHookSettings(t, cfg.path)
			for event, suffix := range map[string]string{
				"SessionStart":     "SessionStart",
				"UserPromptSubmit": "UserPromptSubmit",
				"PreCompact":       "PreCompact",
				"PostCompact":      "PostCompact",
			} {
				want := "bd --db ~/beads/context-engine/.beads --dolt-auto-commit on " + cfg.prefix + "-hook " + suffix
				if !eventHasCommandContaining(settings, event, want) {
					t.Fatalf("%s missing %s Beads hook command %q", harness, event, want)
				}
			}
		})
	}
}

func TestHookManifestLocalScriptsExistAndAreExecutable(t *testing.T) {
	root := repoRoot(t)
	for _, manifestPath := range []string{
		filepath.Join(root, ".claude", "settings.json"),
		filepath.Join(root, ".codex", "hooks.json"),
		filepath.Join(root, ".agents", "hooks.json"),
		filepath.Join(root, ".opencode", "hooks.json"),
		filepath.Join(root, ".pi", "hooks.json"),
	} {
		t.Run(filepath.ToSlash(strings.TrimPrefix(manifestPath, root+string(os.PathSeparator))), func(t *testing.T) {
			settings := readHookSettings(t, manifestPath)
			for _, command := range allCommands(settings) {
				if !strings.Contains(command, "${CLAUDE_PROJECT_DIR}/.") && !strings.Contains(command, "${PI_PROJECT_DIR}/.") {
					continue
				}
				localPath := strings.Replace(command, "${CLAUDE_PROJECT_DIR}", root, 1)
				localPath = strings.Replace(localPath, "${PI_PROJECT_DIR}", root, 1)
				info, err := os.Stat(localPath)
				if err != nil {
					t.Fatalf("hook command %q points to missing script %s: %v", command, localPath, err)
				}
				if info.Mode()&0o111 == 0 {
					t.Fatalf("hook command %q script %s is not executable: mode %v", command, localPath, info.Mode())
				}
			}
		})
	}
}

func TestSpawnRoutingCreatesWorkersDetachedWithInitialPrompt(t *testing.T) {
	root := repoRoot(t)
	for _, script := range []string{
		".claude/hooks/pretool-spawn-routing",
		".codex/hooks/pretool-spawn-routing",
		".agents/hooks/pretool-spawn-routing",
		".opencode/hooks/pretool-spawn-routing",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script)))
		if err != nil {
			t.Fatalf("read %s: %v", script, err)
		}
		guidance := string(data)
		for _, required := range []string{"agm session new", "--detached", "--prompt-file <path>"} {
			if !strings.Contains(guidance, required) {
				t.Errorf("%s spawn guidance missing %q", script, required)
			}
		}
		if strings.Contains(guidance, "agm send msg <name>") {
			t.Errorf("%s retains the separate send sequence", script)
		}
	}
}

func TestPRGuardEscalationWorksOutsideAGM(t *testing.T) {
	root := repoRoot(t)
	for _, script := range []string{
		".claude/hooks/pretool-pr-guard",
		".codex/hooks/pretool-pr-guard",
		".agents/hooks/pretool-pr-guard",
		".opencode/hooks/pretool-pr-guard",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script)))
		if err != nil {
			t.Fatalf("read %s: %v", script, err)
		}
		guidance := string(data)
		for _, required := range []string{"agm escalate ask --session <registered-session>", "ask the current user directly"} {
			if !strings.Contains(guidance, required) {
				t.Errorf("%s escalation guidance missing %q", script, required)
			}
		}
	}
}

func TestBypassGuardEscalationIsRunnableAndTruthful(t *testing.T) {
	root := repoRoot(t)
	for _, script := range []string{
		".claude/hooks/pretool-bypass-guard",
		".codex/hooks/pretool-bypass-guard",
		".agents/hooks/pretool-bypass-guard",
		".opencode/hooks/pretool-bypass-guard",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script)))
		if err != nil {
			t.Fatalf("read %s: %v", script, err)
		}
		guidance := string(data)
		for _, required := range []string{
			"agm escalate ask --kind blocked-action --context",
			"--session <registered-session>",
			"ask the current user directly",
			"does not create or update a Bead",
		} {
			if !strings.Contains(guidance, required) {
				t.Errorf("%s escalation guidance missing %q", script, required)
			}
		}
		if strings.Contains(guidance, "Every escalation creates a bead") {
			t.Errorf("%s promises unimplemented Beads creation", script)
		}
	}
}

func TestOpenCodeHookParserRegressions(t *testing.T) {
	root := repoRoot(t)
	tests := []struct {
		name       string
		script     string
		command    string
		wantCode   int
		wantOutput string
	}{
		{
			name:     "bead close guard ignores close in comments",
			script:   ".opencode/hooks/pretool-bead-close-guard",
			command:  `bd comment ce-rpet --text "please close this after merge"`,
			wantCode: 0,
		},
		{
			name:       "bypass guard blocks short force push to main",
			script:     ".opencode/hooks/pretool-bypass-guard",
			command:    "git push -f origin main",
			wantCode:   2,
			wantOutput: "git push --force",
		},
		{
			name:     "bypass guard allows short force push to feature branch",
			script:   ".opencode/hooks/pretool-bypass-guard",
			command:  "git push -f origin feat/harness-model-parity",
			wantCode: 0,
		},
		{
			name:       "pr guard catches repo flag before create",
			script:     ".opencode/hooks/pretool-pr-guard",
			command:    "gh pr -R vbonnet/dear-agent create --title test --body test",
			wantCode:   2,
			wantOutput: "gh pr create",
		},
		{
			name:       "spawn routing skips launcher prefix",
			script:     ".opencode/hooks/pretool-spawn-routing",
			command:    "env claude-code --continue",
			wantCode:   0,
			wantOutput: "outside AGM/VROOM",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, output := runHookScript(t, filepath.Join(root, tc.script), tc.command)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d; output: %s", code, tc.wantCode, output)
			}
			if tc.wantOutput != "" && !strings.Contains(output, tc.wantOutput) {
				t.Fatalf("output missing %q: %s", tc.wantOutput, output)
			}
		})
	}
}

func readHookSettings(t *testing.T, path string) hookSettings {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var settings hookSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(settings.Hooks) == 0 {
		t.Fatalf("%s has no hooks", path)
	}
	return settings
}

func runHookScript(t *testing.T, script, command string) (int, string) {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"tool_name": "Bash",
		"tool_input": map[string]string{
			"command": command,
		},
	})
	if err != nil {
		t.Fatalf("marshal hook input: %v", err)
	}

	cmd := exec.Command(script)
	cmd.Stdin = strings.NewReader(string(input))
	output, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(output)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), string(output)
	}
	t.Fatalf("run hook script %s: %v; output: %s", script, err, output)
	return -1, string(output)
}

func allCommands(settings hookSettings) []string {
	var commands []string
	for _, groups := range settings.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				commands = append(commands, hook.Command)
			}
		}
	}
	return commands
}

func eventHasCommandContaining(settings hookSettings, event, substr string) bool {
	for _, group := range settings.Hooks[event] {
		for _, hook := range group.Hooks {
			if strings.Contains(hook.Command, substr) {
				return true
			}
		}
	}
	return false
}

func hasCommandContaining(commands []string, substr string) bool {
	for _, command := range commands {
		if strings.Contains(command, substr) {
			return true
		}
	}
	return false
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestSupervisorHooks(t *testing.T) {
	bin := t.TempDir()
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../cmd/pretool-supervisor-guard")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("AGM_CODEX_HOOK_ROOT", "")
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	for _, tc := range []struct{ dir, role, tool, input string }{
		{".codex", "orchestrator", "Bash", `{"tool_name":"Bash","tool_input":{"command":"git commit"}}`},
		{".codex", "orchestrator", "apply_patch", `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Delete File: a.go\n*** End Patch"}}`},
		{".agents", "overseer", "run_command", `{"toolCall":{"name":"run_command","args":{"CommandLine":"git commit"}}}`},
		{".agents", "overseer", "edit_file", `{"toolCall":{"name":"edit_file","args":{"Path":"/repo/a.go"}}}`},
		{".agents", "overseer", "write_file", `{"toolCall":{"name":"write_file","args":{"Path":"/repo/a.go"}}}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			settings := readHookSettings(t, filepath.Join(repoRoot(t), tc.dir, "hooks.json"))
			var command string
			for _, group := range settings.Hooks["PreToolUse"] {
				for _, h := range group.Hooks {
					if strings.Contains(h.Command, "pretool-supervisor-guard") && regexp.MustCompile(group.Matcher).MatchString(tc.tool) {
						command = h.Command
					}
				}
			}
			if command == "" {
				t.Fatal("missing supervisor hook")
			}
			t.Setenv("AGM_SESSION_NAME", "vroom-"+tc.role)
			cmd := exec.Command("/bin/sh", "-c", command)
			var stderr bytes.Buffer
			cmd.Stdin, cmd.Stderr = strings.NewReader(tc.input), &stderr
			out, err := cmd.Output()
			reason := stderr.String()
			if tc.dir == ".agents" {
				var reply struct{ Decision, Reason string }
				if err != nil || json.Unmarshal(out, &reply) != nil || reply.Decision != "deny" {
					t.Fatalf("AGY: %v %s %s", err, out, reason)
				}
				reason = reply.Reason
			} else if cmd.ProcessState.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("Codex: %v %s %s", err, out, reason)
			}
			if !strings.Contains(reason, "vroom-dispatch-direct") || !strings.Contains(reason, tc.role) {
				t.Fatalf("missing delegation guidance: %s", reason)
			}
		})
	}
}
