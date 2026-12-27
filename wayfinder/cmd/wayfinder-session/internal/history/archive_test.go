package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// line renders one history record at base+offset seconds.
func line(base time.Time, offset int, typ, phase string) string {
	ts := base.Add(time.Duration(offset) * time.Second).UTC().Format(time.RFC3339Nano)
	if phase == "" {
		return `{"timestamp":"` + ts + `","type":"` + typ + `"}`
	}
	return `{"timestamp":"` + ts + `","type":"` + typ + `","phase":"` + phase + `"}`
}

// lineData renders one history record carrying a JSON data object.
func lineData(base time.Time, offset int, typ, phase, data string) string {
	ts := base.Add(time.Duration(offset) * time.Second).UTC().Format(time.RFC3339Nano)
	return `{"timestamp":"` + ts + `","type":"` + typ + `","phase":"` + phase + `","data":` + data + `}`
}

func writeHistory(t *testing.T, dir string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, HistoryFilename), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func phaseSummary(t *testing.T, r ArchiveReport, phase string) PhaseSummary {
	t.Helper()
	for _, p := range r.Phases {
		if p.Phase == phase {
			return p
		}
	}
	t.Fatalf("phase %s missing from report", phase)
	return PhaseSummary{}
}

func TestScanArchive(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)

	// Session A: current event names, one rejected CHARTER completion that
	// recovers in 30s, then a rewind to CHARTER.
	sessionA := []string{
		line(base, 0, "wayfinder.phase.started", "CHARTER"),
		line(base, 10, "validation.failed", "CHARTER"),
		line(base, 40, "wayfinder.phase.completed", "CHARTER"),
		line(base, 50, "wayfinder.phase.started", "PROBLEM"),
		line(base, 110, "wayfinder.phase.completed", "PROBLEM"),
		line(base, 120, "rewind.logged", "CHARTER"),
	}
	writeHistory(t, filepath.Join(root, "wf", "a"), sessionA...)
	// A byte-identical copy (e.g. an archived duplicate) is counted once.
	writeHistory(t, filepath.Join(root, ".archived", "a"), sessionA...)
	// A rewind snapshot is a prefix of the live log; it is project metadata,
	// not another session.
	writeHistory(t, filepath.Join(root, "wf", "a", ".wayfinder", "archives", "CHARTER-1"), sessionA[:3]...)

	// Session B: older event names, a refused start (not counted as a
	// recovery), a slow recovery on PROBLEM, and one corrupt line.
	writeHistory(t, filepath.Join(root, "wf", "b"),
		line(base, 0, "phase.started", "CHARTER"),
		line(base, 20, "phase.completed", "CHARTER"),
		line(base, 25, "validation.failed", "RESEARCH"),
		line(base, 30, "phase.started", "PROBLEM"),
		// Refused restarts of the open phase, current and legacy form;
		// neither is a refused completion.
		lineData(base, 33, "validation.failed", "PROBLEM", `{"operation":"start","error":"phase already in progress"}`),
		lineData(base, 36, "validation.failed", "PROBLEM", `{"error":"cannot start PROBLEM: phase already in progress"}`),
		lineData(base, 40, "validation.failed", "PROBLEM", `{"operation":"complete","error":"deliverable missing"}`),
		line(base, 60, "validation.failed", "PROBLEM"),
		line(base, 340, "phase.completed", "PROBLEM"),
		`{not json`,
	)

	// A log naming no canonical phase is not a session of the current model.
	writeHistory(t, filepath.Join(root, "wf", "legacy"),
		line(base, 0, "phase.started", "UNMAPPED"),
		line(base, 5, "phase.completed", "UNMAPPED"),
	)

	// Git internals are never scanned.
	writeHistory(t, filepath.Join(root, "repo", ".git", "x"),
		line(base, 0, "phase.started", "CHARTER"))

	r, err := ScanArchive(root)
	if err != nil {
		t.Fatalf("ScanArchive: %v", err)
	}

	if r.HistoryFiles != 4 || r.DuplicateFiles != 1 {
		t.Errorf("files = %d, duplicates = %d; want 4 and 1", r.HistoryFiles, r.DuplicateFiles)
	}
	if r.Sessions != 2 {
		t.Errorf("sessions = %d, want 2", r.Sessions)
	}
	if r.UnreadableLines != 1 {
		t.Errorf("unreadable lines = %d, want 1", r.UnreadableLines)
	}
	if r.Rejections != 6 || r.SessionsWithRejection != 2 {
		t.Errorf("rejections = %d in %d sessions; want 6 in 2", r.Rejections, r.SessionsWithRejection)
	}
	if r.RejectionRecovery.Count != 2 || r.QuickRecoveries != 1 {
		t.Errorf("recoveries = %d (quick %d); want 2 (quick 1)", r.RejectionRecovery.Count, r.QuickRecoveries)
	}
	// Recoveries are 30s (A) and 300s (B, timed from the refused completion
	// at +40s, not the refused restarts at +33s and +36s).
	if r.RejectionRecovery.Median != 300*time.Second {
		t.Errorf("recovery median = %s, want 5m0s", r.RejectionRecovery.Median)
	}
	if r.Rewinds != 1 || phaseSummary(t, r, "CHARTER").RewindsTo != 1 {
		t.Errorf("rewinds = %d (to CHARTER %d); want 1 (1)", r.Rewinds, phaseSummary(t, r, "CHARTER").RewindsTo)
	}

	charter := phaseSummary(t, r, "CHARTER")
	if charter.SessionsCompleted != 2 || charter.Duration.Count != 2 {
		t.Errorf("CHARTER completed %d, durations %d; want 2 and 2", charter.SessionsCompleted, charter.Duration.Count)
	}
	problem := phaseSummary(t, r, "PROBLEM")
	// Durations 60s (A) and 310s (B); nearest rank of the upper middle.
	if problem.Duration.Median != 310*time.Second {
		t.Errorf("PROBLEM median = %s, want 5m10s", problem.Duration.Median)
	}
	if problem.Rejections != 4 {
		t.Errorf("PROBLEM rejections = %d, want 4", problem.Rejections)
	}
	if len(r.Phases) != 9 || r.Phases[0].Phase != "CHARTER" || r.Phases[8].Phase != "RETRO" {
		t.Errorf("phases not in canonical order: %+v", r.Phases)
	}
}

func TestScanArchiveEmptyRoot(t *testing.T) {
	r, err := ScanArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if r.Sessions != 0 || r.HistoryFiles != 0 || len(r.Phases) != 9 {
		t.Errorf("empty archive report = %+v", r)
	}
}

func TestScanArchiveMissingRoot(t *testing.T) {
	if _, err := ScanArchive(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("expected an error for a missing root")
	}
}

func TestSummarizeDurations(t *testing.T) {
	got := summarizeDurations([]time.Duration{4, 1, 3, 2, 5})
	if got.Count != 5 || got.P25 != 2 || got.Median != 3 || got.P75 != 4 {
		t.Errorf("summary = %+v", got)
	}
}
