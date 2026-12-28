package hookparity_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// codexHookResult is one PreToolUse hook run, judged the way Codex judges it.
type codexHookResult struct {
	command string
	code    int
	stderr  string
}

// blocks reports whether Codex stops the tool call. Codex blocks on exit code 2
// only when stderr holds a reason. It records every other non-zero exit, and an
// exit 2 with an empty stderr, as a failed hook and then runs the tool.
func (r codexHookResult) blocks() bool {
	return r.code == 2 && strings.TrimSpace(r.stderr) != ""
}

func TestCodexPreToolUseHooksBlockFromAnyDirectory(t *testing.T) {
	project := codexHookProject(t)
	settings := readHookSettings(t, filepath.Join(project, ".codex", "hooks.json"))

	for _, start := range []string{".", filepath.Join("agm", "cmd")} {
		for _, tc := range []struct {
			name    string
			command string
			blocked bool
		}{
			{name: "commit that skips its checks", command: "git commit --no-verify -m wip", blocked: true},
			{name: "bare force push", command: "git push --force origin main", blocked: true},
			{name: "raw pull request", command: "gh pr create --title t --body b", blocked: true},
			{name: "Beads database override", command: "BEADS_DIR=/tmp/beads bd list", blocked: true},
			{name: "Bead closed without its checks", command: "bd close", blocked: true},
			{name: "ordinary command", command: "git status", blocked: false},
		} {
			t.Run(filepath.ToSlash(start)+"/"+tc.name, func(t *testing.T) {
				results := runCodexPreToolUse(t, settings, filepath.Join(project, start), tc.command)
				blocked := false
				for _, result := range results {
					blocked = blocked || result.blocks()
					if result.code != 0 && !result.blocks() {
						t.Errorf("Codex would ignore hook %q: exit %d, stderr %q", result.command, result.code, result.stderr)
					}
				}
				if blocked != tc.blocked {
					t.Errorf("blocked = %t, want %t for %q", blocked, tc.blocked, tc.command)
				}
			})
		}
	}
}

// codexHookProject copies the shipped Codex hooks into a fresh repository, so
// the test depends on the hooks and not on the checkout it runs from.
func codexHookProject(t *testing.T) string {
	t.Helper()
	project := filepath.Join(t.TempDir(), "folder with spaces")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	gittest.InitRepo(t, project)
	if err := os.CopyFS(filepath.Join(project, ".codex"), os.DirFS(filepath.Join(repoRoot(t), ".codex"))); err != nil {
		t.Fatalf("copy Codex hooks: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(project, "agm", "cmd"), 0o755); err != nil {
		t.Fatal(err)
	}
	return project
}

// runCodexPreToolUse runs each matching hook as Codex does: through a shell, in
// the session's own directory, with the event on stdin.
func runCodexPreToolUse(t *testing.T, settings hookSettings, dir, toolCommand string) []codexHookResult {
	t.Helper()
	event, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"cwd":             dir,
		"tool_name":       "Bash",
		"tool_input":      map[string]string{"command": toolCommand},
	})
	if err != nil {
		t.Fatal(err)
	}

	var results []codexHookResult
	for _, group := range settings.Hooks["PreToolUse"] {
		if !regexp.MustCompile("^(?:" + group.Matcher + ")$").MatchString("Bash") {
			continue
		}
		for _, hook := range group.Hooks {
			var stderr bytes.Buffer
			cmd := exec.Command("sh", "-c", hook.Command)
			cmd.Dir = dir
			cmd.Env = withoutHookRoots(os.Environ())
			cmd.Stdin = bytes.NewReader(event)
			cmd.Stderr = &stderr
			code := 0
			if err := cmd.Run(); err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run hook %q: %v", hook.Command, err)
				}
				code = exitErr.ExitCode()
			}
			results = append(results, codexHookResult{command: hook.Command, code: code, stderr: stderr.String()})
		}
	}
	if len(results) == 0 {
		t.Fatal("no PreToolUse hook matches the Bash tool")
	}
	return results
}

// withoutHookRoots drops the variables that would point the hooks at another
// checkout: the one of the agent session or the Git hook that runs this test.
func withoutHookRoots(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if name == "AGM_CODEX_HOOK_ROOT" || name == "CLAUDE_PROJECT_DIR" || strings.HasPrefix(name, "GIT_") {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}
