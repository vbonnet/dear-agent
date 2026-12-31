package ops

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

func TestTrustBySubject_PoolsAcrossSessions(t *testing.T) {
	setupTrustDir(t)

	record := func(m *manifest.Manifest, et TrustEventType) {
		t.Helper()
		if err := RecordTrustEventForManifest(m, et, ""); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	a1 := &manifest.Manifest{Name: "a1", Harness: "claude-code", Model: "model-a"}
	a2 := &manifest.Manifest{Name: "a2", Harness: "claude-code", Model: "model-a"}
	b1 := &manifest.Manifest{Name: "b1", Harness: "codex-cli", Model: "model-b"}
	record(a1, TrustEventSuccess)
	record(a2, TrustEventSuccess)
	record(a2, TrustEventQualityGateFailure)
	record(b1, TrustEventFalseCompletion)
	// An event from before subjects were recorded.
	if err := RecordTrustEventForSession("legacy", TrustEventSuccess, ""); err != nil {
		t.Fatalf("record legacy: %v", err)
	}

	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel})
	if err != nil {
		t.Fatalf("TrustBySubject: %v", err)
	}
	got := map[string]TrustSubjectEntry{}
	for _, e := range res.Entries {
		got[e.Subject] = e
	}

	a := got["claude-code/model-a"]
	if a.Sessions != 2 || a.TotalEvents != 3 || a.Counts[TrustEventSuccess] != 2 || a.Counts[TrustEventQualityGateFailure] != 1 {
		t.Errorf("claude-code/model-a = %+v", a)
	}
	if b := got["codex-cli/model-b"]; b.Sessions != 1 || b.Counts[TrustEventFalseCompletion] != 1 {
		t.Errorf("codex-cli/model-b = %+v", b)
	}
	if u := got["unknown/unknown"]; u.Sessions != 1 || u.TotalEvents != 1 {
		t.Errorf("unknown/unknown = %+v", u)
	}
	if res.Entries[0].Subject != "claude-code/model-a" {
		t.Errorf("first entry = %q, want the subject with most events", res.Entries[0].Subject)
	}

	byHarness, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarness})
	if err != nil {
		t.Fatalf("TrustBySubject(harness): %v", err)
	}
	if len(byHarness.Entries) != 3 {
		t.Errorf("harness groups = %d, want 3 (claude-code, codex-cli, unknown)", len(byHarness.Entries))
	}
}

func TestTrustBySubject_InvalidGroup(t *testing.T) {
	setupTrustDir(t)
	if _, err := TrustBySubject(nil, &TrustBySubjectRequest{By: "role"}); err == nil {
		t.Fatal("expected an invalid input error for an unknown grouping")
	}
}

func TestTrustBySubject_NoData(t *testing.T) {
	setupTrustDir(t)
	res, err := TrustBySubject(nil, nil)
	if err != nil {
		t.Fatalf("TrustBySubject: %v", err)
	}
	if res.By != TrustGroupHarnessModel || res.Entries == nil || len(res.Entries) != 0 {
		t.Errorf("empty store = %+v, want harness-model with an empty, non-nil entries list", res)
	}
	if b, err := json.Marshal(res); err != nil || !strings.Contains(string(b), `"entries":[]`) {
		t.Errorf("empty store JSON = %s (%v), want \"entries\":[]", b, err)
	}
}

// TestTrustBySubject_ReportsMalformedLines: a log with lines that are not
// events still counts the good ones but is listed as incomplete, so a
// damaged log doesn't read as complete evidence.
func TestTrustBySubject_ReportsMalformedLines(t *testing.T) {
	setupTrustDir(t)
	if err := RecordTrustEventForManifest(&manifest.Manifest{Name: "damaged", Harness: "claude-code", Model: "m"}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustFilePath("broken"), []byte("null\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(trustFilePath("damaged"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{oops\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel})
	if err != nil {
		t.Fatalf("TrustBySubject: %v", err)
	}
	if len(res.Incomplete) != 2 || res.Incomplete[0].SessionName != "broken" || res.Incomplete[1].SessionName != "damaged" {
		t.Fatalf("incomplete = %+v, want broken and damaged", res.Incomplete)
	}
	if len(res.Entries) != 1 || res.Entries[0].Counts[TrustEventSuccess] != 1 {
		t.Errorf("entries = %+v, want the one good event counted", res.Entries)
	}
}

func TestTrustBySubject_Since(t *testing.T) {
	setupTrustDir(t)

	old := TrustEvent{Timestamp: time.Now().Add(-60 * 24 * time.Hour), EventType: TrustEventSuccess, SessionName: "s", Harness: "claude-code", Model: "m"}
	recent := TrustEvent{Timestamp: time.Now().Add(-time.Hour), EventType: TrustEventEscapedFailure, SessionName: "s", Harness: "claude-code", Model: "m"}
	for _, e := range []TrustEvent{old, recent} {
		if err := appendTrustEvent("s", e); err != nil {
			t.Fatal(err)
		}
	}

	since := time.Now().Add(-30 * 24 * time.Hour)
	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel, Since: since})
	if err != nil {
		t.Fatalf("TrustBySubject: %v", err)
	}
	if !res.Since.Equal(since) {
		t.Errorf("Since = %v, want %v", res.Since, since)
	}
	if len(res.Entries) != 1 || res.Entries[0].TotalEvents != 1 || res.Entries[0].Counts[TrustEventEscapedFailure] != 1 {
		t.Fatalf("entries = %+v, want only the recent escape", res.Entries)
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

func closedTrustStore(t *testing.T) *dolt.Adapter {
	t.Helper()
	store := resultStore(t)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestTrustRecord_ReportsFailedSubjectLookup(t *testing.T) {
	setupTrustDir(t)
	broken := closedTrustStore(t)
	res, err := TrustRecord(&OpContext{Storage: broken}, &TrustRecordRequest{SessionName: "w", EventType: string(TrustEventSuccess)})
	if err != nil {
		t.Fatalf("TrustRecord: %v (recording must stay best-effort)", err)
	}
	if res.Attribution != TrustAttributionLookupFailed || res.AttributionError == "" {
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
	broken := closedTrustStore(t)
	// A missing ID can still be another session's name.
	store := resultStore(t)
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
	broken := closedTrustStore(t)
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

// TestTrustBySubject_CountsReusedNamesAsSeparateSessions: an archived
// session's name can be reused, so one log may hold two sessions. The
// stamped session ID keeps them apart; legacy events count once per log.
func TestTrustBySubject_CountsReusedNamesAsSeparateSessions(t *testing.T) {
	setupTrustDir(t)
	for _, id := range []string{"first-id", "second-id"} {
		m := &manifest.Manifest{Name: "reused", SessionID: id, Harness: "claude-code", Model: "m"}
		if err := RecordTrustEventForManifest(m, TrustEventSuccess, ""); err != nil {
			t.Fatal(err)
		}
	}
	legacy := TrustEvent{Timestamp: time.Now(), EventType: TrustEventSuccess, SessionName: "reused", Harness: "claude-code", Model: "m"}
	if err := appendTrustEvent("reused", legacy); err != nil {
		t.Fatal(err)
	}
	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 || res.Entries[0].Sessions != 3 || res.Entries[0].TotalEvents != 3 {
		t.Fatalf("entries = %+v, want 3 sessions (two IDs and the legacy log) and 3 events", res.Entries)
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

func TestTrustBySubject_ReportsUnreadableLogs(t *testing.T) {
	setupTrustDir(t)
	if err := RecordTrustEventForManifest(&manifest.Manifest{Name: "partial", Harness: "claude-code", Model: "m"}, TrustEventSuccess, ""); err != nil {
		t.Fatal(err)
	}
	// A line longer than the scanner's buffer stops the read part-way.
	f, err := os.OpenFile(trustFilePath("partial"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Repeat("x", 128*1024) + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel})
	if err != nil {
		t.Fatalf("TrustBySubject: %v", err)
	}
	if len(res.Incomplete) != 1 || res.Incomplete[0].SessionName != "partial" || res.Incomplete[0].Error == "" {
		t.Fatalf("incomplete = %+v, want the partial session with its error", res.Incomplete)
	}
	if len(res.Entries) != 1 || res.Entries[0].Counts[TrustEventSuccess] != 1 {
		t.Errorf("entries = %+v, want the event read before the failure still counted", res.Entries)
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

// TestTrustBySubject_ModelGroupingAndPartialSubjects pools by model alone,
// keeps a half-known subject's known half, and breaks ties by name so the
// order is the same on every run.
func TestTrustBySubject_ModelGroupingAndPartialSubjects(t *testing.T) {
	setupTrustDir(t)
	for _, e := range []TrustEvent{
		{EventType: TrustEventSuccess, Harness: "claude-code", Model: "m-b"},
		{EventType: TrustEventSuccess, Harness: "codex-cli", Model: "m-b"},
		{EventType: TrustEventSuccess, Harness: "claude-code", Model: "m-a"},
		{EventType: TrustEventFalseCompletion, Harness: "", Model: "m-a"},
		{EventType: TrustEventSuccess, Harness: "codex-cli", Model: ""},
	} {
		e.Timestamp, e.SessionName = time.Now(), "s-"+e.Harness+"-"+e.Model
		if err := appendTrustEvent(e.SessionName, e); err != nil {
			t.Fatal(err)
		}
	}

	byModel, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupModel})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range byModel.Entries {
		order = append(order, e.Subject)
	}
	// m-a and m-b tie at two events each, so they sort by name.
	if strings.Join(order, ",") != "m-a,m-b,unknown" {
		t.Errorf("model order = %v, want m-a,m-b,unknown", order)
	}
	if byModel.Entries[0].Sessions != 2 || byModel.Entries[0].Counts[TrustEventFalseCompletion] != 1 {
		t.Errorf("m-a = %+v, want 2 sessions with one false_completion", byModel.Entries[0])
	}

	pairs, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, e := range pairs.Entries {
		got[e.Subject] = e.TotalEvents
	}
	for _, want := range []string{"unknown/m-a", "codex-cli/unknown"} {
		if got[want] != 1 {
			t.Errorf("subject %s = %d events, want 1 (have %v)", want, got[want], got)
		}
	}
}

// TestTrustBySubject_SinceBoundary counts an event exactly at the cutoff and
// leaves out a session whose events are all older.
func TestTrustBySubject_SinceBoundary(t *testing.T) {
	setupTrustDir(t)
	cutoff := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	events := map[string]TrustEvent{
		"at-cutoff": {Timestamp: cutoff, EventType: TrustEventSuccess, Harness: "claude-code", Model: "m"},
		"only-old":  {Timestamp: cutoff.Add(-time.Second), EventType: TrustEventFalseCompletion, Harness: "claude-code", Model: "m"},
	}
	for name, e := range events {
		e.SessionName = name
		if err := appendTrustEvent(name, e); err != nil {
			t.Fatal(err)
		}
	}
	res, err := TrustBySubject(nil, &TrustBySubjectRequest{By: TrustGroupHarnessModel, Since: cutoff})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 {
		t.Fatalf("entries = %+v, want one", res.Entries)
	}
	e := res.Entries[0]
	if e.Sessions != 1 || e.TotalEvents != 1 || e.Counts[TrustEventSuccess] != 1 || e.Counts[TrustEventFalseCompletion] != 0 {
		t.Errorf("entry = %+v, want only the at-cutoff session's success", e)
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
