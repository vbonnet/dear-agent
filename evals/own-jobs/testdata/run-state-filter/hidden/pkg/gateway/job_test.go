package gateway_test

import (
	"context"
	"slices"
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
	for name, tt := range map[string]struct {
		args map[string]any
		want []string
	}{
		"no arguments": {nil, []string{"run-a", "run-b"}},
		"empty state":  {map[string]any{"state": ""}, []string{"run-a", "run-b"}},
		"failed":       {map[string]any{"state": "failed"}, []string{"run-b"}},
	} {
		response := listRuns(t, tt.args)
		if response.Err != nil {
			t.Fatalf("%s: %+v", name, response.Err)
		}
		var ids []string
		runs, _ := response.Body["runs"].([]workflow.RunSummary)
		for _, run := range runs {
			ids = append(ids, run.RunID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, tt.want) {
			t.Errorf("%s: runs = %v, want %v", name, ids, tt.want)
		}
	}
}
