package diskledger

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFailedCloseMeasurementKeepsRunRetryable(t *testing.T) {
	writer, path := testLedger(t)
	parent := filepath.Join(t.TempDir(), "parent")
	target := filepath.Join(parent, "tree")
	writeFile(t, filepath.Join(target, "old"), 4096)
	if err := writer.Open(Run{RunID: "retry", Path: target}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "new"), 16384)
	if err := os.Rename(parent, parent+".aside"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, parent, 16)
	if err := writer.Close("retry"); err == nil {
		t.Fatal("finalized an unreadable tree")
	}
	if len(OpenEntries(readRecords(t, path))) != 1 {
		t.Fatal("failed close lost its open record")
	}
	if err := os.Rename(parent, parent+".file"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(parent+".aside", parent); err != nil {
		t.Fatal(err)
	}
	retry, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := retry.Close("retry"); err != nil {
		t.Fatal(err)
	}
	got := readRecords(t, path)
	if len(got) != 2 || got[1].LeakedBytes <= 0 || got[1].Usage.Partial {
		t.Fatalf("retried close did not account for growth: %+v", got)
	}
}

func TestOneDurableCloseAcrossWriters(t *testing.T) {
	opener, path := testLedger(t)
	run := Run{RunID: "concurrent", Path: t.TempDir()}
	if err := opener.Open(run); err != nil {
		t.Fatal(err)
	}
	writers := make([]*Ledger, 8)
	for i := range writers {
		w, err := New(path)
		if err != nil {
			t.Fatal(err)
		}
		writers[i] = w
	}
	start := make(chan struct{})
	results := make(chan error, len(writers))
	for _, w := range writers {
		go func() { <-start; results <- w.Close(run.RunID) }()
	}
	close(start)
	succeeded := 0
	for range writers {
		if <-results == nil {
			succeeded++
		}
	}
	if err := opener.Close(run.RunID); err == nil {
		t.Error("original writer retained an already-closed run")
	}
	records := readRecords(t, path)
	if succeeded != 1 || len(records) != 2 || records[1].Op != OpClose {
		t.Fatalf("successful concurrent closes = %d, ledger length = %d, want one open and one close", succeeded, len(records))
	}
}

func TestTornAppendDoesNotSwallowNextRun(t *testing.T) {
	writer, path := testLedger(t)
	if err := os.WriteFile(path, []byte("{\"op\":\"disk_run_opened\","), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writer.Open(Run{RunID: "after-crash", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	reader, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close("after-crash"); err != nil {
		t.Fatal(err)
	}
	records, err := ReadRecords(path)
	if err != nil || len(records) != 2 || records[0].Op != OpOpen || records[1].Op != OpClose {
		t.Fatalf("records after interrupted append = %+v, error = %v", records, err)
	}
}

func TestUnreadableOpeningCannotChargeExistingBytes(t *testing.T) {
	writer, path := testLedger(t)
	blocker := filepath.Join(t.TempDir(), "parent")
	writeFile(t, blocker, 4)
	target := filepath.Join(blocker, "cache")
	if err := writer.Open(Run{RunID: "unknown", Path: target}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(blocker, blocker+".saved"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "visible"), 8192)
	records := readRecords(t, path)
	assertUnknown := func(label string, got []Record) {
		t.Helper()
		if len(got) != 1 || !got[0].Usage.Partial || got[0].LeakedBytes != 0 {
			t.Errorf("%s attributed unverified growth: %+v", label, got)
		}
	}
	assertUnknown("reconcile", Reconcile(OpenEntries(records), func(string) bool { return false }, 0))
	if err := writer.Close("unknown"); err != nil {
		t.Fatal(err)
	}
	records = readRecords(t, path)
	assertUnknown("close", records[1:])
	assertUnknown("closed report", ClosedLeaks(records))
}

func TestRunCannotOverwriteItsDurableBaseline(t *testing.T) {
	writer, path := testLedger(t)
	first := Run{RunID: "one", Path: t.TempDir()}
	if err := writer.Open(first); err != nil {
		t.Fatal(err)
	}
	other, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Open(Run{RunID: "one", Path: t.TempDir()}); err == nil {
		t.Fatal("second writer replaced an active run")
	}
	if err := other.Close(first.RunID); err != nil {
		t.Fatal(err)
	}
	if got := readRecords(t, path); len(got) != 2 || got[1].Path != first.Path {
		t.Fatalf("original baseline was lost: %+v", got)
	}
}
