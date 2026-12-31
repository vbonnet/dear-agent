package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestTrustCountOrder_KeepsHistoricalTypes(t *testing.T) {
	counts := map[ops.TrustEventType]int{
		ops.TrustEventSuccess:   1,
		"zz_retired":            2,
		"aa_retired":            3,
		ops.TrustEventStall:     0,
		ops.TrustEventErrorLoop: 4,
	}
	var got []string
	for _, et := range trustCountOrder(counts) {
		got = append(got, string(et))
	}
	want := "success,error_loop,aa_retired,zz_retired"
	if strings.Join(got, ",") != want {
		t.Errorf("order = %v, want %s", got, want)
	}
}

// TestCLITrustRecording_StampsSubjectFromStorage records through both CLI
// paths against a real SQLite store, for a session whose name differs from
// its ID, and checks the events carry its harness and model, not unknown.
func TestCLITrustRecording_StampsSubjectFromStorage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "agm.db")
	t.Setenv("AGM_DB_PATH", dbPath)

	adapter, err := dolt.NewSQLiteAdapter(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "id-not-the-name",
		Name:          "named-worker",
		Harness:       "codex-cli",
		Model:         "model-z",
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
		Context:       manifest.Context{Project: t.TempDir()},
		Tmux:          manifest.Tmux{SessionName: "named-worker"},
	}
	if err := adapter.CreateSession(m); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	recordTrustEvent(adapter, m, "false_completion", "branch not found")

	prevType, prevDetail := trustEventType, trustEventDetail
	t.Cleanup(func() { trustEventType, trustEventDetail = prevType, prevDetail })
	trustEventType, trustEventDetail = "stall", "manual"
	if err := runTrustRecord(nil, []string{"named-worker"}); err != nil {
		t.Fatalf("runTrustRecord: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(home, ".agm", "trust", "named-worker.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d events, want 2:\n%s", len(lines), data)
	}
	for _, l := range lines {
		if !strings.Contains(l, `"harness":"codex-cli"`) || !strings.Contains(l, `"model":"model-z"`) || !strings.Contains(l, `"session_id":"id-not-the-name"`) {
			t.Errorf("event not stamped with codex-cli/model-z: %s", l)
		}
	}
}

// TestVerifyQualityGate_StampsSubject runs a passing quality gate for a
// session whose name differs from its ID and checks that the recorded success
// pools under the session's harness and model.
func TestVerifyQualityGate_StampsSubject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "agm.db")
	t.Setenv("AGM_DB_PATH", dbPath)

	// A sandboxed repository, so no host hook or config runs (gittest).
	repo := gittest.NewRepo(t)
	gittest.Run(t, repo, "branch", "gate-worker")
	cfg := filepath.Join(repo, "gates.yaml")
	if err := os.WriteFile(cfg, []byte("gates:\n  - name: clean\n    check: \"git diff --exit-code\"\n    expect_exit: 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	adapter, err := dolt.NewSQLiteAdapter(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "gate-id",
		Name:          "gate-worker",
		Harness:       "codex-cli",
		Model:         "model-a",
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
		Context:       manifest.Context{Project: repo},
		Tmux:          manifest.Tmux{SessionName: "gate-worker"},
	}
	if err := adapter.CreateSession(m); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_ = adapter.Close()

	prevCfg, prevBranch, prevTrust, prevRepo := verifyQualityConfigPath, verifyBranch, verifyRecordTrust, verifyRepoDir2
	t.Cleanup(func() {
		verifyQualityConfigPath, verifyBranch, verifyRecordTrust, verifyRepoDir2 = prevCfg, prevBranch, prevTrust, prevRepo
	})
	verifyQualityConfigPath, verifyBranch, verifyRecordTrust, verifyRepoDir2 = cfg, "gate-worker", true, ""

	captureStdout(t, func() { err = runVerifyQualityGate("gate-worker") })
	if err != nil {
		t.Fatalf("runVerifyQualityGate: %v", err)
	}
	res, err := ops.TrustBySubject(nil, &ops.TrustBySubjectRequest{By: ops.TrustGroupHarnessModel})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 || res.Entries[0].Subject != "codex-cli/model-a" || res.Entries[0].Counts[ops.TrustEventSuccess] != 1 {
		t.Fatalf("entries = %+v, want one success under codex-cli/model-a", res.Entries)
	}
}

// TestRecordTrustEvent_UsesTheVerifiedSessionNotANamesake: an archived
// session updated more recently shares the name. verify holds the live
// session's manifest, so the event must carry that session's ID and subject.
func TestRecordTrustEvent_UsesTheVerifiedSessionNotANamesake(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	adapter, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	now := time.Now()
	live := &manifest.Manifest{SchemaVersion: manifest.SchemaVersion, SessionID: "live-id", Name: "reused", Harness: "codex-cli", Model: "live-model", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}
	if err := adapter.CreateSession(live); err != nil {
		t.Fatalf("CreateSession(live): %v", err)
	}
	old := &manifest.Manifest{SchemaVersion: manifest.SchemaVersion, SessionID: "old-id", Name: "reused", Harness: "claude-code", Model: "old-model", Lifecycle: manifest.LifecycleArchived, CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now}
	if err := adapter.CreateSession(old); err != nil {
		t.Fatalf("CreateSession(archived namesake): %v", err)
	}

	recordTrustEvent(adapter, live, "success", "1 commits found")

	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".agm", "trust", "reused.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"session_id":"live-id"`) || !strings.Contains(line, `"harness":"codex-cli"`) || !strings.Contains(line, `"model":"live-model"`) {
		t.Errorf("event attributed to the namesake, not the verified session: %s", line)
	}
}

func captureStderrTrust(t *testing.T, fn func()) string {
	t.Helper()
	// A file, not a pipe: nothing has to drain it while fn runs, so a large
	// diagnostic cannot block. Restored even if fn panics or the test fails.
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = f
	restore := func() { os.Stderr = orig }
	t.Cleanup(restore)
	func() {
		defer restore()
		fn()
	}()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestWarnQualityGateTrust: a quality-gate run warns, like a plain trust
// record, when its evidence went in with partial attribution or not at all.
func TestWarnQualityGateTrust(t *testing.T) {
	ev := ops.TrustEvent{SessionName: "w"}
	tests := []struct {
		result ops.RunQualityGatesResult
		want   string
	}{
		{ops.RunQualityGatesResult{Trust: &ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionModelUnverified, AttributionError: "bad json"}}, `could not read the reported model for session "w"`},
		{ops.RunQualityGatesResult{TrustError: "disk full"}, "quality gate result not recorded as trust evidence: disk full"},
		{ops.RunQualityGatesResult{Trust: &ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionResolved}}, ""},
		{ops.RunQualityGatesResult{}, ""},
	}
	for _, tt := range tests {
		got := captureStderrTrust(t, func() { warnQualityGateTrust(&tt.result) })
		if tt.want == "" && got != "" || tt.want != "" && !strings.Contains(got, tt.want) {
			t.Errorf("warnQualityGateTrust(%+v) wrote %q, want %q", tt.result, got, tt.want)
		}
	}
}

func TestWarnTrustAttribution(t *testing.T) {
	ev := ops.TrustEvent{SessionName: "w"}
	cases := []struct {
		r    ops.TrustRecordResult
		want string
	}{
		{ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionResolved}, ""},
		{ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionNoStorage}, ""},
		{ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionNotFound}, `Warning: no session "w" in storage; recorded without harness and model`},
		{ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionLookupFailed, AttributionError: "connection reset"}, `Warning: could not look up session "w" (connection reset); recorded without harness and model`},
		{ops.TrustRecordResult{Event: ev, Attribution: ops.TrustAttributionModelUnverified, AttributionError: "bad json"}, `Warning: could not read the reported model for session "w" (bad json); recorded without a model`},
	}
	for _, c := range cases {
		got := strings.TrimSpace(captureStderrTrust(t, func() { warnTrustAttribution(&c.r) }))
		if got != c.want {
			t.Errorf("%s: stderr = %q, want %q", c.r.Attribution, got, c.want)
		}
	}
}

func TestPrintTrustSubjectsText_WarnsOnIncompleteLogs(t *testing.T) {
	r := &ops.TrustBySubjectResult{
		By:         ops.TrustGroupModel,
		Entries:    []ops.TrustSubjectEntry{{Subject: "m", Sessions: 1, TotalEvents: 1, Counts: map[ops.TrustEventType]int{ops.TrustEventSuccess: 1}}},
		Incomplete: []ops.TrustReadFailure{{SessionName: "s", Error: "token too long"}},
	}
	out := captureStdout(t, func() { printTrustSubjectsText(r) })
	for _, want := range []string{"success=1", "Warning: 1 trust log(s) could not be read in full; counts are a lower bound.", "s: token too long"} {
		if !strings.Contains(out, want) {
			t.Errorf("text output missing %q:\n%s", want, out)
		}
	}
	empty := captureStdout(t, func() {
		printTrustSubjectsText(&ops.TrustBySubjectResult{By: ops.TrustGroupModel, Incomplete: r.Incomplete})
	})
	if !strings.Contains(empty, "No sessions with trust data.") || !strings.Contains(empty, "could not be read in full") {
		t.Errorf("empty-but-incomplete text output:\n%s", empty)
	}
}
