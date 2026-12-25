package commands

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
)

func TestArchiveStatsCmd(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "wf", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := strings.Join([]string{
		`{"timestamp":"2026-08-01T10:00:00Z","type":"wayfinder.phase.started","phase":"CHARTER"}`,
		`{"timestamp":"2026-08-01T10:00:10Z","type":"validation.failed","phase":"CHARTER"}`,
		`{"timestamp":"2026-08-01T10:01:00Z","type":"wayfinder.phase.completed","phase":"CHARTER"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, history.HistoryFilename), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}

	var text bytes.Buffer
	ArchiveStatsCmd.SetOut(&text)
	archiveStatsJSON = false
	if err := ArchiveStatsCmd.RunE(ArchiveStatsCmd, []string{root}); err != nil {
		t.Fatalf("text run: %v", err)
	}
	for _, want := range []string{"Sessions: 1", "Gate rejections: 1, in 1 sessions", "CHARTER", "1m0s", "RETRO"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text output missing %q:\n%s", want, text.String())
		}
	}

	var out bytes.Buffer
	ArchiveStatsCmd.SetOut(&out)
	archiveStatsJSON = true
	t.Cleanup(func() { archiveStatsJSON = false })
	if err := ArchiveStatsCmd.RunE(ArchiveStatsCmd, []string{root}); err != nil {
		t.Fatalf("json run: %v", err)
	}
	var report history.ArchiveReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, out.String())
	}
	if report.Sessions != 1 || report.QuickRecoveries != 1 {
		t.Errorf("report = %+v", report)
	}
}

func TestArchiveStatsCmdRequiresRoot(t *testing.T) {
	if err := ArchiveStatsCmd.Args(ArchiveStatsCmd, nil); err == nil {
		t.Fatal("expected an argument error without a root")
	}
}
