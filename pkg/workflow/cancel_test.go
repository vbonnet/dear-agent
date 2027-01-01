package workflow

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCancellationWins(t *testing.T) {
	s := openTestState(t)
	ctx := t.Context()
	if err := s.BeginRun(ctx, RunRecord{RunID: "q", WorkflowName: "q", State: RunStatePending, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := Cancel(ctx, s.DB(), "q", "stop", "operator"); err != nil {
		t.Fatal(err)
	}
	events, err := Logs(ctx, s.DB(), "q", LogsOptions{})
	if err != nil || len(events) != 1 || events[0].FromState != "pending" {
		t.Error(events, err)
	}
	r := NewRunner(nil)
	r.UseSQLiteState(s)
	r.Hooks = &Hooks{OnEnforce: func(ctx context.Context, p EnforcePayload) error {
		return Cancel(ctx, s.DB(), p.RunID, "stop", "operator")
	}}
	w := &Workflow{Name: "late", Nodes: []Node{{ID: "a", Kind: KindBash, Bash: &BashNode{Cmd: "printf done"}}}}
	report, err := r.Run(ctx, w, nil)
	if !errors.Is(err, context.Canceled) {
		t.Error("late completion", err)
	}
	st, err := Status(ctx, s.DB(), s.RunID())
	if err != nil || st.State != RunStateCancelled || st.Error != "stop" {
		t.Fatal(st, err)
	}
	if report == nil || len(report.Results) != 1 || report.Results[0].Output != "done" {
		t.Fatalf("expected a completed node despite cancellation, got %#v", report)
	}
	if node := requireNodeStatus(t, st, "a"); node.State != NodeStateSucceeded || node.Output != "done" {
		t.Fatalf("lost completed node after cancellation: %#v", node)
	}
	requireRunTerminalAudit(t, s, RunStateCancelled)
}
