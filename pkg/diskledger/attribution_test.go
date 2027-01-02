package diskledger

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordedAndReconciledGrowthAgree(t *testing.T) {
	for _, grow := range []bool{false, true} {
		name := "unchanged"
		if grow {
			name = "growth"
		}
		t.Run(name, func(t *testing.T) {
			l, path := testLedger(t)
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "old"), 1<<20)
			if err := l.Open(Run{RunID: "one", Owner: "old session", Kind: KindScratch, Path: dir}); err != nil {
				t.Fatal(err)
			}
			entries, err := ReadRecords(path)
			if err != nil || len(entries) != 1 || entries[0].Usage.AllocatedBytes == 0 {
				t.Fatalf("missing opening measurement: %+v, %v", entries, err)
			}
			if grow {
				writeFile(t, filepath.Join(dir, "new"), 2<<20)
			}
			orphaned := Reconcile(OpenEntries(entries), func(string) bool { return false }, 0)
			if err := l.Close("one"); err != nil {
				t.Fatal(err)
			}
			entries, err = ReadRecords(path)
			if err != nil || len(entries) != 2 {
				t.Fatalf("close: %+v, %v", entries, err)
			}
			want := entries[1].Usage.AllocatedBytes - entries[0].Usage.AllocatedBytes
			if grow && want <= 0 {
				t.Fatal("fixture did not grow")
			}
			if got := entries[1].LeakedBytes; got != want {
				t.Errorf("close charged %d, want growth %d", got, want)
			}
			for name, leaks := range map[string][]Record{"orphan": orphaned, "closed": ClosedLeaks(entries)} {
				if want == 0 && len(leaks) == 0 {
					continue
				}
				if want == 0 || len(leaks) != 1 || leaks[0].LeakedBytes != want {
					t.Errorf("%s attributed %+v, want only growth %d", name, leaks, want)
				}
			}
		})
	}
}

func TestPartialRootCannotProduceHealthyVerdict(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, 64)
	budgets := []RootBudget{{Name: "cache", Path: filepath.Join(file, "child"), BudgetBytes: 1024}}
	roots := EvaluateRoots(budgets)
	if len(roots) != 1 || !roots[0].Partial {
		t.Fatalf("expected a failed measurement, got %+v", roots)
	}
	for _, reclaimed := range []int64{0, 2048} {
		health := CheckReclaimHealth(roots, map[string]int64{"cache": reclaimed}, time.Hour)
		if health.Status != "unknown" || !health.Alarming() {
			t.Errorf("unreadable cache reported %+v", health)
		}
	}
}
