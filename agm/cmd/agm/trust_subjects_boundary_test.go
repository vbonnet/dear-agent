package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// These tests run the trust commands end to end, from the handler to the
// JSONL log and back, for the boundaries the unit tests reach only in parts.

// useJSONOutput selects JSON output for the test and restores the format.
func useJSONOutput(t *testing.T) {
	t.Helper()
	prev := outputFormat
	t.Cleanup(func() { outputFormat = prev })
	outputFormat = "json"
}

// privateStatusLines points the statusline reader at a directory of the
// test's own and returns it.
func privateStatusLines(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(session.UseStatusLineDir(dir))
	return dir
}

// sessionStore opens a private SQLite session store, makes the CLI use it,
// and saves the given sessions in it.
func sessionStore(t *testing.T, sessions ...*manifest.Manifest) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agm.db")
	t.Setenv("AGM_DB_PATH", dbPath)
	adapter, err := dolt.NewSQLiteAdapter(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	defer func() { _ = adapter.Close() }()
	for _, m := range sessions {
		if err := adapter.CreateSession(m); err != nil {
			t.Fatalf("CreateSession(%s): %v", m.Name, err)
		}
	}
}

func boundaryManifest(id, name, harness, model, uuid string) *manifest.Manifest {
	now := time.Now()
	return &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     id,
		Name:          name,
		Harness:       harness,
		Model:         model,
		CreatedAt:     now,
		UpdatedAt:     now,
		Claude:        manifest.Claude{UUID: uuid},
		Tmux:          manifest.Tmux{SessionName: name},
	}
}

func recordThroughCLI(t *testing.T, sessionName string) (ops.TrustRecordResult, string) {
	t.Helper()
	prevType, prevDetail := trustEventType, trustEventDetail
	t.Cleanup(func() { trustEventType, trustEventDetail = prevType, prevDetail })
	trustEventType, trustEventDetail = string(ops.TrustEventSuccess), ""
	useJSONOutput(t)
	var err error
	var out string
	stderr := captureStderrTrust(t, func() {
		out = captureStdout(t, func() { err = runTrustRecord(nil, []string{sessionName}) })
	})
	if err != nil {
		t.Fatalf("runTrustRecord: %v\nstderr: %s", err, stderr)
	}
	var res ops.TrustRecordResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	return res, stderr
}

// TestTrustSubjectsCommand_EmptyEntriesAreAnArray: with no trust logs, and
// with an empty log directory, JSON readers get "entries": [] and not null.
func TestTrustSubjectsCommand_EmptyEntriesAreAnArray(t *testing.T) {
	for _, tc := range []struct{ name, by string }{{"default grouping", ""}, {"by model", "model"}} {
		for _, emptyDir := range []bool{false, true} {
			name := tc.name + ", no log directory"
			if emptyDir {
				name = tc.name + ", empty log directory"
			}
			t.Run(name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				if emptyDir {
					if err := os.MkdirAll(filepath.Join(home, ".agm", "trust"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				prevBy := trustSubjectBy
				t.Cleanup(func() { trustSubjectBy = prevBy })
				trustSubjectBy = tc.by
				useJSONOutput(t)
				var err error
				out := captureStdout(t, func() { err = runTrustSubjects(nil, nil) })
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(out), &fields); err != nil {
					t.Fatalf("decoding %q: %v", out, err)
				}
				if got := strings.TrimSpace(string(fields["entries"])); got != "[]" {
					t.Errorf("entries = %s (empty dir %v), want []", got, emptyDir)
				}
			})
		}
	}
}

// TestTrustSubjectsCommand_AllEventsOutsideTheWindow: when --since filters
// out every event, JSON readers still get "entries": [], not null.
func TestTrustSubjectsCommand_AllEventsOutsideTheWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".agm", "trust")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	log := `{"timestamp":"` + stale + `","event_type":"success","session_name":"old","harness":"claude-code","model":"m"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "old.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	prevBy, prevSince := trustSubjectBy, trustSubjectSince
	t.Cleanup(func() { trustSubjectBy, trustSubjectSince = prevBy, prevSince })
	trustSubjectBy, trustSubjectSince = "", time.Hour
	useJSONOutput(t)
	var err error
	out := captureStdout(t, func() { err = runTrustSubjects(nil, nil) })
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &fields); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	if got := strings.TrimSpace(string(fields["entries"])); got != "[]" {
		t.Errorf("entries = %s with every event outside the window, want []", got)
	}
}

// TestTrustSubjectsCommand_InvalidGroupingIsAnInputError: an unknown --by
// value is refused as invalid input, not answered with an empty report.
func TestTrustSubjectsCommand_InvalidGroupingIsAnInputError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prevBy := trustSubjectBy
	t.Cleanup(func() { trustSubjectBy = prevBy })
	trustSubjectBy = "bogus"
	useJSONOutput(t)
	var err error
	stderr := captureStderrTrust(t, func() {
		captureStdout(t, func() { err = runTrustSubjects(nil, nil) })
	})
	var exit *exitError
	if !errors.As(err, &exit) || exit.msg != ops.ErrCodeInvalidInput {
		t.Fatalf("err = %v, want an exit error carrying %s", err, ops.ErrCodeInvalidInput)
	}
	if !strings.Contains(stderr, ops.ErrCodeInvalidInput) || !strings.Contains(stderr, "must be one of") {
		t.Errorf("stderr %q does not carry the structured input error", stderr)
	}
}

// TestCLITrustRecord_UnavailableStorage: when the session store cannot be
// opened, the event is still recorded, as no_storage, with one warning.
func TestCLITrustRecord_UnavailableStorage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGM_DB_PATH", filepath.Join(blocker, "agm.db"))

	res, stderr := recordThroughCLI(t, "offline-worker")
	if res.Attribution != ops.TrustAttributionNoStorage || res.Event.Harness != "" {
		t.Errorf("result = %+v, want no_storage with no subject", res)
	}
	if n := strings.Count(stderr, "Warning:"); n != 1 || !strings.Contains(stderr, "session storage unavailable") {
		t.Errorf("stderr has %d warnings, want the one storage warning:\n%s", n, stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".agm", "trust", "offline-worker.jsonl")); err != nil {
		t.Errorf("event not recorded: %v", err)
	}

	// A refused event writes nothing, so it must not be reported as recorded.
	prevType := trustEventType
	t.Cleanup(func() { trustEventType = prevType })
	trustEventType = "not_an_event"
	var recErr error
	stderr = captureStderrTrust(t, func() {
		captureStdout(t, func() { recErr = runTrustRecord(nil, []string{"refused-worker"}) })
	})
	if recErr == nil {
		t.Fatal("an invalid event type was accepted")
	}
	if strings.Contains(stderr, "storage unavailable") {
		t.Errorf("refused event still warned that it was being recorded:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".agm", "trust", "refused-worker.jsonl")); !os.IsNotExist(err) {
		t.Errorf("refused event left a log: %v", err)
	}
}

// TestCLITrustRecord_EmptyReportedIDFallsBack: a statusline that reports no
// model ID is not a model; the requested model is recorded instead.
func TestCLITrustRecord_EmptyReportedIDFallsBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := privateStatusLines(t)
	if err := os.WriteFile(filepath.Join(dir, "blank-uuid.json"), []byte(`{"model":{"id":""}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionStore(t, boundaryManifest("blank-id", "blank-worker", "claude-code", "unlisted-model", "blank-uuid"))
	res, _ := recordThroughCLI(t, "blank-worker")
	if res.Attribution != ops.TrustAttributionResolved || res.Event.Model != "unlisted-model" {
		t.Errorf("result = %+v, want resolved with the requested model", res)
	}
}

// TestCLITrustRecord_MalformedStatusline: an unreadable statusline keeps the
// harness and session ID on the persisted event, drops the model, and warns.
func TestCLITrustRecord_MalformedStatusline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := privateStatusLines(t)
	if err := os.WriteFile(filepath.Join(dir, "bad-uuid.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionStore(t, boundaryManifest("bad-id", "bad-status", "claude-code", "opus", "bad-uuid"))

	res, stderr := recordThroughCLI(t, "bad-status")
	if res.Attribution != ops.TrustAttributionModelUnverified {
		t.Errorf("attribution = %q, want model_unverified", res.Attribution)
	}
	if !strings.Contains(stderr, "could not read the reported model") {
		t.Errorf("no warning about the statusline:\n%s", stderr)
	}
	data, err := os.ReadFile(filepath.Join(home, ".agm", "trust", "bad-status.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var ev ops.TrustEvent
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Harness != "claude-code" || ev.SessionID != "bad-id" || ev.Model != "" {
		t.Errorf("persisted %+v, want harness and session ID kept and no model", ev)
	}
}

// TestCLITrustRecord_AliasPoolsWithFullName: a statusline that reports no
// model ID falls back to the requested model, so a session that asked for
// the alias and one that asked for the full name count as one model.
func TestCLITrustRecord_AliasPoolsWithFullName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := privateStatusLines(t)
	if err := os.WriteFile(filepath.Join(dir, "empty-uuid.json"), []byte(`{"model":{"id":""}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	full := agent.ResolveModelFullName("claude-code", "opus")
	if full == "opus" || full == "" {
		t.Fatalf("claude-code no longer resolves the opus alias (%q); pick an alias it does resolve", full)
	}
	sessionStore(t,
		boundaryManifest("alias-id", "alias-worker", "claude-code", "opus", "empty-uuid"),
		boundaryManifest("full-id", "full-worker", "claude-code", full, ""),
	)
	recordThroughCLI(t, "alias-worker")
	recordThroughCLI(t, "full-worker")

	res, err := ops.TrustBySubject(nil, &ops.TrustBySubjectRequest{By: ops.TrustGroupModel})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 || res.Entries[0].Subject != full || res.Entries[0].Sessions != 2 {
		t.Errorf("entries = %+v, want one %s entry with two sessions", res.Entries, full)
	}
}
