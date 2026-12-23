package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// A gc.jsonl entry dated ahead of the host clock satisfies "after the window
// cutoff" forever, so a single record written under a bad clock would keep
// suppressing silent_gc until that future time arrives. Only entries within
// the clock-skew tolerance of now may count as reclaim evidence.
func TestReclaimedFromGCLogRejectsFutureDatedEntries(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "gc.jsonl")
	lines := []string{
		fmt.Sprintf(`{"timestamp":%q,"bytes_reclaimed":1}`, now.Add(-time.Hour).Format(time.RFC3339)),
		fmt.Sprintf(`{"timestamp":%q,"bytes_reclaimed":10}`, now.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"timestamp":%q,"bytes_reclaimed":100}`, now.Add(48*time.Hour).Format(time.RFC3339)),
		fmt.Sprintf(`{"timestamp":%q,"bytes_reclaimed":1000}`, now.Add(-48*time.Hour).Format(time.RFC3339)),
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 1 (inside the window) + 10 (ahead, but within skew tolerance). The
	// 48h-future and 48h-past entries are both outside the evidence window.
	if got := reclaimedFromGCLogAt(path, 24*time.Hour, now); got != 11 {
		t.Errorf("reclaimedFromGCLogAt = %d, want 11 (future-dated entry must not count)", got)
	}
}

// The text report is what the scheduled launchd job logs. When leaks drive
// the exit code to degraded while every root is within budget, the closing
// Status line must not read "ok": that is the "Status: OK" over a real problem
// this command exists to prevent.
func TestWriteTextStatusReflectsLeaks(t *testing.T) {
	rep := report{
		Health: diskledger.ReclaimHealth{Status: diskledger.StatusOK, Window: time.Hour},
		Leaks:  []diskledger.Record{{RunID: "r1", Owner: "o", LeakedBytes: 1 << 30, Path: "/x"}},
	}
	rep.Exit = exitFor(rep.Health, rep.Leaks)

	var buf bytes.Buffer
	writeText(&buf, rep)
	out := buf.String()
	if strings.Contains(out, "Status: ok") {
		t.Fatalf("text report says Status: ok while leaks make the run degraded:\n%s", out)
	}
	if !strings.Contains(out, "Status: leaks") || !strings.Contains(out, "1 attributable leak(s)") {
		t.Fatalf("text report does not surface the leak verdict:\n%s", out)
	}
}

// Without leaks the Status line is unchanged: the reclaim verdict.
func TestWriteTextStatusWithoutLeaksIsReclaimVerdict(t *testing.T) {
	rep := report{Health: diskledger.ReclaimHealth{Status: diskledger.StatusOK, Window: time.Hour}}
	var buf bytes.Buffer
	writeText(&buf, rep)
	if !strings.Contains(buf.String(), "Status: ok\n") {
		t.Fatalf("clean report should end with Status: ok, got:\n%s", buf.String())
	}
}
