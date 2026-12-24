package mergeloop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
// holds across the separate processes launchd starts for each tick.
type MergeBudget struct {
	mu     sync.Mutex
	path   string
	repo   string
	merges []time.Time
}

// LoadMergeBudget reads (or initializes) the merge history for a repo. An empty
// path uses the default under the dear-agent state dir; a missing file is not
// an error.
func LoadMergeBudget(repo, path string) (*MergeBudget, error) {
	if path == "" {
		path = filepath.Join(StateDir(), "mergeloop-merges.json")
	}
	b := &MergeBudget{path: path, repo: repo}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return b, nil
		}
		return nil, fmt.Errorf("reading merge budget %s: %w", path, err)
	}
	var stored map[string][]time.Time
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parsing merge budget %s: %w", path, err)
	}
	b.merges = stored[repo]
	return b, nil
}

// CountSince returns how many merges were recorded at or after t.
func (b *MergeBudget) CountSince(t time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, m := range b.merges {
		if !m.Before(t) {
			n++
		}
	}
	return n
}

// Record notes one merge at now.
func (b *MergeBudget) Record(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.merges = append(b.merges, now)
}

// Release removes one entry recorded at t, returning an allowance that was
// reserved for a merge that never started.
func (b *MergeBudget) Release(t time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := len(b.merges) - 1; i >= 0; i-- {
		if b.merges[i].Equal(t) {
			b.merges = append(b.merges[:i], b.merges[i+1:]...)
			return
		}
	}
}

// Save prunes entries older than the window and persists the history
// atomically, preserving other repositories' entries.
func (b *MergeBudget) Save(now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.merges[:0]
	for _, m := range b.merges {
		if now.Sub(m) < mergeWindow {
			kept = append(kept, m)
		}
	}
	b.merges = kept
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return fmt.Errorf("creating merge budget dir: %w", err)
	}
	stored := map[string][]time.Time{}
	if data, err := os.ReadFile(b.path); err == nil && len(data) > 0 {
		if err := json.Unmarshal(data, &stored); err != nil {
			return fmt.Errorf("parsing existing merge budget %s: %w", b.path, err)
		}
	}
	stored[b.repo] = b.merges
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

// reserveMerge spends one daily allowance before a merge starts and persists
// it at once. It reports false when the history cannot be saved: a write that
// fails silently would let every later tick reuse the same allowance. A dry
// run, or a driver with no budget, reserves nothing and always proceeds.
func (d *Driver) reserveMerge(now time.Time) (time.Time, bool) {
	if d.Budget == nil || d.DryRun {
		return now, true
	}
	d.Budget.Record(now)
	if err := d.Budget.Save(now); err != nil {
		d.Budget.Release(now)
		d.audit(AuditEvent{Action: "merge_budget_save_error", Detail: err.Error()})
		return now, false
	}
	return now, true
}

// releaseMerge returns an allowance reserved for a merge that never started.
// A failed save here only over-counts, which errs toward holding.
func (d *Driver) releaseMerge(reserved, now time.Time) {
	if d.Budget == nil || d.DryRun {
		return
	}
	d.Budget.Release(reserved)
	d.saveMergeBudget(now)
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
