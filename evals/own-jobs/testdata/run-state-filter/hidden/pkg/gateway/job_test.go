package gateway_test

import (
	"context"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/gateway"
	"github.com/vbonnet/dear-agent/pkg/workflow"
)

func listRuns(t *testing.T, args map[string]any) gateway.Response {
	t.Helper()
	server := gateway.New(gateway.WorkflowHandlers(jobRuns(t).DB(), nil))
	return server.Dispatch(context.Background(), gateway.Command{Type: gateway.CmdList, Args: args})
}

func TestJobGatewayRejectsUnknownState(t *testing.T) {
	if response := listRuns(t, map[string]any{"state": "typo"}); response.Err == nil || response.Err.Code != gateway.CodeInvalidArgs {
		t.Errorf("error = %+v, want CodeInvalidArgs", response.Err)
	}
}

func TestJobGatewayRejectsAStateThatIsNotText(t *testing.T) {
	for _, value := range []any{123, true, []any{"running"}} {
		if response := listRuns(t, map[string]any{"state": value}); response.Err == nil || response.Err.Code != gateway.CodeInvalidArgs {
			t.Errorf("state %v: error = %+v, want CodeInvalidArgs", value, response.Err)
		}
	}
}

func TestJobGatewayStillLists(t *testing.T) {
	for state, want := range map[string]int{"": 2, "failed": 1} {
		response := listRuns(t, map[string]any{"state": state})
		if response.Err != nil {
			t.Fatalf("state %q: %+v", state, response.Err)
		}
		if runs, _ := response.Body["runs"].([]workflow.RunSummary); len(runs) != want {
			t.Errorf("state %q: %d runs, want %d", state, len(runs), want)
		}
	}
	if response := listRuns(t, nil); response.Err != nil {
		t.Errorf("no arguments: %+v", response.Err)
	}
}
