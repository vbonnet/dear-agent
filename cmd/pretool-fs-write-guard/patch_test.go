package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/fsguard"
)

// TestRunApplyPatch covers Codex, which edits files with the apply_patch tool
// and sends the whole patch as tool_input.command.
func TestRunApplyPatch(t *testing.T) {
	// Paths are only judged, never written, so the home need not exist. A
	// temporary one would sit in a temp folder, which the policy leaves writable.
	const home = "/patch-guard-home"
	worktree := filepath.Join(home, "worktrees", "repo", "branch")
	source := filepath.Join(home, "src", "repo")
	t.Setenv("HOME", home)
	for _, name := range []string{fsguard.EnvConfig, fsguard.EnvProtected, fsguard.EnvWritable, fsguard.EnvWorktreesDir, fsguard.EnvEnforcement} {
		t.Setenv(name, "") // the default policy, whatever this machine sets
	}
	t.Setenv(fsguard.EnvDisableLog, "1")

	tests := []struct {
		name    string
		cwd     string
		input   any
		blocked bool
		wantErr string
	}{
		{name: "relative file in a worktree", cwd: worktree, input: patch("*** Add File: a.txt", "+x")},
		{name: "relative file in ~/src", cwd: source, input: patch("*** Add File: a.txt", "+x"), blocked: true, wantErr: "~/src"},
		{name: "absolute file in ~/src", cwd: worktree, input: patch("*** Update File: "+source+"/a.txt", "@@", "-x", "+y"), blocked: true, wantErr: "~/src"},
		{name: "second file in ~/src", cwd: worktree, input: patch("*** Add File: a.txt", "+x", "*** Delete File: "+source+"/a.txt"), blocked: true, wantErr: "~/src"},
		{name: "move into ~/src", cwd: worktree, input: patch("*** Update File: a.txt", "*** Move to: "+source+"/a.txt", "@@", "-x", "+y"), blocked: true, wantErr: "~/src"},
		{name: "parent path into ~/src", cwd: worktree, input: patch("*** Add File: ../../../src/repo/a.txt", "+x"), blocked: true, wantErr: "~/src"},
		{name: "tilde is a folder name to Codex", cwd: source, input: patch("*** Add File: ~/worktrees/a.txt", "+x"), blocked: true, wantErr: "~/src"},
		{name: "dotfile", cwd: worktree, input: patch("*** Update File: "+home+"/.zshrc", "@@", "-x", "+y"), blocked: true, wantErr: "dotfile"},
		{name: "no file named", cwd: worktree, input: map[string]string{"command": "hello"}, blocked: true, wantErr: "apply_patch"},
		{name: "no patch", cwd: worktree, input: map[string]string{}, blocked: true, wantErr: "apply_patch"},
		{name: "unexpected input shape", cwd: worktree, input: []string{"x"}, blocked: true, wantErr: "apply_patch"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envelope, err := json.Marshal(map[string]any{"tool_name": "apply_patch", "cwd": tc.cwd, "tool_input": tc.input})
			if err != nil {
				t.Fatal(err)
			}
			var out, errOut bytes.Buffer
			code := run(bytes.NewReader(envelope), &out, &errOut)
			want := 0
			if tc.blocked {
				want = 2
			}
			if code != want {
				t.Fatalf("run() = %d, want %d; stderr %q", code, want, errOut.String())
			}
			// Codex blocks only when stderr says why.
			if !strings.Contains(errOut.String(), tc.wantErr) {
				t.Errorf("stderr = %q, want it to mention %q", errOut.String(), tc.wantErr)
			}
		})
	}
}

func patch(lines ...string) map[string]string {
	body := append([]string{"*** Begin Patch"}, lines...)
	return map[string]string{"command": strings.Join(append(body, "*** End Patch"), "\n")}
}
