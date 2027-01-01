package workflow_test

import (
	"context"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/workflow"
)

func TestJobListRejectsUnknownState(t *testing.T) {
	for _, state := range []workflow.RunState{"typo", "Running", " running"} {
		if runs, err := workflow.List(context.Background(), jobRuns(t).DB(), workflow.ListOptions{State: state}); err == nil {
			t.Errorf("state %q: %d runs and no error", state, len(runs))
		}
	}
}

func TestJobListStillFilters(t *testing.T) {
	for state, want := range map[workflow.RunState]int{"": 2, workflow.RunStateRunning: 1, workflow.RunStateCancelled: 0} {
		if runs, err := workflow.List(context.Background(), jobRuns(t).DB(), workflow.ListOptions{State: state}); err != nil || len(runs) != want {
			t.Errorf("state %q: %d runs, %v; want %d", state, len(runs), err, want)
		}
	}
}
