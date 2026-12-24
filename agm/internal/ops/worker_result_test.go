package ops

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

func resultStore(t *testing.T, names ...string) *dolt.Adapter {
	t.Helper()
	store, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, name := range names {
		now := time.Now().UTC()
		if err := store.CreateSession(&manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion, SessionID: name + "-id", Name: name, Harness: "claude-code",
			CreatedAt: now, UpdatedAt: now,
			Context: manifest.Context{Project: t.TempDir()}, Tmux: manifest.Tmux{SessionName: name},
		}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	return store
}

func doneRequest(caller, summary string) *SubmitWorkerResultRequest {
	return &SubmitWorkerResultRequest{CallerSession: caller, Status: "done", Summary: summary}
}

func storedResult(t *testing.T, store dolt.Storage, id string) *manifest.WorkerResult {
	t.Helper()
	m, err := store.GetSession(id)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	return m.WorkerResult
}

func TestSubmitWorkerResult_RefusalsSayHowToFixIt(t *testing.T) {
	valid := func(change func(*SubmitWorkerResultRequest)) *SubmitWorkerResultRequest {
		req := doneRequest("worker-a", "Fixed it.")
		change(req)
		return req
	}
	tests := []struct {
		name, field, detail string
		req                 *SubmitWorkerResultRequest
	}{
		{"unknown status", "status", "done, done_with_concerns, failed", valid(func(r *SubmitWorkerResultRequest) { r.Status = "DONE" })},
		{"no summary", "summary", "required", valid(func(r *SubmitWorkerResultRequest) { r.Summary = "  " })},
		{"long summary", "summary", "over the limit of 2000", valid(func(r *SubmitWorkerResultRequest) { r.Summary = strings.Repeat("a", 2001) })},
		{"escape codes", "summary", "control characters", valid(func(r *SubmitWorkerResultRequest) { r.Summary = "\x1b[31mred" })},
		{"concerns missing", "concerns", "needs concerns", valid(func(r *SubmitWorkerResultRequest) { r.Status = "done_with_concerns" })},
		{"blocker missing", "blocker", "needs blocker", valid(func(r *SubmitWorkerResultRequest) { r.Status = "failed" })},
		{"done with a blocker", "status", "takes no concerns or blocker", valid(func(r *SubmitWorkerResultRequest) { r.Blocker = "stuck" })},
		{"done with a failed check", "status", `"lint" failed`, valid(func(r *SubmitWorkerResultRequest) {
			r.Evidence = []manifest.WorkerEvidence{{Check: "lint", Outcome: "failed"}}
		})},
		{"unknown outcome", "evidence[0].outcome", "passed, failed, skipped", valid(func(r *SubmitWorkerResultRequest) {
			r.Evidence = []manifest.WorkerEvidence{{Check: "lint", Outcome: "ok"}}
		})},
		{"unnamed check", "evidence[0].check", "Name the check", valid(func(r *SubmitWorkerResultRequest) {
			r.Evidence = []manifest.WorkerEvidence{{Outcome: "passed"}}
		})},
		{"PR number instead of URL", "pull_requests[0]", "full https URL", valid(func(r *SubmitWorkerResultRequest) { r.PullRequests = []string{"#12"} })},
		{"no session known", "session_id", "AGM_SESSION_NAME is not set", valid(func(r *SubmitWorkerResultRequest) { r.CallerSession = "" })},
		{"another session named", "session_id", "not the session you are running in (worker-a)", valid(func(r *SubmitWorkerResultRequest) { r.SessionID = "worker-b" })},
		{"unknown session named", "session_id", "not the session you are running in (worker-a)", valid(func(r *SubmitWorkerResultRequest) { r.SessionID = "nobody" })},
	}
	store := resultStore(t, "worker-a", "worker-b")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := SubmitWorkerResult(&OpContext{Storage: store}, tt.req)
			var opErr *OpError
			if !errors.As(err, &opErr) || opErr.Code != ErrCodeInvalidInput {
				t.Fatalf("error = %v, want invalid input", err)
			}
			if opErr.Parameters["field"] != tt.field || !strings.Contains(opErr.Detail, tt.detail) {
				t.Fatalf("field %q detail %q, want field %q containing %q", opErr.Parameters["field"], opErr.Detail, tt.field, tt.detail)
			}
		})
	}
	for _, id := range []string{"worker-a-id", "worker-b-id"} {
		if got := storedResult(t, store, id); got != nil {
			t.Fatalf("a refused submission was stored on %s: %+v", id, got)
		}
	}
}

func TestSubmitWorkerResult_ResolvesTheCallersSession(t *testing.T) {
	store := resultStore(t, "worker-a", "worker-b")
	ctx := &OpContext{Storage: store}

	own := doneRequest("worker-a", "from the environment")
	own.SessionID = "worker-a-id" // naming yourself is fine
	if _, err := SubmitWorkerResult(ctx, own); err != nil {
		t.Fatalf("own session: %v", err)
	}
	if got := storedResult(t, store, "worker-a-id"); got == nil || got.Summary != "from the environment" {
		t.Fatalf("worker-a result = %+v", got)
	}

	named := doneRequest("", "named explicitly")
	named.SessionID = "worker-b"
	if _, err := SubmitWorkerResult(ctx, named); err != nil {
		t.Fatalf("named session: %v", err)
	}
	if got := storedResult(t, store, "worker-b-id"); got == nil || got.Summary != "named explicitly" {
		t.Fatalf("worker-b result = %+v", got)
	}

	archived, err := store.GetSession("worker-b-id")
	if err != nil {
		t.Fatal(err)
	}
	archived.Lifecycle = manifest.LifecycleArchived
	if err := store.UpdateSession(archived); err != nil {
		t.Fatal(err)
	}
	_, err = SubmitWorkerResult(ctx, doneRequest("worker-b", "too late"))
	var opErr *OpError
	if !errors.As(err, &opErr) || opErr.Code != ErrCodeSessionNotFound {
		t.Fatalf("archived session error = %v, want not found", err)
	}
}

// erasingStore drops the first writes the way a concurrent whole-record writer
// does when it saves a copy loaded before the submission.
type erasingStore struct {
	*dolt.Adapter
	erase int
	calls int
}

func (s *erasingStore) RecordWorkerResult(ctx context.Context, id string, r *manifest.WorkerResult) error {
	s.calls++
	if s.calls <= s.erase {
		return nil
	}
	return s.Adapter.RecordWorkerResult(ctx, id, r)
}

func TestSubmitWorkerResult_WritesAgainWhenErased(t *testing.T) {
	store := &erasingStore{Adapter: resultStore(t, "worker-a"), erase: 1}
	if _, err := SubmitWorkerResult(&OpContext{Storage: store}, doneRequest("worker-a", "kept")); err != nil {
		t.Fatalf("SubmitWorkerResult: %v", err)
	}
	if got := storedResult(t, store, "worker-a-id"); got == nil || got.Summary != "kept" {
		t.Fatalf("result = %+v", got)
	}

	lost := &erasingStore{Adapter: resultStore(t, "worker-a"), erase: 100}
	if _, err := SubmitWorkerResult(&OpContext{Storage: lost}, doneRequest("worker-a", "lost")); err == nil {
		t.Fatal("reported success for a result that was never stored")
	}
}

// TestCompletionWatcher_TiesResultsToTheirOwnCompletion walks one session
// through two tasks and an exit on a real store. The second task submits
// nothing, so its completion must fall back to the terminal tail.
func TestCompletionWatcher_TiesResultsToTheirOwnCompletion(t *testing.T) {
	store := resultStore(t, "worker-a")
	tmux := session.NewMockTmux()
	tmux.Sessions["worker-a"] = true
	tmux.InputReadiness = session.InputReadiness{Ready: true, State: "YES"}
	tmux.PaneContents = map[string]string{"worker-a": "ready"}
	ctx := &OpContext{Storage: store, Tmux: tmux}
	watcher := NewCompletionWatcher(ctx)

	finish := func(pane string) CompletionEvent {
		t.Helper()
		tmux.PaneContents["worker-a"] = pane
		for range 4 {
			if events := scanOnce(t, watcher); len(events) == 1 {
				return events[0]
			}
		}
		t.Fatal("no completion observed")
		return CompletionEvent{}
	}
	outputState := func() manifest.WorkerResultState {
		t.Helper()
		out, err := GetSessionOutput(ctx, &GetSessionOutputRequest{Identifier: "worker-a"})
		if err != nil {
			t.Fatalf("GetSessionOutput: %v", err)
		}
		return out.ResultState
	}

	scanOnce(t, watcher)
	// Submitted before any scan notices the session is busy.
	if _, err := SubmitWorkerResult(ctx, doneRequest("worker-a", "first task")); err != nil {
		t.Fatal(err)
	}
	if got := outputState(); got != manifest.WorkerResultSubmitted {
		t.Fatalf("state before completion = %q", got)
	}
	first := finish("first task tail")
	if first.Result == nil || first.Result.Summary != "first task" {
		t.Fatalf("first completion result = %+v", first.Result)
	}
	if got := outputState(); got != manifest.WorkerResultCurrent {
		t.Fatalf("state after completion = %q", got)
	}

	tmux.PaneContents["worker-a"] = "working on the second task"
	scanOnce(t, watcher)
	if got := outputState(); got != manifest.WorkerResultSuperseded {
		t.Fatalf("state while on later work = %q", got)
	}
	if second := finish("second task tail"); second.Result != nil || second.Output != "second task tail" {
		t.Fatalf("second completion carried the first task's result: %+v", second)
	}

	tmux.PaneContents["worker-a"] = "working on the third task"
	scanOnce(t, watcher)
	if _, err := SubmitWorkerResult(ctx, doneRequest("worker-a", "third task")); err != nil {
		t.Fatal(err)
	}
	if third := finish("third task tail"); third.Result == nil || third.Result.Summary != "third task" {
		t.Fatalf("third completion result = %+v", third.Result)
	}

	delete(tmux.Sessions, "worker-a")
	events := scanOnce(t, watcher)
	if len(events) != 1 || events[0].TransitionType != "exited" || events[0].Result == nil || events[0].Result.Summary != "third task" {
		t.Fatalf("exit events = %+v", events)
	}
	if got := outputState(); got != manifest.WorkerResultCurrent {
		t.Fatalf("state after exit = %q", got)
	}
}

// A short task can submit and exit without its pane changing between two scans.
func TestCompletionWatcher_ExitClaimsAResultFromUnseenWork(t *testing.T) {
	for _, submittedBeforeWatching := range []bool{false, true} {
		store := resultStore(t, "worker-a")
		tmux := session.NewMockTmux()
		tmux.Sessions["worker-a"] = true
		tmux.PaneContents = map[string]string{"worker-a": "same text throughout"}
		ctx := &OpContext{Storage: store, Tmux: tmux}
		watcher := NewCompletionWatcher(ctx)
		submit := func() {
			t.Helper()
			if _, err := SubmitWorkerResult(ctx, doneRequest("worker-a", "quick task")); err != nil {
				t.Fatal(err)
			}
		}

		if submittedBeforeWatching {
			submit()
		}
		scanOnce(t, watcher)
		if !submittedBeforeWatching {
			submit()
		}
		scanOnce(t, watcher)
		delete(tmux.Sessions, "worker-a")
		events := scanOnce(t, watcher)
		if len(events) != 1 || (events[0].Result == nil) != submittedBeforeWatching {
			t.Fatalf("submitted before watching = %v, exit events = %+v", submittedBeforeWatching, events)
		}
	}
}

func TestGetSessionOutput_ReturnsAResultWithoutTerminalOutput(t *testing.T) {
	store := resultStore(t, "worker-a")
	ctx := &OpContext{Storage: store, Tmux: session.NewMockTmux()}
	if _, err := SubmitWorkerResult(ctx, doneRequest("worker-a", "only a result")); err != nil {
		t.Fatal(err)
	}
	out, err := GetSessionOutput(ctx, &GetSessionOutputRequest{Identifier: "worker-a"})
	if err != nil {
		t.Fatalf("GetSessionOutput: %v", err)
	}
	if out.Source != "none" || out.Output != "" || out.Result == nil || out.Result.Summary != "only a result" {
		t.Fatalf("output = %+v", out)
	}

	detail, err := GetSession(ctx, &GetSessionRequest{Identifier: "worker-a"})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if detail.Session.ResultSubmittedAt == "" {
		t.Fatal("metadata does not say a result was submitted")
	}
}
