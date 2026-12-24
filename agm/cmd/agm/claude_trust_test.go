package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// init points Claude Code trust writes in this package's tests at a scratch
// file, never the developer's real ~/.claude.json. It is an init rather than
// a TestMain so it composes with other package-level test setup.
func init() {
	dir, err := os.MkdirTemp("", "agm-claude-trust-*")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("AGM_CLAUDE_CONFIG_FILE", filepath.Join(dir, ".claude.json")); err != nil {
		panic(err)
	}
}

func TestPrepareClaudeWorkspaceTrust(t *testing.T) {
	config := filepath.Join(t.TempDir(), ".claude.json")
	t.Setenv("AGM_CLAUDE_CONFIG_FILE", config)
	// A centralized storage root can have any name, not only ".agm".
	storage, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sandboxDir := filepath.Join(storage, ".agm-work", "sandboxes", "s1", "merged")
	if err := os.MkdirAll(sandboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sandbox := &manifest.SandboxConfig{Enabled: true, ID: "s1", MergedPath: sandboxDir, WorkingDir: sandboxDir}

	if trusted, err := prepareClaudeWorkspaceTrust("codex-cli", sandbox, sandboxDir); err != nil || trusted {
		t.Fatalf("non-Claude harness = %v, %v; want untouched", trusted, err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("non-Claude harness wrote Claude trust")
	}

	repo := t.TempDir()
	if trusted, err := prepareClaudeWorkspaceTrust("claude-code", nil, repo); err != nil || trusted {
		t.Fatalf("untrusted unsandboxed dir = %v, %v; want false without writing", trusted, err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("AGM granted trust to a directory it did not create")
	}

	trusted, err := prepareClaudeWorkspaceTrust("claude-code", sandbox, sandboxDir)
	if err != nil || !trusted {
		t.Fatalf("sandboxed Claude = %v, %v; want trusted", trusted, err)
	}

	data, err := os.ReadFile(config)
	if err != nil || !strings.Contains(string(data), sandboxDir) {
		t.Fatalf("sandbox trust not recorded: %s, %v", data, err)
	}

	forgetClaudeSandboxTrust(sandbox)
	data, err = os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "" || strings.Contains(string(data), sandboxDir) {
		t.Fatalf("sandbox trust survived teardown: %s", data)
	}
}
