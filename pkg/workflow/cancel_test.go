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
	w := &Workflow{Name: "late", Nodes: []Node{{ID: "a", Kind: KindBash, Bash: &BashNode{Cmd: "true"}}}}
	if _, err := r.Run(ctx, w, nil); !errors.Is(err, context.Canceled) {
		t.Error("late completion", err)
	}
	st, err := Status(ctx, s.DB(), s.RunID())
	if err != nil || st.State != RunStateCancelled || st.Error != "stop" {
		t.Error(st, err)
	}
	events, err = Logs(ctx, s.DB(), s.RunID(), LogsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.NodeID == "" && ev.ToState == "succeeded" {
			t.Error(ev)
		}
	}
}
