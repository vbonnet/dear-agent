package diskledger

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLedgerRequiresAFileName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const history = `{"run_id":"existing"}` + "\n"
	if err := os.WriteFile("runs", []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"runs/", "runs/.", "missing/runs/", "missing/runs/.", "missing/.."} {
		if _, err := New(path); err == nil {
			t.Errorf("writer accepted %q", path)
		}
		if _, err := ReadRecords(path); err == nil {
			t.Errorf("reader accepted %q", path)
		}
	}
	if data, err := os.ReadFile("runs"); err != nil || string(data) != history {
		t.Errorf("existing ledger changed: %v", err)
	}
	if _, err := os.Stat("missing"); !os.IsNotExist(err) {
		t.Errorf("created a parent for an invalid ledger: %v", err)
	}
}

func TestRunAndLedgerThroughParent(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	if err := os.MkdirAll("real/child", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/child", "alias"); err != nil {
		t.Fatal(err)
	}
	const history = "alias/../logs/runs"
	w, err := New(history)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, "real/run/initial", 32768)
	if err := w.Open(Run{RunID: "linked", Path: "alias/../run"}); err != nil {
		t.Fatal(err)
	}
	if records, err := ReadRecords(history); err != nil || len(records) != 1 || records[0].Usage.ApparentBytes != 32768 {
		t.Errorf("reader and writer disagree: records=%+v err=%v", records, err)
	}
	if _, err := os.Stat("logs"); !os.IsNotExist(err) {
		t.Errorf("created unrelated logs directory, stat error=%v", err)
	}
	writeFile(t, "real/run/growth", 32768)
	t.Chdir(t.TempDir())
	if err := w.Close("linked"); err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, filepath.Join(home, "real/logs/runs"))
	if len(records) != 2 || records[1].LeakedBytes <= 0 {
		t.Errorf("missed growth after changing directory: %+v", records)
	}
}

func TestRunSurvivesWorkingDirectoryChange(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	w, err := New("runs.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Open(Run{RunID: "empty"}); err == nil {
		t.Fatal("empty path would measure the whole working directory")
	}
	if err := w.Open(Run{RunID: "relative", Path: "run"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "run", "growth"), 32768)
	t.Chdir(t.TempDir())
	if err := w.Close("relative"); err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, filepath.Join(home, "runs.jsonl"))
	if len(records) != 2 || !filepath.IsAbs(records[0].Path) || records[1].LeakedBytes <= 0 {
		t.Fatalf("wrong location or growth: %+v", records)
	}
}

func TestLogLeakRetainsEvidenceUntilCleanup(t *testing.T) {
	w, p := testLedger(t)
	dir := t.TempDir()
	if err := w.Open(Run{RunID: "orphan", Owner: "stopped", Path: dir}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "growth")
	writeFile(t, file, 32768)
	leaks := Reconcile(OpenEntries(readRecords(t, p)), func(string) bool { return false }, 0)
	if len(leaks) != 1 {
		t.Fatalf("want one initial leak: %+v", leaks)
	}
	if err := w.LogLeak(leaks[0]); err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, p)
	if len(OpenEntries(records)) != 0 {
		t.Fatal("logged leak remains open")
	}
	if got := ClosedLeaks(records); len(got) != 1 || got[0].LeakedBytes != leaks[0].LeakedBytes {
		t.Fatalf("logged leak disappeared: %+v", got)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if got := ClosedLeaks(records); len(got) != 0 {
		t.Fatalf("reported after cleanup: %+v", got)
	}
}

func TestFailedSyncLeavesRetryableClose(t *testing.T) {
	w, p := testLedger(t)
	if err := w.Open(Run{RunID: "retry-sync", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	// Inject only a delayed disk error. The append, lock and recovery use a real file.
	w.syncFile = func(*os.File) error { return syscall.ENOSPC }
	if err := w.Close("retry-sync"); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("want disk error, got %v", err)
	}
	if recs := readRecords(t, p); len(recs) != 1 || recs[0].Op != OpOpen {
		t.Fatalf("unsynced record committed: %+v", recs)
	}
	retry, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := retry.Close("retry-sync"); err != nil {
		t.Fatal(err)
	}
	if recs := readRecords(t, p); len(recs) != 2 || recs[1].Op != OpClose {
		t.Fatalf("retried close: %+v", recs)
	}
}
