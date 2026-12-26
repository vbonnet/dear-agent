package ops

import (
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestTrustSubjectFromManifest(t *testing.T) {
	tests := []struct {
		name string
		m    *manifest.Manifest
		want TrustSubject
	}{
		{"nil manifest", nil, TrustSubject{}},
		{"requested model", &manifest.Manifest{Harness: "codex-cli", Model: "gpt-x"}, TrustSubject{Harness: "codex-cli", Model: "gpt-x"}},
		{"reported model wins", &manifest.Manifest{Harness: "claude-code", Model: "requested", LastKnownModel: "reported"}, TrustSubject{Harness: "claude-code", Model: "reported"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := trustSubjectFromManifest(tt.m); got != tt.want {
				t.Errorf("trustSubjectFromManifest() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLookupTrustSubject_NoStorage(t *testing.T) {
	if got := lookupTrustSubject(nil, "s"); got != (TrustSubject{}) {
		t.Errorf("lookupTrustSubject(nil) = %+v, want empty", got)
	}
	if got := lookupTrustSubject(&OpContext{}, "s"); got != (TrustSubject{}) {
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
	if res.By != TrustGroupHarnessModel || len(res.Entries) != 0 {
		t.Errorf("empty store = %+v, want harness-model with no entries", res)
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
