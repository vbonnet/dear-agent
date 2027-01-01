package workflow_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/workflow"
)

// jobRuns opens a database with one running and one failed run.
func jobRuns(t *testing.T) *workflow.SQLiteState {
	t.Helper()
	state, err := workflow.OpenSQLiteState(filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	for id, runState := range map[string]workflow.RunState{"run-a": workflow.RunStateRunning, "run-b": workflow.RunStateFailed} {
		record := workflow.RunRecord{RunID: id, WorkflowName: "demo", State: runState, InputsJSON: "{}", StartedAt: time.Now().UTC(), Trigger: "test"}
		if err := state.BeginRun(context.Background(), record); err != nil {
			t.Fatal(err)
		}
	}
	return state
}
