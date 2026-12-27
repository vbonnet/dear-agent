package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/config"
)

func TestWorkspaceListDoesNotReportUnqueriedStoreAsEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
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

func TestWorkspaceListDistinguishesKnownZeroFromUnknown(t *testing.T) {
	prior := cfg
	t.Cleanup(func() { cfg = prior })
	cfg = config.Default()
	zero, populated := 0, 36
	output := formatWorkspaceTable([]workspaceInfo{
		{name: "queried-empty", path: "/empty", sessionCount: &zero},
		{name: "queried-full", path: "/full", sessionCount: &populated},
		{name: "unavailable", path: "/missing"},
	})
	for _, want := range []string{"queried-empty /empty 0", "queried-full /full 36", "unavailable /missing unknown"} {
		if !strings.Contains(strings.Join(strings.Fields(output), " "), want) {
			t.Fatalf("missing %q in workspace listing: %q", want, output)
		}
	}
}
