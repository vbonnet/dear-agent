package diskledger

import (
	"os"
	"path/filepath"
	"time"
)

// RootBudget is a byte budget for a long-lived shared directory.
//
// Budgets exist because the shared caches are not owned by any single run, so
// the per-run ledger cannot charge them to anyone. Nobody allocates the shared
// GOCACHE; every run adds to it and no run is responsible for it. A budget is
// the "keep-storage" pattern (docker builder prune --keep-storage, kubelet
// image GC high/low watermark): the root is allowed to be large, but not
// unbounded, and crossing the line is a reportable condition rather than
// something only visible once the volume is full.
type RootBudget struct {
	Name        string
	Path        string
	BudgetBytes int64
}

// RootVerdict is the measured state of one budgeted root.
type RootVerdict struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	AllocatedBytes int64  `json:"allocated_bytes"`
	BudgetBytes    int64  `json:"budget_bytes"`
	OverBudget     bool   `json:"over_budget"`
	Missing        bool   `json:"missing,omitempty"`
	Partial        bool   `json:"partial,omitempty"`
}

// OverBy returns how many bytes the root exceeds its budget by, or 0.
func (v RootVerdict) OverBy() int64 {
	if !v.OverBudget {
		return 0
	}
	return v.AllocatedBytes - v.BudgetBytes
}

// EvaluateRoots measures each budgeted root.
//
// A missing root is never over budget: on a fresh host most of these paths do
// not exist yet, and alarming on absence would train the operator to ignore
// the alarm.
func EvaluateRoots(budgets []RootBudget) []RootVerdict {
	out := make([]RootVerdict, 0, len(budgets))
	for _, b := range budgets {
		u, err := Measure(b.Path)
		if err != nil {
			u.Partial = true
		}
		v := RootVerdict{
			Name: b.Name, Path: b.Path,
			AllocatedBytes: u.AllocatedBytes, BudgetBytes: b.BudgetBytes,
			Missing: u.Missing, Partial: u.Partial,
		}
		v.OverBudget = !u.Missing && b.BudgetBytes > 0 && u.AllocatedBytes > b.BudgetBytes
		out = append(out, v)
	}
	return out
}

// ReclaimStatus classifies the health of the reclaim path.
type ReclaimStatus string

const (
	// StatusUnknown means usage or root-specific reclaim evidence is incomplete.
	StatusUnknown ReclaimStatus = "unknown"
	// StatusOK means every root was accounted for and none is over budget.
	StatusOK ReclaimStatus = "ok"
	// StatusSilentGC means at least one root is over budget and NOTHING was
	// reclaimed in the window. This is the dead-man's-switch: a GC that
	// reports success while collecting nothing is indistinguishable from a
	// healthy idle host unless the over-budget condition is checked too.
	StatusSilentGC ReclaimStatus = "silent_gc"
	// StatusPressure means a root is over budget but the GC is demonstrably
	// reclaiming. The reaper works and is losing the race, which is a
	// different problem with a different fix.
	StatusPressure ReclaimStatus = "pressure"
)

// ReclaimHealth is the verdict on whether reclaim is actually happening.
type ReclaimHealth struct {
	Status          ReclaimStatus    `json:"status"`
	OverBudget      []RootVerdict    `json:"over_budget,omitempty"`
	ReclaimedByRoot map[string]int64 `json:"bytes_reclaimed_by_root,omitempty"`
	Window          time.Duration    `json:"window"`
	Detail          string           `json:"detail,omitempty"`
}

// Alarming reports whether this health state should raise an alarm.
func (h ReclaimHealth) Alarming() bool {
	return h.Status == StatusSilentGC || h.Status == StatusPressure || h.Status == StatusUnknown
}

// CheckReclaimHealth accepts measurements keyed by tracked root name for
// the same window. A root missing from the map has no measured result.
// In particular, the sandbox GC total is not evidence for a shared cache.
func CheckReclaimHealth(verdicts []RootVerdict, observed map[string]int64, window time.Duration) ReclaimHealth {
	h := ReclaimHealth{Status: StatusOK, Window: window, ReclaimedByRoot: make(map[string]int64)}
	var silent, incomplete bool
	for _, v := range verdicts {
		incomplete = incomplete || v.Partial
		if !v.OverBudget {
			continue
		}
		h.OverBudget = append(h.OverBudget, v)
		n, ok := observed[v.Name]
		if !ok || n < 0 {
			incomplete = true
			continue
		}
		h.ReclaimedByRoot[v.Name] = n
		silent = silent || n == 0
	}
	switch {
	case silent:
		h.Status = StatusSilentGC
		h.Detail = "an over-budget root has measured zero reclaim"
	case incomplete:
		h.Status = StatusUnknown
		h.Detail = "incomplete root measurement or missing reclaim evidence for an over-budget root"
	case len(h.OverBudget) > 0:
		h.Status = StatusPressure
		h.Detail = "every over-budget root has positive reclaim in the window"
	}
	return h
}

// Budget sizes. These are generous on purpose: the goal is to catch runaway
// growth, not to force a rebuild every day. A Go build cache that legitimately
// serves this repo sits in the low single-digit GiB; 10 GiB leaves ample slack
// while still catching the 44 GiB runaway that prompted this.
const (
	budgetGoCache    = 10 << 30
	budgetGoModCache = 8 << 30
	budgetLintCache  = 3 << 30
	budgetScratch    = 4 << 30
)

// DefaultRootBudgets returns the shared roots that leak on this host.
//
// Every path here was measured leaking and NONE of them were scanned by the
// pre-existing build-cache reaper, which only walked /tmp and TMPDIR. That gap
// is why the watchdog could report "0 reaped ... Status: OK" while the shared
// GOCACHE alone held 44 GiB.
//
// The lint and preflight scratch roots follow ${XDG_CACHE_HOME:-$HOME/.cache},
// the same resolution their producers use (scripts/preflight.sh,
// scripts/isolated-preflight.sh), so a host with a custom XDG_CACHE_HOME is
// measured where those scripts actually write.
func DefaultRootBudgets(home string) []RootBudget {
	return DefaultRootBudgetsFor(home, cacheRoot(home))
}

// DefaultRootBudgetsFor is DefaultRootBudgets with the cache root explicit.
func DefaultRootBudgetsFor(home, cache string) []RootBudget {
	return []RootBudget{
		// The macOS default GOCACHE. This is the one that hit 44 GiB.
		{Name: "gocache-darwin", Path: filepath.Join(home, "Library", "Caches", "go-build"), BudgetBytes: budgetGoCache},
		// What agm's tmux spawner actually exports to every agent session. The
		// spawner hard-codes $HOME/.cache/go-build (agm/internal/tmux), so this
		// root deliberately does not follow XDG_CACHE_HOME.
		{Name: "gocache-xdg", Path: filepath.Join(home, ".cache", "go-build"), BudgetBytes: budgetGoCache},
		{Name: "gomodcache", Path: filepath.Join(home, "go", "pkg", "mod"), BudgetBytes: budgetGoModCache},
		{Name: "golangci-lint", Path: filepath.Join(cache, "dear-agent", "golangci-lint"), BudgetBytes: budgetLintCache},
		// Where scripts/isolated-preflight.sh creates every run today.
		{Name: "preflight-tmp", Path: filepath.Join(cache, "dear-agent", "preflight-tmp"), BudgetBytes: budgetScratch},
		// Prior task preflight runs, still swept by disk-watchdog (DW-44).
		{Name: "preflight-runs", Path: filepath.Join(cache, "dear-agent", "preflight-runs"), BudgetBytes: budgetScratch},
	}
}

// cacheRoot resolves ${XDG_CACHE_HOME:-$HOME/.cache}. A relative
// XDG_CACHE_HOME is invalid per the XDG spec and is ignored.
func cacheRoot(home string) string {
	if x := os.Getenv("XDG_CACHE_HOME"); x != "" && filepath.IsAbs(x) {
		return x
	}
	return filepath.Join(home, ".cache")
}
