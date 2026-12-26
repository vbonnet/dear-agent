package ops

import (
	"context"
	"errors"
	"os"
	"os/exec"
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

	// A caller that AGM has no record of is not free to be someone else.
	stranger := doneRequest("gone", "not worker-b's")
	stranger.SessionID = "worker-b"
	var opErr *OpError
	if _, err := SubmitWorkerResult(ctx, stranger); !errors.As(err, &opErr) || opErr.Code != ErrCodeSessionNotFound {
		t.Fatalf("unknown caller naming worker-b: %v, want session not found", err)
	}
	if got := storedResult(t, store, "worker-b-id"); got != nil {
		t.Fatalf("an unknown caller wrote worker-b's result: %+v", got)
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
	if !errors.As(err, &opErr) || opErr.Code != ErrCodeSessionNotFound {
		t.Fatalf("archived session error = %v, want not found", err)
	}
}

// A session renamed to worker-b keeps AGM_SESSION_NAME=worker-a in its
// processes, and a new session may take the old name.
func TestCallerSession_FollowsARename(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	dir, err := os.MkdirTemp("/tmp", "agm-caller-") //nolint:usetesting // t.TempDir paths exceed the tmux socket limit on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "agm.sock")
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-S", socket}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	pane := tmux("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "worker-a", "sleep 60")
	t.Cleanup(func() { tmux("kill-server") })
	tmux("rename-session", "-t", "worker-a", "worker-b")
	tmux("new-session", "-d", "-s", "worker-a", "sleep 60")

	t.Setenv("AGM_TMUX_SOCKET", socket)
	t.Setenv("AGM_SESSION_NAME", "worker-a")
	for _, tt := range []struct{ name, server, pane, want string }{
		{"in a pane of AGM's server", socket + ",1,0", pane, "worker-b"},
		{"in a pane of another server", "/tmp/other.sock,1,0", pane, "worker-a"},
		{"pane unknown", socket + ",1,0", "", "worker-a"},
		{"no tmux", "", "", "worker-a"},
	} {
		t.Setenv("TMUX", tt.server)
		t.Setenv("TMUX_PANE", tt.pane)
		if got, err := CallerSession(); err != nil || got != tt.want {
			t.Errorf("%s: caller = %q, %v, want %q", tt.name, got, err, tt.want)
		}
	}
}

// Falling back to AGM_SESSION_NAME here could hand the result to another
// session that took the caller's old name.
func TestCallerSession_RefusesWhenTmuxDoesNotAnswer(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "gone.sock")
	t.Setenv("AGM_TMUX_SOCKET", socket)
	t.Setenv("AGM_SESSION_NAME", "worker-a")
	t.Setenv("TMUX", socket+",1,0")
	t.Setenv("TMUX_PANE", "%0")
	got, err := CallerSession()
	var opErr *OpError
	if got != "" || !errors.As(err, &opErr) || opErr.Status != 503 || opErr.Unwrap() == nil {
		t.Fatalf("caller = %q, %v, want no name and a temporary failure that keeps its cause", got, err)
	}
}

// unreliableStore loses the next writes. A dropped result is what a concurrent
// whole-record writer causes when it saves a copy loaded before the submission;
// a failed update is a storage outage.
type unreliableStore struct {
	*dolt.Adapter
	dropResults, failUpdates int
}

func (s *unreliableStore) RecordWorkerResult(ctx context.Context, id string, r *manifest.WorkerResult) error {
	if s.dropResults > 0 {
		s.dropResults--
		return nil
	}
	return s.Adapter.RecordWorkerResult(ctx, id, r)
}

func (s *unreliableStore) UpdateSession(m *manifest.Manifest) error {
	if s.failUpdates > 0 {
		s.failUpdates--
		return errors.New("storage unavailable")
	}
	return s.Adapter.UpdateSession(m)
}

func TestSubmitWorkerResult_WritesAgainWhenErased(t *testing.T) {
	store := &unreliableStore{Adapter: resultStore(t, "worker-a"), dropResults: 1}
	if _, err := SubmitWorkerResult(&OpContext{Storage: store}, doneRequest("worker-a", "kept")); err != nil {
		t.Fatalf("SubmitWorkerResult: %v", err)
	}
	if got := storedResult(t, store, "worker-a-id"); got == nil || got.Summary != "kept" {
		t.Fatalf("result = %+v", got)
	}

	lost := &unreliableStore{Adapter: resultStore(t, "worker-a"), dropResults: 100}
	if _, err := SubmitWorkerResult(&OpContext{Storage: lost}, doneRequest("worker-a", "lost")); err == nil {
		t.Fatal("reported success for a result that was never stored")
	}
}

// resultRun drives one worker session on a real store with a fake pane.
type resultRun struct {
	t       *testing.T
	store   *unreliableStore
	tmux    *session.MockTmux
	ctx     *OpContext
	watcher *CompletionWatcher
}

func newResultRun(t *testing.T) *resultRun {
	t.Helper()
	r := &resultRun{t: t, store: &unreliableStore{Adapter: resultStore(t, "worker-a")}, tmux: session.NewMockTmux()}
	r.tmux.Sessions["worker-a"] = true
	r.tmux.InputReadiness = session.InputReadiness{Ready: true, State: "YES"}
	r.ctx = &OpContext{Storage: r.store, Tmux: r.tmux}
	r.restartWatcher()
	r.pane("ready")
	return r
}

func (r *resultRun) restartWatcher() { r.watcher = NewCompletionWatcher(r.ctx) }

func (r *resultRun) pane(text string) {
	r.t.Helper()
	r.tmux.PaneContents = map[string]string{"worker-a": text}
	if events := scanOnce(r.t, r.watcher); len(events) != 0 {
		r.t.Fatalf("pane %q completed at once: %+v", text, events)
	}
}

func (r *resultRun) submit(summary string) {
	r.t.Helper()
	if _, err := SubmitWorkerResult(r.ctx, doneRequest("worker-a", summary)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *resultRun) hook(state string) {
	r.t.Helper()
	if err := session.UpdateSessionState("", state, "hook", "worker-a-id", r.store.Adapter); err != nil {
		r.t.Fatal(err)
	}
}

func (r *resultRun) finish(text string) CompletionEvent {
	r.t.Helper()
	r.pane(text)
	for range 3 {
		if events := scanOnce(r.t, r.watcher); len(events) == 1 {
			return events[0]
		}
	}
	r.t.Fatalf("no completion after pane %q", text)
	return CompletionEvent{}
}

func (r *resultRun) exit() CompletionEvent {
	r.t.Helper()
	delete(r.tmux.Sessions, "worker-a")
	events := scanOnce(r.t, r.watcher)
	if len(events) != 1 || events[0].TransitionType != "exited" {
		r.t.Fatalf("exit events = %+v", events)
	}
	return events[0]
}

func (r *resultRun) wantResult(event CompletionEvent, summary string) {
	r.t.Helper()
	if event.Result == nil || event.Result.Summary != summary {
		r.t.Fatalf("%s completion result = %+v, want %q", event.TransitionType, event.Result, summary)
	}
}

func (r *resultRun) wantState(want manifest.WorkerResultState) {
	r.t.Helper()
	out, err := GetSessionOutput(r.ctx, &GetSessionOutputRequest{Identifier: "worker-a"})
	if err != nil {
		r.t.Fatalf("GetSessionOutput: %v", err)
	}
	if out.ResultState != want {
		r.t.Fatalf("result state = %q, want %q", out.ResultState, want)
	}
}

// TestCompletionWatcher_TiesResultsToTheirOwnCompletion walks one session
// through three tasks and an exit. The second task submits nothing, so its
// completion must fall back to the terminal tail.
func TestCompletionWatcher_TiesResultsToTheirOwnCompletion(t *testing.T) {
	r := newResultRun(t)
	r.submit("first task")
	r.wantState(manifest.WorkerResultSubmitted)
	r.wantResult(r.finish("first task tail"), "first task")
	r.wantState(manifest.WorkerResultCurrent)

	r.pane("working on the second task")
	if second := r.finish("second task tail"); second.Result != nil || second.Output != "second task tail" {
		t.Fatalf("second completion carried the first task's result: %+v", second)
	}
	r.wantState(manifest.WorkerResultSuperseded)

	r.pane("working on the third task")
	r.submit("third task")
	r.wantResult(r.finish("third task tail"), "third task")
	r.wantResult(r.exit(), "third task")
	r.wantState(manifest.WorkerResultCurrent)
}

// The record doesn't show that a result went out when the completion that
// carried it was never written down.
func TestCompletionWatcher_NeverHandsOutAResultTwice(t *testing.T) {
	r := newResultRun(t)
	r.submit("first task")
	r.store.failUpdates = 1
	r.wantResult(r.finish("first task tail"), "first task")
	r.wantState(manifest.WorkerResultSubmitted) // nothing on record says otherwise

	for _, tail := range []string{"second task tail", "third task tail"} {
		r.store.failUpdates = 0
		r.pane("working towards the " + tail)
		r.store.failUpdates = 1
		if event := r.finish(tail); event.Result != nil || event.Output != tail {
			t.Fatalf("%s: carried the first task's result: %+v", tail, event)
		}
	}
	scanOnce(t, r.watcher) // the write is repeated and lands
	r.wantState(manifest.WorkerResultSuperseded)
}

// None of these is later work, so none may cost a completion its result.
func TestCompletionWatcher_KeepsAResultUntilLaterWorkCompletes(t *testing.T) {
	tests := []struct {
		name string
		run  func(r *resultRun) CompletionEvent
	}{
		{"done state recorded before the pane change is seen", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			r.hook(manifest.StateDone)
			return r.finish("task tail")
		}},
		{"stop hook sends the worker back to the same task", func(r *resultRun) CompletionEvent {
			r.pane("working")
			r.submit("the task")
			r.hook(manifest.StateReady)
			r.hook("THINKING")
			return r.finish("task tail")
		}},
		{"watcher started after the submission", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			r.restartWatcher()
			r.pane("still working")
			return r.finish("task tail")
		}},
		{"exit seen by a watcher started after the submission", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			r.restartWatcher()
			r.pane("ready")
			return r.exit()
		}},
		{"exit without any visible activity", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			return r.exit()
		}},
		{"pane repainted after the completion", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			event := r.finish("task tail")
			r.pane("task tail, repainted")
			r.wantState(manifest.WorkerResultCurrent)
			return event
		}},
		{"pane back to the same text after an overlay", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			r.finish("task tail")
			r.pane("an overlay")
			return r.finish("task tail")
		}},
		{"first durable write failed", func(r *resultRun) CompletionEvent {
			r.submit("the task")
			r.store.failUpdates = 1
			event := r.finish("task tail")
			scanOnce(r.t, r.watcher) // the retry
			return event
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newResultRun(t)
			r.wantResult(tt.run(r), "the task")
			r.wantState(manifest.WorkerResultCurrent)
		})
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
