package mergeloop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Default merge-rate caps. They bound the blast radius of an autonomous loop:
// one merge per tick keeps each change observable on main before the next one
// lands (under strict up-to-date checks the rest go behind anyway), and a daily
// ceiling stops a misclassifying loop from landing a whole queue unattended.
const (
	DefaultMaxMergesPerTick = 1
	DefaultMaxMergesPerDay  = 10
)

// mergeWindow is the rolling window the daily cap counts over.
const mergeWindow = 24 * time.Hour

// MergeBudget persists the times of recent autonomous merges so the daily cap
// holds across the separate processes launchd starts for each tick, and across
// a `run` daemon and a manual `tick` on the same repo. Reserve and Release
// re-read the file under an exclusive lock, so one process never overwrites
// another's reservations.
type MergeBudget struct {
	mu     sync.Mutex
	path   string
	repo   string
	merges []time.Time
	// pending holds entries added with Record and not yet saved. Save
	// persists only these, so it never writes back a stale copy of what
	// another process has since released.
	pending []time.Time
}

// LoadMergeBudget reads (or initializes) the merge history for a repo. An empty
// path uses the default under the dear-agent state dir; a missing file is not
// an error.
func LoadMergeBudget(repo, path string) (*MergeBudget, error) {
	if path == "" {
		path = filepath.Join(StateDir(), "mergeloop-merges.json")
	}
	b := &MergeBudget{path: path, repo: repo}
	stored, err := b.readAll()
	if err != nil {
		return nil, err
	}
	b.merges = stored[repo]
	return b, nil
}

// readAll returns every repository's history from disk; a missing file is an
// empty history.
func (b *MergeBudget) readAll() (map[string][]time.Time, error) {
	stored := map[string][]time.Time{}
	data, err := os.ReadFile(b.path)
	if err != nil {
		if os.IsNotExist(err) {
			return stored, nil
		}
		return nil, fmt.Errorf("reading merge budget %s: %w", b.path, err)
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parsing merge budget %s: %w", b.path, err)
	}
	return stored, nil
}

// writeAll persists every repository's history atomically.
func (b *MergeBudget) writeAll(stored map[string][]time.Time) error {
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return fmt.Errorf("creating merge budget dir: %w", err)
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling merge budget: %w", err)
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("writing merge budget: %w", err)
	}
	if err := os.Rename(tmp, b.path); err != nil {
		return fmt.Errorf("renaming merge budget: %w", err)
	}
	return nil
}

// update runs fn on this repo's on-disk history under the interprocess lock
// and writes the result back, pruned to the window. The in-memory copy then
// mirrors disk.
func (b *MergeBudget) update(now time.Time, fn func([]time.Time) ([]time.Time, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	unlock, err := lockFile(b.path + ".lock")
	if err != nil {
		return fmt.Errorf("locking merge budget: %w", err)
	}
	defer unlock()
	stored, err := b.readAll()
	if err != nil {
		return err
	}
	merges, err := fn(stored[b.repo])
	if err != nil {
		return err
	}
	cutoff := now.Add(-mergeWindow)
	var kept []time.Time
	for _, m := range merges {
		if !m.Before(cutoff) {
			kept = append(kept, m)
		}
	}
	stored[b.repo] = kept
	if err := b.writeAll(stored); err != nil {
		return err
	}
	b.merges = kept
	return nil
}

// errDailyCapReached is returned by Reserve when the window is already full.
var errDailyCapReached = fmt.Errorf("daily merge cap reached")

// Reserve atomically checks the rolling window against max (0 means no cap)
// and, if there is room, records one merge at now and persists it.
func (b *MergeBudget) Reserve(now time.Time, maxPerDay int) error {
	return b.update(now, func(merges []time.Time) ([]time.Time, error) {
		if maxPerDay > 0 && countSince(merges, now.Add(-mergeWindow)) >= maxPerDay {
			return nil, errDailyCapReached
		}
		return append(merges, now), nil
	})
}

// Release removes one entry recorded at t and persists the result, returning
// an allowance that was reserved for a merge that never started.
func (b *MergeBudget) Release(t, now time.Time) error {
	return b.update(now, func(merges []time.Time) ([]time.Time, error) {
		for i, m := range slices.Backward(merges) {
			if m.Equal(t) {
				return slices.Delete(merges, i, i+1), nil
			}
		}
		return merges, nil
	})
}

// CountSince returns how many merges were recorded at or after t, as of the
// last read or write of this budget.
func (b *MergeBudget) CountSince(t time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return countSince(b.merges, t)
}

func countSince(merges []time.Time, t time.Time) int {
	n := 0
	for _, m := range merges {
		if !m.Before(t) {
			n++
		}
	}
	return n
}

// Record notes one merge at now; Save persists it. Tests and seeding use it;
// the driver reserves through Reserve, which persists at once.
func (b *MergeBudget) Record(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.merges = append(b.merges, now)
	b.pending = append(b.pending, now)
}

// Save adds the entries recorded since the last save to the on-disk history
// under the lock and prunes entries older than the window, preserving other
// repositories' entries and other processes' changes. It never writes back
// entries it only read, so an allowance another process released stays
// released.
func (b *MergeBudget) Save(now time.Time) error {
	b.mu.Lock()
	mine := b.pending
	b.mu.Unlock()
	err := b.update(now, func(onDisk []time.Time) ([]time.Time, error) {
		return append(onDisk, mine...), nil
	})
	if err == nil {
		b.mu.Lock()
		b.pending = b.pending[len(mine):]
		b.mu.Unlock()
	}
	return err
}

// mergeCapHeld reports whether a green PR must wait because this tick or the
// rolling day has already used its merge allowance. A zero cap means no cap.
// A daily cap with no budget to count against fails closed.
func (d *Driver) mergeCapHeld(now time.Time, res *TickResult) (bool, string) {
	if d.MaxMergesPerTick > 0 && res.MergeAttempts >= d.MaxMergesPerTick {
		return true, fmt.Sprintf("per-tick merge cap %d reached", d.MaxMergesPerTick)
	}
	if d.MaxMergesPerDay > 0 {
		if d.Budget == nil {
			return true, "daily merge cap set but no merge history is available"
		}
		if n := d.Budget.CountSince(now.Add(-mergeWindow)); n >= d.MaxMergesPerDay {
			return true, fmt.Sprintf("daily merge cap %d reached (%d in the last 24h)", d.MaxMergesPerDay, n)
		}
	}
	return false, ""
}

// reserveMerge spends one daily allowance before a merge starts: it re-reads
// the shared history under a lock, checks the daily cap against it and saves
// the reservation in one step. It reports false, with the reason, when the cap
// is reached or the history cannot be saved, because a write that fails
// silently would let every later tick reuse the same allowance. A dry run, or
// a driver with no budget, reserves nothing and always proceeds.
func (d *Driver) reserveMerge(now time.Time) (time.Time, bool, string) {
	if d.Budget == nil || d.DryRun {
		return now, true, ""
	}
	if err := d.Budget.Reserve(now, d.MaxMergesPerDay); err != nil {
		if errors.Is(err, errDailyCapReached) {
			return now, false, fmt.Sprintf("daily merge cap %d reached", d.MaxMergesPerDay)
		}
		d.audit(AuditEvent{Action: "merge_budget_save_error", Detail: err.Error()})
		return now, false, "merge budget could not be saved, failing closed"
	}
	return now, true, ""
}

// releaseMerge returns an allowance reserved for a merge that never started.
// A failed save here only over-counts, which errs toward holding.
func (d *Driver) releaseMerge(reserved, now time.Time) {
	if d.Budget == nil || d.DryRun {
		return
	}
	if err := d.Budget.Release(reserved, now); err != nil {
		d.audit(AuditEvent{Action: "merge_budget_save_error", Detail: err.Error()})
	}
}

// saveMergeBudget persists the daily merge history after a real tick.
func (d *Driver) saveMergeBudget(now time.Time) {
	if d.Budget == nil || d.DryRun {
		return
	}
	if err := d.Budget.Save(now); err != nil {
		d.audit(AuditEvent{Action: "merge_budget_save_error", Detail: err.Error()})
	}
}
