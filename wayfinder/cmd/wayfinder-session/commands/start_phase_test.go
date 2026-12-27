package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

func TestRunStartPhaseLeavesLegacyHistoryUntouchedWhenTrackerSetupFails(t *testing.T) {
	projectDir := t.TempDir()
	previousProjectDir := projectDirectory
	previousAllowDirty := allowDirty
	projectDirectory = projectDir
	allowDirty = true
	t.Cleanup(func() {
		projectDirectory = previousProjectDir
		allowDirty = previousAllowDirty
	})

	st := status.NewStatusV2("start-phase-guard", "service", "low")
	if err := status.WriteV2ToDir(st, projectDir); err != nil {
		t.Fatalf("seed status file: %v", err)
	}

	legacyPath := filepath.Join(projectDir, history.LegacyHistoryFilename)
	if err := os.WriteFile(legacyPath, []byte("{\"event\":\"seed\"}\n"), 0o600); err != nil {
		t.Fatalf("seed legacy history: %v", err)
	}

	notDirectory := filepath.Join(projectDir, "not-a-directory")
	if err := os.WriteFile(notDirectory, []byte("block mkdir"), 0o600); err != nil {
		t.Fatalf("seed telemetry path blocker: %v", err)
	}
	t.Setenv("ENGRAM_TELEMETRY_PATH", filepath.Join(notDirectory, "telemetry.jsonl"))

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := runStartPhase(cmd, []string{status.WaypointV2Charter}); err == nil {
		t.Fatal("runStartPhase succeeded despite invalid telemetry path")
	}

	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("failed start migrated the legacy history file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, history.HistoryFilename)); !os.IsNotExist(err) {
		t.Fatalf("failed start created %s (stat err: %v)", history.HistoryFilename, err)
	}
}

func TestRunStartPhaseRecordsRefusedOperation(t *testing.T) {
	projectDir := t.TempDir()
	previousProjectDir := projectDirectory
	previousAllowDirty := allowDirty
	projectDirectory = projectDir
	allowDirty = true
	t.Cleanup(func() {
		projectDirectory = previousProjectDir
		allowDirty = previousAllowDirty
	})

	st := status.NewStatusV2("start-phase-refused", "feature", "M")
	if err := status.WriteV2ToDir(st, projectDir); err != nil {
		t.Fatalf("seed status file: %v", err)
	}

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := runStartPhase(cmd, []string{status.WaypointV2Problem}); err == nil {
		t.Fatal("runStartPhase started PROBLEM before CHARTER completed")
	}

	events, err := history.New(projectDir).Read()
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	for _, e := range events {
		if e.Type == history.EventTypeValidationFailed && e.Phase == status.WaypointV2Problem {
			if op, _ := e.Data["operation"].(string); op != history.OperationStart {
				t.Errorf("refused start recorded operation %q, want %q", op, history.OperationStart)
			}
			return
		}
	}
	t.Fatalf("no validation.failed event for the refused start in %+v", events)
}

// TestRunStartPhaseDirtyCheckIgnoresWayfinderBookkeeping drives start-phase
// with the dirty check on. A refused start appends validation.failed to
// WAYFINDER-HISTORY.jsonl and the gates write .wayfinder-cache/; neither may
// block the retry, while an ordinary uncommitted file still must.
func TestRunStartPhaseDirtyCheckIgnoresWayfinderBookkeeping(t *testing.T) {
	tests := []struct {
		name string
		// dirty runs after the first, refused start and before the retry.
		dirty     func(t *testing.T, projectDir string)
		wantDirty string // substring of the dirty-check refusal; "" means none
	}{
		{
			name:  "history log appended by the refused start",
			dirty: func(*testing.T, string) {},
		},
		{
			name: "gate cache under .wayfinder-cache",
			dirty: func(t *testing.T, projectDir string) {
				cacheDir := filepath.Join(projectDir, ".wayfinder-cache", "code-verification")
				if err := os.MkdirAll(cacheDir, 0o700); err != nil {
					t.Fatalf("create cache dir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(cacheDir, "bead-1.json"), []byte("{}"), 0o600); err != nil {
					t.Fatalf("write cache file: %v", err)
				}
			},
		},
		{
			name: "ordinary uncommitted file",
			dirty: func(t *testing.T, projectDir string) {
				if err := os.WriteFile(filepath.Join(projectDir, "notes.txt"), []byte("user change\n"), 0o600); err != nil {
					t.Fatalf("write user file: %v", err)
				}
			},
			wantDirty: "notes.txt",
		},
		{
			name: "ordinary new file hidden by the user's Git settings",
			dirty: func(t *testing.T, projectDir string) {
				gittest.Run(t, projectDir, "config", "status.showUntrackedFiles", "no")
				if err := os.WriteFile(filepath.Join(projectDir, "notes.txt"), []byte("user change\n"), 0o600); err != nil {
					t.Fatalf("write user file: %v", err)
				}
			},
			wantDirty: "notes.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectDir := gittest.NewRepo(t)
			previousProjectDir := projectDirectory
			previousAllowDirty := allowDirty
			projectDirectory = projectDir
			allowDirty = false
			t.Cleanup(func() {
				projectDirectory = previousProjectDir
				allowDirty = previousAllowDirty
			})

			st := status.NewStatusV2("start-phase-retry", "feature", "M")
			if err := status.WriteV2ToDir(st, projectDir); err != nil {
				t.Fatalf("seed status file: %v", err)
			}
			gittest.Run(t, projectDir, "add", ".")
			gittest.Run(t, projectDir, "commit", "-m", "seed wayfinder session")

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())

			// First attempt: PROBLEM before CHARTER is refused by validation,
			// which records validation.failed in the history log.
			err := runStartPhase(cmd, []string{status.WaypointV2Problem})
			if err == nil || !strings.Contains(err.Error(), "validation failed") {
				t.Fatalf("first start-phase error = %v, want a validation refusal", err)
			}
			if out := gittest.Run(t, projectDir, "status", "--porcelain", history.HistoryFilename); out == "" {
				t.Fatalf("refused start did not leave %s uncommitted; the test no longer exercises the retry", history.HistoryFilename)
			}

			tt.dirty(t, projectDir)

			// Retry: it must reach validation again unless a real user change
			// is present.
			err = runStartPhase(cmd, []string{status.WaypointV2Problem})
			if err == nil {
				t.Fatal("retry started PROBLEM before CHARTER completed")
			}
			gotDirty := strings.Contains(err.Error(), "uncommitted files detected")
			if tt.wantDirty == "" {
				if gotDirty {
					t.Fatalf("retry refused by the dirty check: %v", err)
				}
				if !strings.Contains(err.Error(), "validation failed") {
					t.Fatalf("retry error = %v, want a validation refusal", err)
				}
				return
			}
			if !gotDirty || !strings.Contains(err.Error(), tt.wantDirty) {
				t.Fatalf("retry error = %v, want a dirty-check refusal naming %s", err, tt.wantDirty)
			}
			if strings.Contains(err.Error(), history.HistoryFilename) {
				t.Errorf("dirty-check refusal names Wayfinder's history log: %v", err)
			}
		})
	}
}

// TestRunStartPhaseRefusesWhenGitCannotAnswer covers a dirty check that cannot
// run: start-phase must stop, say how to go on, and leave the project alone.
func TestRunStartPhaseRefusesWhenGitCannotAnswer(t *testing.T) {
	projectDir := t.TempDir()
	previousProjectDir, previousAllowDirty := projectDirectory, allowDirty
	projectDirectory, allowDirty = projectDir, false
	t.Cleanup(func() { projectDirectory, allowDirty = previousProjectDir, previousAllowDirty })

	st := status.NewStatusV2("start-phase-no-git", "feature", "M")
	if err := status.WriteV2ToDir(st, projectDir); err != nil {
		t.Fatalf("seed status file: %v", err)
	}
	statusPath := filepath.Join(projectDir, status.StatusFilename)
	before, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	err = runStartPhase(cmd, []string{status.WaypointV2Charter})
	if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "--allow-dirty") {
		t.Errorf("runStartPhase() error = %v, want the missing Git and the --allow-dirty way out", err)
	}
	after, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("refused start changed the status file:\n%s", after)
	}
}
