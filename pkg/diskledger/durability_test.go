package diskledger

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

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
