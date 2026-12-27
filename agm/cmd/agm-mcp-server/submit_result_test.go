package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// TestSubmitResultReachesTheCoordinator runs the whole path through a real MCP
// client and a real SQL store: a worker submits, the completion watcher sees it
// finish, and a coordinator reads the fields back.
func TestSubmitResultReachesTheCoordinator(t *testing.T) {
	store, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, name := range []string{"worker-a", "worker-b"} {
		if err := store.CreateSession(&manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion, SessionID: name + "-id", Name: name, Harness: "claude-code",
			CreatedAt: now, UpdatedAt: now,
			Context: manifest.Context{Project: t.TempDir()}, Tmux: manifest.Tmux{SessionName: name},
		}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	tmux := session.NewMockTmux()
	tmux.Sessions["worker-a"] = true
	tmux.InputReadiness = session.InputReadiness{Ready: true, State: "YES"}
	tmux.PaneContents = map[string]string{"worker-a": "ready"}
	newOpContext := func() (*ops.OpContext, func(), error) {
		return &ops.OpContext{Storage: store, Tmux: tmux}, func() {}, nil
	}
	cli := newTestMCPClient(t, func(server *mcp.Server, _ *Config) {
		addSubmitResultToolWithFactory(server, newOpContext)
		addGetSessionOutputToolWithDependencies(server, newOpContext, ops.GetSessionOutput)
		addGetSessionMetadataToolWithDependencies(server, newOpContext, ops.GetSession)
	})
	call := func(tool string, args map[string]any) string {
		t.Helper()
		res, err := cli.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool(%s): %v", tool, err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if res.IsError {
			t.Fatalf("CallTool(%s) failed: %s", tool, text)
		}
		return text
	}
	output := func() (got ops.GetSessionOutputResult) {
		t.Helper()
		if err := json.Unmarshal([]byte(call("agm_get_session_output", map[string]any{"identifier": "worker-a"})), &got); err != nil {
			t.Fatalf("decode output: %v", err)
		}
		return got
	}

	watcher := ops.NewCompletionWatcher(&ops.OpContext{Storage: store, Tmux: tmux})
	scan := func() []ops.CompletionEvent {
		t.Helper()
		events, err := watcher.Scan(context.Background())
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		return events
	}
	scan()

	t.Setenv("TMUX", "") // this test may itself run inside an AGM pane
	t.Setenv("AGM_SESSION_NAME", "worker-a")
	call("agm_submit_result", map[string]any{
		"status": "done_with_concerns", "summary": "Bounded the retry loop.", "concerns": "The limit is a guess.",
		"pull_requests": []string{"https://github.com/owner/repo/pull/12"},
		"evidence":      []map[string]any{{"check": "unit tests", "command": "go test ./...", "outcome": "passed"}},
	})
	if got := output(); got.ResultState != manifest.WorkerResultSubmitted {
		t.Fatalf("state before completion = %q", got.ResultState)
	}

	tmux.PaneContents["worker-a"] = "all done"
	var events []ops.CompletionEvent
	for i := 0; i < 5 && len(events) == 0; i++ {
		events = scan()
	}
	if len(events) != 1 || events[0].Result == nil {
		t.Fatalf("completion events = %+v", events)
	}

	got := output()
	if got.ResultState != manifest.WorkerResultCurrent || got.Output != "all done" || got.Result == nil ||
		got.Result.Status != manifest.WorkerResultDoneWithConcerns || got.Result.Concerns != "The limit is a guess." ||
		len(got.Result.PullRequests) != 1 || len(got.Result.Evidence) != 1 || got.Result.Evidence[0].Outcome != "passed" {
		t.Fatalf("output after completion = %+v, result = %+v", got, got.Result)
	}

	metadata := call("agm_get_session_metadata", map[string]any{"identifier": "worker-a"})
	if !strings.Contains(metadata, "result_submitted_at") || strings.Contains(metadata, "retry loop") {
		t.Fatalf("metadata must say when, not what: %s", metadata)
	}

	refused := callToolExpectError(t, cli, "agm_submit_result", map[string]any{
		"status": "done", "summary": "Not mine.", "session_id": "worker-b",
	})
	if text := refused.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "worker-b") {
		t.Fatalf("refusal does not name the session: %s", text)
	}
	if other, err := store.GetSession("worker-b-id"); err != nil || other.WorkerResult != nil {
		t.Fatalf("another session's result = %+v, err = %v", other, err)
	}
}
