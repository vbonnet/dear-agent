package mergeloop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakePause struct {
	paused bool
	reason string
	err    error
}

func (f fakePause) Paused(context.Context) (bool, string, error) { return f.paused, f.reason, f.err }

func greenPR(n int) PR {
	return PR{Number: n, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}
}

// An engaged kill switch stops the tick before any action, including listing.
func TestTick_PausedPerformsNoAction(t *testing.T) {
	prs := []PR{greenPR(1), {Number: 2, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"}}
	reb, mer := &fakeRebaser{}, &fakeMerger{}
	var audits []AuditEvent
	d, _ := newTestDriver(t, prs, &Deps{Rebaser: reb, Merger: mer,
		Audit: func(e AuditEvent) { audits = append(audits, e) }})
	d.Pause = fakePause{paused: true, reason: "pause file present"}

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if !res.Paused || res.PauseReason != "pause file present" {
		t.Errorf("res.Paused=%v reason=%q, want paused with the switch's reason", res.Paused, res.PauseReason)
	}
	if len(reb.calls)+len(mer.calls) != 0 || res.OpenPRs != 0 {
		t.Errorf("paused tick acted: rebases=%v merges=%v open=%d", reb.calls, mer.calls, res.OpenPRs)
	}
	if !hasAction(audits, "paused") {
		t.Errorf("audit actions = %v, want a paused event", auditActions(audits))
	}
}

// A switch that cannot be read must stop the tick, never be read as "off".
func TestTick_UnreadableKillSwitchFailsClosed(t *testing.T) {
	mer := &fakeMerger{}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer})
	d.Pause = fakePause{err: errors.New("HTTP 502")}

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if !res.Paused || !strings.Contains(res.PauseReason, "failing closed") {
		t.Errorf("res = %+v, want a fail-closed pause", res)
	}
	if len(mer.calls) != 0 {
		t.Errorf("merged %v despite an unreadable kill switch", mer.calls)
	}
}

func TestFilePause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mergeloop.paused")
	fp := FilePause{Path: path}
	if paused, _, err := fp.Paused(context.Background()); paused || err != nil {
		t.Fatalf("absent file: paused=%v err=%v, want not paused", paused, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	paused, reason, err := fp.Paused(context.Background())
	if !paused || err != nil || !strings.Contains(reason, path) {
		t.Errorf("present file: paused=%v reason=%q err=%v", paused, reason, err)
	}
	if paused, _, _ := (FilePause{}).Paused(context.Background()); paused {
		t.Error("empty path must never pause")
	}
}

func TestAnyPause_FirstEngagedOrUnreadableWins(t *testing.T) {
	ctx := context.Background()
	if p, _, _ := (AnyPause{fakePause{}, nil, fakePause{}}).Paused(ctx); p {
		t.Error("no engaged source must not pause")
	}
	if p, r, _ := (AnyPause{fakePause{}, fakePause{paused: true, reason: "var"}}).Paused(ctx); !p || r != "var" {
		t.Errorf("engaged source: paused=%v reason=%q", p, r)
	}
	if _, _, err := (AnyPause{fakePause{err: errors.New("x")}, fakePause{}}).Paused(ctx); err == nil {
		t.Error("unreadable source must surface its error")
	}
}

// Only one merge starts per tick; the other green PRs are held, not escalated.
func TestTick_PerTickMergeCap(t *testing.T) {
	mer := &fakeMerger{}
	var audits []AuditEvent
	d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2), greenPR(3)}, &Deps{Merger: mer,
		Audit: func(e AuditEvent) { audits = append(audits, e) }})
	d.MaxMergesPerTick = 1
	d.StallThreshold = time.Nanosecond

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 1 || mer.calls[0] != 1 {
		t.Errorf("merger calls = %v, want [1]", mer.calls)
	}
	if res.Escalated != 0 || res.Stalled != 0 {
		t.Errorf("escalated=%d stalled=%d, want a held PR to be neither", res.Escalated, res.Stalled)
	}
	if !hasAction(audits, "merge_cap_held") {
		t.Errorf("audit actions = %v, want merge_cap_held", auditActions(audits))
	}
}

// The daily cap counts merges persisted by earlier ticks.
func TestTick_DailyMergeCapPersistsAcrossTicks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merges.json")
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	seed, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	seed.Record(now.Add(-25 * time.Hour)) // outside the window
	seed.Record(now.Add(-2 * time.Hour))
	seed.Record(now.Add(-1 * time.Hour))
	if err := seed.Save(now); err != nil {
		t.Fatal(err)
	}

	budget, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if got := budget.CountSince(now.Add(-24 * time.Hour)); got != 2 {
		t.Fatalf("CountSince = %d, want 2 (the 25h-old merge is pruned)", got)
	}

	mer := &fakeMerger{}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer})
	d.Budget, d.MaxMergesPerDay = budget, 3
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 1 {
		t.Fatalf("third merge of the day: calls = %v, want [1]", mer.calls)
	}

	reloaded, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	mer2 := &fakeMerger{}
	d2, _ := newTestDriver(t, []PR{greenPR(2)}, &Deps{Merger: mer2})
	d2.Budget, d2.MaxMergesPerDay = reloaded, 3
	if _, err := d2.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer2.calls) != 0 {
		t.Errorf("fourth merge of the day went ahead: calls = %v", mer2.calls)
	}
}

// A daily cap with nothing to count against must hold, not merge freely.
func TestTick_DailyCapWithoutBudgetFailsClosed(t *testing.T) {
	mer := &fakeMerger{}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer})
	d.MaxMergesPerDay = 10
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 0 {
		t.Errorf("merged %v with a daily cap and no merge history", mer.calls)
	}
}

// A dry run must not spend the real daily allowance.
func TestTick_DryRunDoesNotSpendMergeBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merges.json")
	budget, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: &fakeMerger{}})
	d.Budget, d.MaxMergesPerDay, d.DryRun = budget, 10, true
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := budget.CountSince(time.Time{}); got != 0 {
		t.Errorf("dry run recorded %d merges", got)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run wrote the merge budget file (stat err=%v)", err)
	}
}

type budgetPeekMerger struct {
	path    string
	counted []int
}

func (m *budgetPeekMerger) Merge(context.Context, string, int) error {
	b, err := LoadMergeBudget("owner/repo", m.path)
	if err != nil {
		return err
	}
	m.counted = append(m.counted, b.CountSince(time.Time{}))
	return nil
}

// The allowance is on disk before the merge starts, so a pass cancelled after
// the merge cannot hand the same allowance to the next tick.
func TestTick_MergeBudgetPersistedBeforeMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merges.json")
	budget, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	mer := &budgetPeekMerger{path: path}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer})
	d.Budget, d.MaxMergesPerDay = budget, 10
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.counted) != 1 || mer.counted[0] != 1 {
		t.Errorf("merges on disk while merging = %v, want [1]", mer.counted)
	}
}

// If the history cannot be saved, the merge does not start.
func TestTick_MergeBudgetSaveFailureHolds(t *testing.T) {
	dir := t.TempDir()
	budget, err := LoadMergeBudget("owner/repo", filepath.Join(dir, "merges.json"))
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	budget.path = filepath.Join(blocker, "merges.json")
	mer := &fakeMerger{}
	var audits []AuditEvent
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer,
		Audit: func(e AuditEvent) { audits = append(audits, e) }})
	d.Budget, d.MaxMergesPerDay = budget, 10
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 0 {
		t.Errorf("merged %v although the merge budget could not be saved", mer.calls)
	}
	if !hasAction(audits, "merge_budget_save_error") || !hasAction(audits, "merge_cap_held") {
		t.Errorf("audit actions = %v", auditActions(audits))
	}
	if got := budget.CountSince(time.Time{}); got != 0 {
		t.Errorf("unsaved reservation left %d entries in memory", got)
	}
}

// A merge error that may follow an accepted merge keeps the allowance spent,
// for the pass and for the day.
func TestTick_AmbiguousMergeErrorKeepsAllowance(t *testing.T) {
	budget, err := LoadMergeBudget("owner/repo", filepath.Join(t.TempDir(), "merges.json"))
	if err != nil {
		t.Fatal(err)
	}
	mer := &fakeMerger{err: errors.New("merge confirmation timed out")}
	d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2)}, &Deps{Merger: mer})
	d.Budget, d.MaxMergesPerDay, d.MaxMergesPerTick = budget, 10, 1
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 1 || mer.calls[0] != 1 {
		t.Errorf("merger calls = %v, want [1]", mer.calls)
	}
	if got := budget.CountSince(time.Time{}); got != 1 {
		t.Errorf("daily count = %d, want 1", got)
	}
}

// A not-ready refusal starts nothing, so the allowance goes back.
func TestTick_NotReadyRefusalReturnsAllowance(t *testing.T) {
	budget, err := LoadMergeBudget("owner/repo", filepath.Join(t.TempDir(), "merges.json"))
	if err != nil {
		t.Fatal(err)
	}
	mer := &fakeMerger{err: fmt.Errorf("%w: soak window", ErrNotReady)}
	d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2)}, &Deps{Merger: mer})
	d.Budget, d.MaxMergesPerDay, d.MaxMergesPerTick = budget, 10, 1
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 2 {
		t.Errorf("merger calls = %v, want both PRs tried", mer.calls)
	}
	if got := budget.CountSince(time.Time{}); got != 0 {
		t.Errorf("daily count = %d, want 0", got)
	}
}

// Two loops on the same repo (a `run` daemon and a manual `tick`) share one
// daily allowance: each reservation re-reads the file, so neither overwrites
// the other's.
func TestMergeBudget_ReserveSharedAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merges.json")
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	a, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Reserve(now, 2); err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	if err := b.Reserve(now.Add(time.Minute), 2); err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	if err := a.Reserve(now.Add(2*time.Minute), 2); !errors.Is(err, errDailyCapReached) {
		t.Fatalf("third reserve err = %v, want the daily cap", err)
	}
	if err := a.Save(now.Add(3 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	c, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.CountSince(now.Add(-time.Hour)); got != 2 {
		t.Errorf("merges on disk = %d, want 2 (a stale save must not drop the other loop's)", got)
	}
}

// An allowance one loop released stays released when another loop that read
// it earlier saves at the end of its tick.
func TestMergeBudget_SaveKeepsAnotherProcessRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merges.json")
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	a, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Reserve(now, 10); err != nil {
		t.Fatal(err)
	}
	b, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Release(now, now); err != nil {
		t.Fatal(err)
	}
	if err := b.Save(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	c, err := LoadMergeBudget("owner/repo", path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.CountSince(now.Add(-time.Hour)); got != 0 {
		t.Errorf("merges on disk = %d, want 0 (a stale save brought back a released allowance)", got)
	}
}

// A requested branch update stops safe-merge before any merge request, so the
// allowance goes back even though the error keeps its normal handling.
func TestTick_MergeNotStartedReturnsAllowance(t *testing.T) {
	budget, err := LoadMergeBudget("owner/repo", filepath.Join(t.TempDir(), "merges.json"))
	if err != nil {
		t.Fatal(err)
	}
	mer := &fakeMerger{err: fmt.Errorf("%w: branch update requested", ErrMergeNotStarted)}
	d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2)}, &Deps{Merger: mer})
	d.Budget, d.MaxMergesPerDay, d.MaxMergesPerTick = budget, 10, 1
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 2 {
		t.Errorf("merger calls = %v, want both PRs tried", mer.calls)
	}
	if got := budget.CountSince(time.Time{}); got != 0 {
		t.Errorf("daily count = %d, want 0", got)
	}
}
