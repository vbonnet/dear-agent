package coordinator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// installFakeWayfinder puts a `wayfinder` executable on PATH that exits 0
// without touching the project, standing in for `wayfinder session start`.
func installFakeWayfinder(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake wayfinder executable uses /bin/sh")
	}
	bin := t.TempDir()
	script := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(filepath.Join(bin, "wayfinder"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// runOneProject runs the coordinator over projectDir without a sandbox and
// returns the project's final execution and whether a completion event fired.
func runOneProject(t *testing.T, projectDir string) (*ProjectExecution, bool) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.SandboxDir = t.TempDir()
	coord := NewCoordinator(cfg, nil)

	completed := make(chan struct{}, 1)
	coord.GetMonitor().Subscribe(EventProjectCompleted, func(Event) {
		completed <- struct{}{}
	})

	if err := coord.Start(context.Background(), []string{projectDir}); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	proj := coord.Status()[projectDir]
	if proj == nil {
		t.Fatalf("Status() has no entry for %s", projectDir)
	}
	select {
	case <-completed:
		return proj, true
	case <-time.After(200 * time.Millisecond):
		return proj, false
	}
}

func TestRunProjectReportsInitializedAfterSessionStart(t *testing.T) {
	installFakeWayfinder(t)
	projectDir := t.TempDir()

	proj, completedEvent := runOneProject(t, projectDir)

	if proj.Status != StatusInitialized {
		t.Fatalf("status = %q, want %q: session start only initializes a project", proj.Status, StatusInitialized)
	}
	if completedEvent {
		t.Fatal("EventProjectCompleted emitted for a project that was only initialized")
	}
	if proj.CompletedAt.IsZero() {
		t.Fatal("CompletedAt not set when the coordinator finished with the project")
	}
}

func TestRunProjectReportsCompletedWhenCanonicalStatusIsCompleted(t *testing.T) {
	installFakeWayfinder(t)
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "WAYFINDER-STATUS.md"), completedStatusBytes("done"), 0o600); err != nil {
		t.Fatal(err)
	}

	proj, completedEvent := runOneProject(t, projectDir)

	if proj.Status != StatusCompleted {
		t.Fatalf("status = %q, want %q", proj.Status, StatusCompleted)
	}
	if !completedEvent {
		t.Fatal("EventProjectCompleted not emitted for a completed project")
	}
}

func TestLifecycleCompleted(t *testing.T) {
	missing := t.TempDir()
	if lifecycleCompleted(missing) {
		t.Error("lifecycleCompleted() = true for a directory with no status")
	}

	done := t.TempDir()
	if err := os.WriteFile(filepath.Join(done, "WAYFINDER-STATUS.md"), completedStatusBytes("done"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lifecycleCompleted(done) {
		t.Error("lifecycleCompleted() = false for a valid completed status")
	}
}

// completedStatusBytes returns a valid canonical status with every phase done.
func completedStatusBytes(projectName string) []byte {
	phases := []string{"CHARTER", "PROBLEM", "RESEARCH", "DESIGN", "SPEC", "PLAN", "SETUP", "BUILD", "RETRO"}
	var history strings.Builder
	for i, phase := range phases {
		fmt.Fprintf(&history, "  - {name: %s, status: completed, started_at: 2026-07-20T12:%02d:00Z, completed_at: 2026-07-20T12:%02d:30Z}\n", phase, i, i)
	}
	return []byte(fmt.Sprintf(`---
schema_version: "2.0"
project_name: %s
project_type: feature
risk_level: M
current_waypoint: RETRO
status: completed
created_at: 2026-07-20T12:00:00Z
updated_at: 2026-07-20T12:30:00Z
completion_date: 2026-07-20T12:30:00Z
waypoint_history:
%s---
`, projectName, history.String()))
}
