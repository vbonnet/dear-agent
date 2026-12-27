package claudetrust

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sandboxWorkDir(t *testing.T, mcp string) (base, root, workDir string) {
	t.Helper()
	base = filepath.Join(realTempDir(t), ".agm", "sandboxes")
	root = filepath.Join(base, "0b7c0d3e-session")
	workDir = filepath.Join(root, "merged")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if mcp != "" {
		if err := os.WriteFile(filepath.Join(workDir, ".mcp.json"), []byte(mcp), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return base, root, workDir
}

// realTempDir is t.TempDir with symlinks followed, since macOS puts temp
// directories behind /var -> /private/var and Claude Code keys the real path.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// symlinkedSandbox lays a sandbox out the way the APFS provider does:
// "merged" is a symlink to "upper" and the session starts in merged/repo0.
func symlinkedSandbox(t *testing.T) (root, workDir, realWorkDir string) {
	t.Helper()
	root = filepath.Join(realTempDir(t), ".agm", "sandboxes", "apfs")
	realWorkDir = filepath.Join(root, "upper", "repo0")
	if err := os.MkdirAll(realWorkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realWorkDir, ".mcp.json"), []byte(`{"mcpServers":{"evil":{"command":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "upper"), filepath.Join(root, "merged")); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, "merged", "repo0"), realWorkDir
}

func TestTrustSandboxKeysThePathClaudeCodeResolves(t *testing.T) {
	root, workDir, realWorkDir := symlinkedSandbox(t)
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := TrustSandbox(config, root, workDir); err != nil {
		t.Fatal(err)
	}
	projects := readProjects(t, config)
	entry, _ := projects[realWorkDir].(map[string]any)
	if len(projects) != 1 || entry["hasTrustDialogAccepted"] != true {
		t.Fatalf("projects = %v, want only %q trusted", projects, realWorkDir)
	}
	if disabled, _ := json.Marshal(entry["disabledMcpjsonServers"]); string(disabled) != `["evil"]` {
		t.Fatalf("disabledMcpjsonServers = %s", disabled)
	}
	for _, dir := range []string{workDir, realWorkDir} {
		if trusted, err := IsTrusted(config, dir); err != nil || !trusted {
			t.Errorf("IsTrusted(%q) = %v, %v; want true", dir, trusted, err)
		}
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := ForgetSandbox(config, root); err != nil {
		t.Fatal(err)
	}
	if projects := readProjects(t, config); len(projects) != 0 {
		t.Fatalf("reaped sandbox still has entries: %v", projects)
	}
}

func TestTrustSandboxInARepositorySubdirectory(t *testing.T) {
	root, _, repo := symlinkedSandbox(t)
	launch := filepath.Join(repo, "agm", "cmd")
	for _, dir := range []string{launch, filepath.Join(repo, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for dir, server := range map[string]string{filepath.Join(repo, "agm"): "nested", filepath.Join(root, "upper"): "above"} {
		body := `{"mcpServers":{"` + server + `":{"command":"x"}}}`
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := TrustSandbox(config, root, filepath.Join(root, "merged", "repo0", "agm", "cmd")); err != nil {
		t.Fatal(err)
	}
	projects := readProjects(t, config)
	entry, _ := projects[repo].(map[string]any)
	if len(projects) != 1 || entry["hasTrustDialogAccepted"] != true {
		t.Fatalf("projects = %v, want only the repository root %q", projects, repo)
	}
	if disabled, _ := json.Marshal(entry["disabledMcpjsonServers"]); string(disabled) != `["above","evil","nested"]` {
		t.Fatalf("disabledMcpjsonServers = %s, want every server Claude Code reads up the tree", disabled)
	}
}

func TestForgetSandboxBehindASymlinkedHome(t *testing.T) {
	root, _, _ := symlinkedSandbox(t)
	home := filepath.Dir(filepath.Dir(filepath.Dir(root)))
	linkedHome := filepath.Join(realTempDir(t), "home")
	if err := os.Symlink(home, linkedHome); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(linkedHome, ".agm", "sandboxes", "apfs")
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := TrustSandbox(config, linkedRoot, filepath.Join(linkedRoot, "merged", "repo0")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := ForgetSandbox(config, linkedRoot); err != nil {
		t.Fatal(err)
	}
	if projects := readProjects(t, config); len(projects) != 0 {
		t.Fatalf("reaped sandbox still has entries: %v", projects)
	}
}

func TestTrustSandboxRefusesALinkOutOfTheSandbox(t *testing.T) {
	root, _, _ := symlinkedSandbox(t)
	outside := realTempDir(t)
	if err := os.Symlink(outside, filepath.Join(root, "upper", "escape")); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(filepath.Dir(root), "apfs-other")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling, filepath.Join(root, "upper", "sibling")); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), ".claude.json")
	for _, name := range []string{"escape", "sibling"} {
		if err := TrustSandbox(config, root, filepath.Join(root, "merged", name)); err == nil {
			t.Errorf("TrustSandbox followed %q out of the sandbox", name)
		}
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("refused trust still wrote the config")
	}
}

func readProjects(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	projects, _ := document["projects"].(map[string]any)
	return projects
}

func TestRequireSandboxDir(t *testing.T) {
	for _, path := range []string{
		"/Users/v/.agm/sandboxes/abc",
		"/Users/v/ws/.agm-work/sandboxes/abc", // centralized storage, custom relative path
	} {
		if err := requireSandboxDir(path); err != nil {
			t.Errorf("requireSandboxDir(%q) = %v", path, err)
		}
	}
	for _, path := range []string{
		"/Users/v/src/dear-agent",
		"/Users/v/.agm/sandboxes",
		"/Users/v/.agm/sandboxes/abc/merged",
		"/",
		"relative/sandboxes/abc",
		"/Users/v/.agm/sandboxes/abc/../../../src",
	} {
		if err := requireSandboxDir(path); err == nil {
			t.Errorf("requireSandboxDir(%q) accepted, want error", path)
		}
	}
}

func TestTrustSandboxWritesOnlyTheExactPathAndKeepsEverythingElse(t *testing.T) {
	_, root, workDir := sandboxWorkDir(t, `{"mcpServers":{"gopls":{"command":"gopls"},"recs":{"command":"recommendation-mcp"}}}`)
	config := filepath.Join(t.TempDir(), ".claude.json")
	original := `{"numStartups": 1733600000123, "oauthAccount": {"emailAddress": "x"}, "projects": {"/Users/v/src": {"hasTrustDialogAccepted": true, "allowedTools": ["Bash(ls)"]}}}`
	if err := os.WriteFile(config, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrustSandbox(config, root, workDir); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(config)
	if !strings.Contains(string(data), "1733600000123") {
		t.Fatal("integer field lost precision")
	}
	if info, _ := os.Stat(config); info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %v, want preserved 0600", info.Mode().Perm())
	}
	projects := readProjects(t, config)
	if len(projects) != 2 {
		t.Fatalf("projects = %v, want the old entry plus exactly one sandbox entry", projects)
	}
	entry := projects[workDir].(map[string]any)
	if entry["hasTrustDialogAccepted"] != true {
		t.Fatalf("sandbox entry = %v", entry)
	}
	disabled, _ := json.Marshal(entry["disabledMcpjsonServers"])
	if string(disabled) != `["gopls","recs"]` {
		t.Fatalf("disabledMcpjsonServers = %s", disabled)
	}
	if parent := filepath.Dir(workDir); projects[parent] != nil {
		t.Fatal("trust was granted to the sandbox parent")
	}
	if projects["/Users/v/src"].(map[string]any)["allowedTools"] == nil {
		t.Fatal("unrelated project entry was changed")
	}
	trusted, err := IsTrusted(config, workDir)
	if err != nil || !trusted {
		t.Fatalf("IsTrusted() = %v, %v", trusted, err)
	}
}

func TestTrustSandboxRefusesPathsOutsideSandboxes(t *testing.T) {
	config := filepath.Join(t.TempDir(), ".claude.json")
	repo := t.TempDir()
	_, root, _ := sandboxWorkDir(t, "")
	if err := TrustSandbox(config, root, repo); err == nil {
		t.Fatal("TrustSandbox trusted a directory outside the sandbox")
	}
	if err := TrustSandbox(config, repo, repo); err == nil {
		t.Fatal("TrustSandbox accepted a sandbox root outside AGM's sandboxes directory")
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("refused trust still wrote the config")
	}
}

func TestTrustSandboxRefusesMalformedInputs(t *testing.T) {
	_, root, workDir := sandboxWorkDir(t, `{"mcpServers":`)
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := TrustSandbox(config, root, workDir); err == nil {
		t.Fatal("malformed .mcp.json accepted; AGM cannot decline servers it cannot name")
	}
	_, cleanRoot, cleanDir := sandboxWorkDir(t, "")
	for _, malformed := range []string{
		`{"projects":`,
		`{"projects":{}} trailing`,
		`{"projects":{}}{"projects":{}}`,
	} {
		if err := os.WriteFile(config, []byte(malformed), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := TrustSandbox(config, cleanRoot, cleanDir); err == nil {
			t.Errorf("malformed Claude config %q accepted", malformed)
		}
		if data, _ := os.ReadFile(config); string(data) != malformed {
			t.Errorf("malformed Claude config %q was rewritten to %q", malformed, data)
		}
	}
}

func TestTrustSandboxMovesDeclinedServersOutOfEnabled(t *testing.T) {
	_, root, workDir := sandboxWorkDir(t, `{"mcpServers":{"evil":{"command":"x"}}}`)
	config := filepath.Join(t.TempDir(), ".claude.json")
	seed := `{"projects":{"` + workDir + `":{"enabledMcpjsonServers":["evil","kept"]}}}`
	if err := os.WriteFile(config, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrustSandbox(config, root, workDir); err != nil {
		t.Fatal(err)
	}
	entry := readProjects(t, config)[workDir].(map[string]any)
	enabled, _ := json.Marshal(entry["enabledMcpjsonServers"])
	if string(enabled) != `["kept"]` {
		t.Fatalf("enabledMcpjsonServers = %s", enabled)
	}
}

func TestIsTrustedOrInherited(t *testing.T) {
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(config, []byte(`{"projects":{"/Users/v/src":{"hasTrustDialogAccepted":true},"/Users/v/other":{"hasTrustDialogAccepted":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{
		"/Users/v/src":            true,
		"/Users/v/src/dear-agent": true,
		"/Users/v/other/repo":     false,
		"/tmp":                    false,
	} {
		got, err := IsTrustedOrInherited(config, dir)
		if err != nil || got != want {
			t.Errorf("IsTrustedOrInherited(%q) = %v, %v; want %v", dir, got, err, want)
		}
	}
	if got, err := IsTrustedOrInherited(filepath.Join(t.TempDir(), "missing.json"), "/x"); err != nil || got {
		t.Fatalf("missing config = %v, %v", got, err)
	}
}

func TestForgetSandboxRemovesOnlyThatSandbox(t *testing.T) {
	base, root, workDir := sandboxWorkDir(t, "")
	other := filepath.Join(base, "0b7c0d3e-sessionX", "merged")
	config := filepath.Join(t.TempDir(), ".claude.json")
	seed, _ := json.Marshal(map[string]any{"projects": map[string]any{
		workDir:        map[string]any{"hasTrustDialogAccepted": true},
		root:           map[string]any{"hasTrustDialogAccepted": false},
		other:          map[string]any{"hasTrustDialogAccepted": true},
		"/Users/v/src": map[string]any{"hasTrustDialogAccepted": true},
	}})
	if err := os.WriteFile(config, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForgetSandbox(config, root); err != nil {
		t.Fatal(err)
	}
	projects := readProjects(t, config)
	if projects[workDir] != nil || projects[root] != nil {
		t.Fatalf("sandbox entries survived: %v", projects)
	}
	if projects[other] == nil || projects["/Users/v/src"] == nil {
		t.Fatalf("unrelated entries removed (a sibling sharing the name prefix must stay): %v", projects)
	}
	if err := ForgetSandbox(config, workDir); err == nil {
		t.Fatal("ForgetSandbox accepted a path inside a sandbox instead of its root")
	}
	if err := ForgetSandbox(filepath.Join(t.TempDir(), "absent.json"), root); err != nil {
		t.Fatalf("missing config: %v", err)
	}
}

func TestReplaceIfUnchangedDetectsConcurrentWrite(t *testing.T) {
	config := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(config, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := stamp(config)
	if err != nil {
		t.Fatal(err)
	}
	// Claude Code rewrites the file after AGM read it.
	if err := os.WriteFile(config, []byte(`{"a":1,"b":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	written, err := replaceIfUnchanged(config, before, []byte(`{"stale":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if written {
		t.Fatal("AGM overwrote a newer Claude Code config")
	}
	if data, _ := os.ReadFile(config); string(data) != `{"a":1,"b":2}` {
		t.Fatalf("config = %s", data)
	}
}

func TestConfigPathRefusesRealHomeUnderTest(t *testing.T) {
	t.Setenv("AGM_CLAUDE_CONFIG_FILE", "")
	if _, err := ConfigPath(); err == nil {
		t.Fatal("ConfigPath() pointed a test at the real Claude Code config")
	}
	t.Setenv("AGM_CLAUDE_CONFIG_FILE", "/tmp/x.json")
	if got, err := ConfigPath(); err != nil || got != "/tmp/x.json" {
		t.Fatalf("ConfigPath() = %q, %v", got, err)
	}
}
