package ops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// privateStatusLineDir points session.ReadStatusLineFile at a directory of
// this test's own, so no fixture touches the shared statusline directory that
// live sessions and other checkouts use.
func privateStatusLineDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(session.UseStatusLineDir(dir))
	return dir
}

// writeStatusLine writes a statusline file into the test's private directory
// and returns the session UUID that reads it.
func writeStatusLine(t *testing.T, content string) string {
	t.Helper()
	const uuid = "trust-test-session"
	if err := os.WriteFile(filepath.Join(privateStatusLineDir(t), uuid+".json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return uuid
}

// TestTrustSubjectFromManifest reads real statusline files through the same
// reader the status line collector uses.
func TestTrustSubjectFromManifest(t *testing.T) {
	if got, err := trustSubjectFromManifest(nil); err != nil || got != (TrustSubject{}) {
		t.Errorf("nil manifest = %+v, %v", got, err)
	}
	if got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "gpt-x"}); err != nil || got != (TrustSubject{Harness: "codex-cli", Model: "gpt-x"}) {
		t.Errorf("requested model = %+v, %v", got, err)
	}
	t.Run("an alias pools with its full ID", func(t *testing.T) {
		privateStatusLineDir(t)
		alias, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "5.5"})
		if err != nil {
			t.Fatal(err)
		}
		full, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "gpt-5.5"})
		if err != nil {
			t.Fatal(err)
		}
		if alias != full || alias.Model != agent.ResolveModelFullName("codex-cli", "5.5") {
			t.Errorf("alias %+v and full ID %+v should be one subject", alias, full)
		}
	})
	t.Run("reported model wins", func(t *testing.T) {
		uuid := writeStatusLine(t, `{"model":{"id":"reported-id","display_name":"Reported"}}`)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err != nil || got.Model != "reported-id" {
			t.Errorf("got %+v, %v; want reported-id", got, err)
		}
	})
	t.Run("no statusline file is the normal fallback", func(t *testing.T) {
		privateStatusLineDir(t)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: "trust-test-no-such-file"}})
		if err != nil || got.Model != "requested" {
			t.Errorf("got %+v, %v; want requested and no error", got, err)
		}
	})
	t.Run("a statusline path that cannot be read is an error", func(t *testing.T) {
		const uuid = "trust-test-session"
		// A directory where the file should be: present, but not readable as one.
		if err := os.Mkdir(filepath.Join(privateStatusLineDir(t), uuid+".json"), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err == nil || got != (TrustSubject{Harness: "claude-code"}) {
			t.Errorf("got %+v, %v; want the harness, no model and an error", got, err)
		}
	})
	t.Run("an unreadable statusline is an error", func(t *testing.T) {
		uuid := writeStatusLine(t, `{not json`)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err == nil || got != (TrustSubject{Harness: "claude-code"}) {
			t.Errorf("got %+v, %v; want the harness, no model and an error", got, err)
		}
	})
}

// TestRecordTrustEventForManifest_MalformedStatusline: the manifest writer
// archive and GC use keeps the session ID and harness on an unreadable
// statusline and leaves the model blank, as TrustRecord does.
func TestRecordTrustEventForManifest_MalformedStatusline(t *testing.T) {
	setupTrustDir(t)
	uuid := writeStatusLine(t, `{not json`)
	m := newManifest("archive-id", "archived-worker", "/tmp/project")
	m.Model = "requested"
	m.Claude.UUID = uuid
	if err := RecordTrustEventForManifest(m, TrustEventSuccess, "archived"); err != nil {
		t.Fatalf("RecordTrustEventForManifest: %v (recording stays best-effort)", err)
	}
	events, err := readTrustEvents("archived-worker")
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, %v; want one", events, err)
	}
	if ev := events[0]; ev.SessionID != "archive-id" || ev.Harness != "claude-code" || ev.Model != "" {
		t.Errorf("event = %+v, want session ID and harness kept and no model", ev)
	}
}

func TestTrustRecord_ReportsUnverifiedModel(t *testing.T) {
	setupTrustDir(t)
	uuid := writeStatusLine(t, `{not json`)
	m := newManifest("sid-unverified", "unverified-worker", "/tmp/project")
	m.Model = "requested"
	m.Claude.UUID = uuid
	res, err := TrustRecord(testCtx([]*manifest.Manifest{m}), &TrustRecordRequest{SessionName: "unverified-worker", EventType: string(TrustEventSuccess)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Attribution != TrustAttributionModelUnverified || res.AttributionError == "" || res.Event.Model != "" {
		t.Errorf("result = %+v, want model_unverified with no model and the read error", res)
	}
}

func TestLookupTrustSubject_NoStorage(t *testing.T) {
	if got := lookupTrustSubject(nil, "s", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNoStorage {
		t.Errorf("lookupTrustSubject(nil) = %+v, want empty", got)
	}
	if got := lookupTrustSubject(&OpContext{}, "s", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNoStorage {
		t.Errorf("lookupTrustSubject(no storage) = %+v, want empty", got)
	}
}

func TestRecordTrustEventForManifest_StampsSubject(t *testing.T) {
	setupTrustDir(t)

	m := &manifest.Manifest{Name: "worker-1", Harness: "claude-code", Model: "model-a"}
	if err := RecordTrustEventForManifest(m, TrustEventSuccess, "commits: 2"); err != nil {
		t.Fatalf("RecordTrustEventForManifest: %v", err)
	}

	events, err := readTrustEvents("worker-1")
	if err != nil {
		t.Fatalf("readTrustEvents: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if events[0].Harness != "claude-code" || events[0].Model != "model-a" {
		t.Errorf("subject = %q/%q, want claude-code/model-a", events[0].Harness, events[0].Model)
	}
}

func TestLookupTrustSubject_ResolvesByName(t *testing.T) {
	m := newManifest("sess-id-1", "worker-by-name", "/tmp/project")
	m.Model = "model-a"
	ctx := testCtx([]*manifest.Manifest{m})

	got := lookupTrustSubject(ctx, "worker-by-name", "")
	if got.Subject != (TrustSubject{Harness: "claude-code", Model: "model-a"}) || got.SessionID != "sess-id-1" || got.Attribution != TrustAttributionResolved {
		t.Fatalf("lookup by name = %+v, want claude-code/model-a, sess-id-1, resolved", got)
	}
	if got := lookupTrustSubject(ctx, "no-such-session", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNotFound || got.Err != nil {
		t.Errorf("unknown session = %+v, want empty and not_found", got)
	}
}

// uuidErrStorage is a store that cannot answer: every lookup the canonical
// resolver makes fails with an operational error.
type uuidErrStorage struct{ *mockStorage }

func (uuidErrStorage) GetSessionByUUID(string) (*manifest.Manifest, error) {
	return nil, errors.New("dolt: connection reset")
}

func TestTrustRecord_ReportsFailedSubjectLookup(t *testing.T) {
	setupTrustDir(t)
	broken := uuidErrStorage{&mockStorage{listErr: errors.New("dolt: connection reset")}}
	res, err := TrustRecord(&OpContext{Storage: broken}, &TrustRecordRequest{SessionName: "w", EventType: string(TrustEventSuccess)})
	if err != nil {
		t.Fatalf("TrustRecord: %v (recording must stay best-effort)", err)
	}
	if res.Attribution != TrustAttributionLookupFailed || !strings.Contains(res.AttributionError, "connection reset") {
		t.Errorf("attribution = %q (%q), want lookup_failed with the storage error", res.Attribution, res.AttributionError)
	}
	if res.Event.Harness != "" || res.Event.SessionID != "" {
		t.Errorf("event = %+v, want it recorded without a subject", res.Event)
	}
}

// TestTrustRecord_KeepsTheSuppliedSessionID: when the lookup cannot confirm
// the session, an ID the caller supplied still goes on the event, so the
// session is not merged with others of the same name.
func TestTrustRecord_KeepsTheSuppliedSessionID(t *testing.T) {
	setupTrustDir(t)
	broken := uuidErrStorage{&mockStorage{listErr: errors.New("dolt: connection reset")}}
	// A missing ID can still be another session's name.
	store := dolt.NewMockAdapter()
	if err := store.CreateSession(newManifest("different-id", "known-id", t.TempDir())); err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]*OpContext{
		"lookup fails":            {Storage: broken},
		"no storage":              {},
		"id matches another name": {Storage: store},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := TrustRecord(ctx, &TrustRecordRequest{SessionName: "w", SessionID: "known-id", EventType: string(TrustEventSuccess)})
			if err != nil {
				t.Fatal(err)
			}
			if res.Event.SessionID != "known-id" || res.Event.Harness != "" {
				t.Errorf("event = %+v, want session_id known-id and no subject", res.Event)
			}
			events, err := readTrustEvents("w")
			if err != nil || len(events) == 0 || events[len(events)-1].SessionID != "known-id" {
				t.Errorf("persisted = %+v, %v; want the last event to keep known-id", events, err)
			}
		})
	}
}

// TestRunQualityGates_ReportsTrustAttribution: the trust event a run records
// comes back on the result, partial attribution included, and a failure to
// record is reported rather than dropped.
func TestRunQualityGates_ReportsTrustAttribution(t *testing.T) {
	setupTrustDir(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "gates.yaml")
	if err := os.WriteFile(cfg, []byte("gates:\n  - name: ok\n    check: \"true\"\n    expect_exit: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := uuidErrStorage{&mockStorage{listErr: errors.New("dolt: connection reset")}}
	req := &RunQualityGatesRequest{SessionName: "gate-w", SessionID: "gate-id", ConfigPath: cfg, RepoDir: dir, RecordTrust: true}
	res, err := RunQualityGates(&OpContext{Storage: broken}, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Trust == nil || res.Trust.Attribution != TrustAttributionLookupFailed || res.Trust.Event.SessionID != "gate-id" || res.TrustError != "" {
		t.Errorf("trust = %+v (error %q), want lookup_failed with gate-id", res.Trust, res.TrustError)
	}

	// A file where the trust directory should be: the event cannot be written.
	if err := os.RemoveAll(trustDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = RunQualityGates(&OpContext{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Trust != nil || res.TrustError == "" {
		t.Errorf("trust = %+v (error %q), want the recording failure reported", res.Trust, res.TrustError)
	}
}

func TestTrustRecord_StampsSubjectFromSessionName(t *testing.T) {
	setupTrustDir(t)
	m := newManifest("sess-id-2", "gate-runner", "/tmp/project")
	m.Model = "model-b"
	ctx := testCtx([]*manifest.Manifest{m})

	res, err := TrustRecord(ctx, &TrustRecordRequest{SessionName: "gate-runner", EventType: string(TrustEventQualityGateFailure)})
	if err != nil {
		t.Fatalf("TrustRecord: %v", err)
	}
	if res.Event.Harness != "claude-code" || res.Event.Model != "model-b" {
		t.Errorf("recorded subject = %q/%q, want claude-code/model-b", res.Event.Harness, res.Event.Model)
	}
}

func TestRecordTrustEventForManifest_RejectsMissingManifest(t *testing.T) {
	setupTrustDir(t)
	if err := RecordTrustEventForManifest(nil, TrustEventSuccess, ""); err == nil {
		t.Error("nil manifest: want an invalid-input error, got nil")
	}
	if err := RecordTrustEventForManifest(&manifest.Manifest{Harness: "claude-code"}, TrustEventSuccess, ""); err == nil {
		t.Error("manifest without a name: want an invalid-input error, got nil")
	}
}

// TestLookupTrustSubject_SuppliedIDPicksTheSession: a caller that holds the
// session's ID gets that session, even when another session's name is that ID.
func TestLookupTrustSubject_SuppliedIDPicksTheSession(t *testing.T) {
	held := newManifest("sess-id-1", "worker", "/tmp/project")
	held.Model = "model-a"
	namesake := newManifest("sess-id-2", "sess-id-9", "/tmp/project")
	namesake.Model = "model-b"
	ctx := testCtx([]*manifest.Manifest{held, namesake})

	if got := lookupTrustSubject(ctx, "worker", "sess-id-1"); got.SessionID != "sess-id-1" || got.Subject.Model != "model-a" || got.Attribution != TrustAttributionResolved {
		t.Errorf("lookup by ID = %+v, want sess-id-1 with model-a", got)
	}
	if got := lookupTrustSubject(ctx, "worker", "sess-id-9"); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNotFound {
		t.Errorf("ID that is only another session's name = %+v, want empty and not_found", got)
	}
}

func TestLookupTrustSubject_FailedNameLookupIsNotNotFound(t *testing.T) {
	store := resultStore(t, "worker")
	ctx := &OpContext{Storage: store}
	if got := lookupTrustSubject(ctx, "absent", ""); got.Attribution != TrustAttributionNotFound || got.Err != nil {
		t.Fatalf("missing session = %+v, want not_found", got)
	}
	// The worker exists, but its tags cannot be decoded. A UUID miss
	// cannot establish absence when the name lookup failed.
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET context_tags = '{}'`); err != nil {
		t.Fatal(err)
	}
	got := lookupTrustSubject(ctx, "worker", "")
	var decodeErr *json.UnmarshalTypeError
	if got.Attribution != TrustAttributionLookupFailed || !errors.As(got.Err, &decodeErr) ||
		got.Subject != (TrustSubject{}) || got.SessionID != "" {
		t.Fatalf("unreadable session = %+v, want lookup_failed with the decoding error", got)
	}
}

func TestLookupTrustSubject_IDLookupIsAuthoritative(t *testing.T) {
	privateStatusLineDir(t)
	store := resultStore(t, "other")
	ctx := &OpContext{Storage: store}
	// The target ID is also another worker's UUID. A generic lookup may
	// use that UUID only while the ID is genuinely absent.
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET claude_uuid = 'target-id' WHERE name = 'other'`); err != nil {
		t.Fatal(err)
	}
	if got := lookupTrustSubject(ctx, "target-id", ""); got.SessionID != "other-id" || got.Attribution != TrustAttributionResolved {
		t.Fatalf("UUID fallback = %+v, want other-id", got)
	}
	if err := store.CreateSession(newManifest("target-id", "target", t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET context_tags = '{}' WHERE id = 'target-id'`); err != nil {
		t.Fatal(err)
	}
	// The unreadable row also breaks the name scan. A definite ID miss
	// needs no name or UUID lookup.
	if got := lookupTrustSubject(ctx, "other", "absent-id"); got != (trustLookup{Attribution: TrustAttributionNotFound}) {
		t.Errorf("missing ID = %+v, want not_found", got)
	}
	for _, id := range []string{"", "target-id"} {
		got := lookupTrustSubject(ctx, "target-id", id)
		var decodeErr *json.UnmarshalTypeError
		if got.Attribution != TrustAttributionLookupFailed || !errors.As(got.Err, &decodeErr) ||
			got.Subject != (TrustSubject{}) || got.SessionID != "" {
			t.Errorf("supplied ID %q = %+v, want lookup_failed with the decoding error", id, got)
		}
	}
}

func TestLookupTrustSubject_UnverifiedModel(t *testing.T) {
	store, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	worker := newManifest("worker-id", "worker", t.TempDir())
	worker.Model = "requested"
	worker.Claude.UUID = writeStatusLine(t, `{not json`)
	if err := store.CreateSession(worker); err != nil {
		t.Fatal(err)
	}

	got := lookupTrustSubject(&OpContext{Storage: store}, worker.Name, "")
	if got.Attribution != TrustAttributionModelUnverified || got.Err == nil ||
		got.Subject != (TrustSubject{Harness: worker.Harness}) || got.SessionID != worker.SessionID {
		t.Fatalf("malformed statusline = %+v, want model_unverified with an error, harness and session ID only", got)
	}
}
