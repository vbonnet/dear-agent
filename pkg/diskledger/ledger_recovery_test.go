package diskledger

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A torn append leaves a fragment that later appends follow, so the bad line
// sits mid-file. Every valid record after it must still be read.
func TestReadRecordsSkipsMalformedLineMidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diskledger.jsonl")
	body := `{"op":"disk_run_opened","run_id":"a","path":"/x"}` + "\n" +
		`{"op":"disk_run_opened","run_id":"torn` + "\n" +
		`{"op":"disk_run_closed","run_id":"a","path":"/x"}` + "\n" +
		`{"op":"disk_run_opened","run_id":"b","path":"/y"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadRecords(path)
	if err != nil {
		t.Fatalf("ReadRecords: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3 (the torn line skipped, the rest kept): %+v", len(recs), recs)
	}
	open := OpenEntries(recs)
	if len(open) != 1 || open[0].RunID != "b" {
		t.Errorf("OpenEntries = %+v, want only run b (a was closed after the torn line)", open)
	}
}

// blockLedgerFile makes appends to path fail by putting a directory there.
// Permission tricks do not work when tests run as root; EISDIR always does.
func blockLedgerFile(t *testing.T, path string) (unblock func()) {
	t.Helper()
	aside := path + ".aside"
	hadFile := false
	if _, err := os.Stat(path); err == nil {
		hadFile = true
		if err := os.Rename(path, aside); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if hadFile {
			if err := os.Rename(aside, path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An open whose record never reached disk must not leave a closable run in
// memory: a later close would write a close line with no open line before it.
func TestOpenWithFailedWriteLeavesNoClosableRun(t *testing.T) {
	l, path := testLedger(t)
	unblock := blockLedgerFile(t, path)
	if err := l.Open(Run{RunID: "r", Owner: "o", Kind: KindSandbox, Path: t.TempDir()}); err == nil {
		t.Fatal("Open succeeded although the ledger was unwritable")
	}
	unblock()

	if err := l.Close("r"); err == nil {
		t.Fatal("Close of a run whose open was never recorded must fail")
	}
	recs, err := ReadRecords(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Errorf("ledger holds %d records, want none: %+v", len(recs), recs)
	}
}

// Disk-full is the realistic way a close append fails for this component. The
// run is still open on disk, so it must stay closable for a retry.
func TestCloseWithFailedWriteCanBeRetried(t *testing.T) {
	l, path := testLedger(t)
	dir := t.TempDir()
	if err := l.Open(Run{RunID: "r", Owner: "o", Kind: KindSandbox, Path: dir}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	unblock := blockLedgerFile(t, path)
	if err := l.Close("r"); err == nil {
		t.Fatal("Close succeeded although the ledger was unwritable")
	}
	unblock()

	if err := l.Close("r"); err != nil {
		t.Fatalf("retried Close: %v", err)
	}
	if open := OpenEntries(readRecords(t, path)); len(open) != 0 {
		t.Errorf("run still open after a successful retry: %+v", open)
	}
}

// An agent session commonly outlives the command that opened its entry, so the
// close arrives from a different process with an empty in-memory map.
func TestCloseFromAnotherProcessUsesDurableOpen(t *testing.T) {
	opener, path := testLedger(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "base.bin"), 8192)
	if err := opener.Open(Run{RunID: "r", Owner: "sess", Kind: KindSandbox, Path: dir}); err != nil {
		t.Fatalf("Open: %v", err)
	}

	closer, err := New(path) // a fresh process: nothing in memory
	if err != nil {
		t.Fatal(err)
	}
	if err := closer.Close("r"); err != nil {
		t.Fatalf("Close from a second ledger: %v", err)
	}
	recs := readRecords(t, path)
	if len(recs) != 2 || recs[1].Op != OpClose {
		t.Fatalf("records = %+v, want open then close", recs)
	}
	if recs[1].Owner != "sess" || recs[1].Path != dir || recs[1].BaselineBytes != recs[0].BaselineBytes {
		t.Errorf("close lost the durable baseline: %+v", recs[1])
	}
	if err := closer.Close("r"); err == nil {
		t.Error("a second close of an already-closed run must fail")
	}
}

func TestConcurrentOpensAndClosesKeepEveryRecord(t *testing.T) {
	l, path := testLedger(t)
	const n = 32
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			id := fmt.Sprintf("run-%d", i)
			if err := l.Open(Run{RunID: id, Owner: "o", Kind: KindScratch, Path: dir}); err != nil {
				t.Errorf("Open %s: %v", id, err)
				return
			}
			if err := l.Close(id); err != nil {
				t.Errorf("Close %s: %v", id, err)
			}
		})
	}
	wg.Wait()
	recs := readRecords(t, path) // fails the test on any interleaved line
	if len(recs) != 2*n {
		t.Fatalf("got %d records, want %d", len(recs), 2*n)
	}
	if open := OpenEntries(recs); len(open) != 0 {
		t.Errorf("%d runs left open: every open must precede its close", len(open))
	}
}

// A failed measurement is an unknown size, not "nothing left". Running as root
// makes EACCES unreachable in tests; a path under a regular file fails lstat
// with ENOTDIR, which exercises the same non-ENOENT error branch.
func TestReconcileKeepsEntryItCannotMeasure(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain")
	writeFile(t, file, 10)
	unmeasurable := filepath.Join(file, "child")

	open := []Record{{Op: OpOpen, At: time.Now().Add(-2 * time.Hour), RunID: "r", Owner: "dead", Kind: KindSandbox, Path: unmeasurable}}
	if got := Reconcile(open, nil, time.Hour); len(got) != 0 {
		t.Fatalf("attributed bytes without evidence of owner termination: %+v", got)
	}
	leaks := Reconcile(open, func(string) bool { return false }, time.Hour)
	if len(leaks) != 1 {
		t.Fatalf("got %d leaks, want the unmeasurable entry kept", len(leaks))
	}
	if !leaks[0].Usage.Partial {
		t.Errorf("unmeasurable entry must be marked Partial: %+v", leaks[0])
	}
}

func TestClosedLeaksReportsBytesLeftByANormalClose(t *testing.T) {
	l, path := testLedger(t)
	dir := t.TempDir()
	if err := l.Open(Run{RunID: "leaky", Owner: "o", Kind: KindSandbox, Path: dir}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "left.bin"), 1<<20)
	if err := l.Close("leaky"); err != nil {
		t.Fatal(err)
	}

	recs := readRecords(t, path)
	if open := OpenEntries(recs); len(open) != 0 {
		t.Fatalf("closed run reported open: %+v", open)
	}
	leaks := ClosedLeaks(recs)
	if len(leaks) != 1 || leaks[0].RunID != "leaky" || leaks[0].LeakedBytes <= 0 {
		t.Fatalf("ClosedLeaks = %+v, want run leaky with bytes", leaks)
	}

	// Cleaned up afterwards: re-measured, so no longer reported.
	if err := os.Remove(filepath.Join(dir, "left.bin")); err != nil {
		t.Fatal(err)
	}
	if leaks := ClosedLeaks(recs); len(leaks) != 0 {
		t.Errorf("ClosedLeaks after cleanup = %+v, want none", leaks)
	}
}

func TestClosedLeaksChargesOnlyGrowthAndYieldsToALaterOpen(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "preexisting.bin"), 1<<20)
	base, err := Measure(dir)
	if err != nil {
		t.Fatal(err)
	}
	closeRec := Record{Op: OpClose, RunID: "r1", Path: dir, LeakedBytes: base.AllocatedBytes, BaselineBytes: base.AllocatedBytes}

	if leaks := ClosedLeaks([]Record{closeRec}); len(leaks) != 0 {
		t.Errorf("a run that only found pre-existing bytes must not be charged: %+v", leaks)
	}

	writeFile(t, filepath.Join(dir, "grown.bin"), 1<<20)
	leaks := ClosedLeaks([]Record{closeRec})
	if len(leaks) != 1 || leaks[0].LeakedBytes >= leaks[0].Usage.AllocatedBytes {
		t.Fatalf("want only growth beyond baseline charged, got %+v", leaks)
	}

	later := Record{Op: OpOpen, RunID: "r2", Path: dir}
	if leaks := ClosedLeaks([]Record{closeRec, later}); len(leaks) != 0 {
		t.Errorf("a later open of the same path supersedes the close: %+v", leaks)
	}
}
