package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/diskledger"
)

func TestExitForSilentGCIsDown(t *testing.T) {
	h := diskledger.ReclaimHealth{Status: diskledger.StatusSilentGC}
	if got := exitFor(h, nil); got != exitDown {
		t.Errorf("exitFor(silent_gc) = %d, want %d", got, exitDown)
	}
}

func TestExitForPressureIsDegraded(t *testing.T) {
	h := diskledger.ReclaimHealth{Status: diskledger.StatusPressure}
	if got := exitFor(h, nil); got != exitDegraded {
		t.Errorf("exitFor(pressure) = %d, want %d", got, exitDegraded)
	}
}

func TestExitForLeaksIsDegradedEvenWhenRootsAreFine(t *testing.T) {
	h := diskledger.ReclaimHealth{Status: diskledger.StatusOK}
	leaks := []diskledger.Record{{RunID: "r", LeakedBytes: 1 << 20}}
	if got := exitFor(h, leaks); got != exitDegraded {
		t.Errorf("exitFor(ok + leaks) = %d, want %d", got, exitDegraded)
	}
}

func TestExitForCleanIsHealthy(t *testing.T) {
	h := diskledger.ReclaimHealth{Status: diskledger.StatusOK}
	if got := exitFor(h, nil); got != exitHealthy {
		t.Errorf("exitFor(ok) = %d, want %d", got, exitHealthy)
	}
}

// An absent gc.jsonl must read as "reclaimed nothing", not as "reclaim is
// fine". Assuming success from a missing log is how a dead collector stays
// invisible.
func TestReclaimedFromMissingGCLogIsZero(t *testing.T) {
	if got := reclaimedFromGCLog("/nonexistent/gc.jsonl", time.Hour); got != 0 {
		t.Errorf("reclaimedFromGCLog(missing) = %d, want 0", got)
	}
}

// A run that closed normally while leaving bytes behind has no open entry
// left, so a report built from open-entry reconciliation alone called it
// healthy. The close record is the evidence and must reach the report.
func TestRunReportsLeakLeftByANormalClose(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no budgeted roots exist: budgets are healthy
	t.Setenv("XDG_CACHE_HOME", "")
	ledgerPath := filepath.Join(t.TempDir(), "diskledger.jsonl")
	l, err := diskledger.New(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	sandbox := t.TempDir()
	if err := l.Open(diskledger.Run{RunID: "leaky", Owner: "sess", Kind: diskledger.KindSandbox, Path: sandbox}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sandbox, "left.bin"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Close("leaky"); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code, err := run([]string{"--json", "--ledger", ledgerPath, "--bytes-reclaimed", "0"}, &out, &errOut)
	if err != nil {
		t.Fatalf("run: %v (stderr %s)", err, errOut.String())
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out.String())
	}
	if code != exitDegraded || len(rep.Leaks) != 1 || rep.Leaks[0].RunID != "leaky" {
		t.Fatalf("exit=%d leaks=%+v, want exit %d with run leaky reported", code, rep.Leaks, exitDegraded)
	}
}
