package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/config"
)

func TestWorkspaceListDoesNotReportUnqueriedStoreAsEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGM_DB_PATH", filepath.Join(home, "unqueried.db"))
	prior := cfg
	t.Cleanup(func() { cfg = prior })
	cfg = config.Default()
	cfg.Workspace = "test-current"
	cfg.WorkspaceConfigPath = filepath.Join(home, "workspaces.yaml")
	registry := `version: 1
workspaces:
  - name: other
    root: /tmp/test-other
    enabled: true
  - name: disabled
    root: /tmp/test-disabled
    enabled: false
`
	if err := os.WriteFile(cfg.WorkspaceConfigPath, []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}

	var err error
	output := captureStdout(t, func() {
		err = workspaceListCmd.RunE(workspaceListCmd, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "test-disabled") {
		t.Fatalf("disabled workspace listed: %q", output)
	}
	found := false
	for line := range strings.SplitSeq(output, "\n") {
		row := strings.Fields(line)
		if len(row) == 3 && row[0] == "other" && row[2] == "unknown" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unqueried workspace needs an unknown count: %q", output)
	}
	details := captureStdout(t, func() {
		err = workspaceShowCmd.RunE(workspaceShowCmd, []string{"other"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(details), " "), "Count: unknown") {
		t.Fatalf("unqueried workspace details need an unknown count: %q", details)
	}
	if _, err := os.Stat(os.Getenv("AGM_DB_PATH")); !os.IsNotExist(err) {
		t.Fatalf("noncurrent inventory should leave storage unopened, stat error = %v", err)
	}
}

func TestWorkspaceRemovalPromptReportsInventoryWithoutImplyingDeletion(t *testing.T) {
	zero, populated := 0, 36
	for _, tc := range []struct {
		count *int
		want  string
	}{{nil, "unknown"}, {&zero, "0"}, {&populated, "36"}} {
		text := workspaceRemovalDescription("/example", tc.count)
		if !strings.Contains(text, "Sessions: "+tc.want+"\n") || !strings.Contains(text, "remain intact") {
			t.Errorf("expected count %q and preservation notice, got %q", tc.want, text)
		}
	}
}

func TestWorkspaceCurrentInventory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prior := cfg
	t.Cleanup(func() { cfg = prior })
	cfg = config.Default()
	cfg.Workspace = "current"
	cfg.WorkspaceConfigPath = filepath.Join(home, "workspaces.yaml")
	registry := "version: 1\nworkspaces:\n  - name: current\n    root: /sample\n    enabled: true\n"
	if err := os.WriteFile(cfg.WorkspaceConfigPath, []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{filepath.Join(home, "sessions.db"), "0"},
		{home, "unknown"}, // A directory cannot be opened as a SQLite database.
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Setenv("AGM_DB_PATH", tc.path)
			var err error
			output := captureStdout(t, func() {
				err = workspaceListCmd.RunE(workspaceListCmd, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(strings.Fields(output), " "), "current /sample "+tc.want) {
				t.Fatalf("unexpected inventory: %q", output)
			}
			details := captureStdout(t, func() {
				err = workspaceShowCmd.RunE(workspaceShowCmd, []string{"current"})
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(strings.Fields(details), " "), "Count: "+tc.want) {
				t.Fatalf("unexpected details: %q", details)
			}
		})
	}
}

func TestWorkspaceRemovalPreservesUnqueriedSessions(t *testing.T) {
	home, resolveErr := filepath.EvalSymlinks(t.TempDir())
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	t.Setenv("HOME", home)
	t.Setenv("AGM_DB_PATH", filepath.Join(home, "unqueried.db"))
	prior := cfg
	t.Cleanup(func() { cfg = prior })
	cfg = config.Default()
	cfg.Workspace = "current"
	cfg.WorkspaceConfigPath = filepath.Join(home, "workspaces.yaml")
	root := filepath.Join(home, "other")
	sessions := filepath.Join(root, ".agm", "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(sessions, "saved")
	if err := os.WriteFile(marker, []byte("preserved"), 0600); err != nil {
		t.Fatal(err)
	}
	registry := fmt.Sprintf("version: 1\nworkspaces:\n  - name: current\n    root: /sample\n    enabled: true\n  - name: other\n    root: %q\n    enabled: true\n", root)
	if err := os.WriteFile(cfg.WorkspaceConfigPath, []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	output := captureStdout(t, func() {
		err = removeWorkspace("other", func(name, path string, count *int) (bool, error) {
			if name != "other" || path != root || count != nil {
				return false, fmt.Errorf("unexpected confirmation: %q %q %v", name, path, count)
			}
			return true, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "unknown") || !strings.Contains(output, sessions) {
		t.Fatalf("missing count or recovery location: %q", output)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "preserved" {
		t.Fatalf("session data changed: %q, %v", data, err)
	}
	if data, err := os.ReadFile(cfg.WorkspaceConfigPath); err != nil || strings.Contains(string(data), "other") || !strings.Contains(string(data), "current") {
		t.Fatalf("unexpected registry after removal: %q, %v", data, err)
	}
}
