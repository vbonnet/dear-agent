package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/vbonnet/dear-agent/pkg/vroom/supervisor"
)

// The canonical Go build cache is a different failure from an abandoned one,
// and the watchdog only had a fix for the abandoned kind.
//
// On 2026-09-04 the host reached 97% used with 12 GiB free and writes failing.
// The dominant consumer was the canonical GOCACHE at 48 GB, grown by a Codex
// desktop re-run of `make test-bdd` (`go test ./test/bdd/...`). A human ran
// `go clean -cache` and reclaimed ~44 GiB. The watchdog reclaimed nothing,
// because reapAbandonedBuildCaches scans /tmp and $TMPDIR for caches nobody
// owns any more, and the canonical cache is neither: it lives under
// os.UserCacheDir, and every build touches it, so an age gate can never fire.
//
// Two consequences shape this file.
//
// The gate is size, not age. A cache is not stale, it is oversized, and the
// budget is the only thing that distinguishes "warm" from "the reason writes
// fail".
//
// The trim runs only under disk pressure. Everything here is regenerable at
// the cost of rebuild time, so spending that cost on a healthy host is a pure
// loss; measuring alone means walking hundreds of thousands of files. Under
// pressure the trade inverts completely.
//
// Deletion safety is inherited wholesale from isGoBuildCacheRoot: a directory
// is emptied only when every top-level entry is a hex shard or known cache
// furniture and every sampled shard holds nothing but content-addressed
// entries. That proof is what keeps a mis-set GOCACHE pointing at a worktree
// from costing anyone their source.
//
// Unlike the abandoned-cache reaper, there is deliberately no liveness gate.
// A concurrent build almost always holds this cache open, so requiring an idle
// directory would mean never firing on the host that needs it. Removing an
// entry under a running build is a cache miss, not a corruption, because the
// cache is content-addressed. The shard directories are the exception: Go
// creates all 256 once, when it opens the cache, and does not recreate them, so
// the trim removes only the entries inside each shard and leaves every shard
// directory in place (see trimCacheShards).

// canonicalCacheConfig parameterises one trim pass. The seams exist so the
// policy is testable without real deletions.
type canonicalCacheConfig struct {
	// Dirs are canonical cache roots (GOCACHE, GOLANGCI_LINT_CACHE).
	Dirs []string
	// MaxBytes is the size budget. A cache at or under it is left alone.
	MaxBytes int64
	// Trim distinguishes a real pass from a --dry-run measurement.
	Trim bool

	sizeOf func(path string) int64
	// measure sizes one shard for the budget decision and reports any I/O
	// error. A shard that cannot be walked must not count as zero bytes: that
	// would let an unreadable, over-budget cache pass as within budget with
	// Errors empty, leaving the admission brake disengaged (DW-62).
	measure func(path string) (int64, error)
	remove  func(path string) error
}

func (c canonicalCacheConfig) withDefaults() canonicalCacheConfig {
	if c.measure == nil {
		if c.sizeOf != nil {
			sizeOf := c.sizeOf
			c.measure = func(p string) (int64, error) { return sizeOf(p), nil }
		} else {
			c.measure = dirBytesStrict
		}
	}
	if c.sizeOf == nil {
		c.sizeOf = dirBytes
	}
	if c.remove == nil {
		c.remove = os.RemoveAll
	}
	return c
}

// canonicalCacheTrimResult is one pass's outcome, shaped for the watchdog's
// JSON report and its decision-trail record.
//
// Skipped is keyed by path so a pass that reclaims nothing still says exactly
// why. A silent zero is indistinguishable from a host with nothing to reclaim,
// and that ambiguity is what let the disk fill repeatedly while every tick
// printed "Status: OK".
type canonicalCacheTrimResult struct {
	Scanned int      `json:"scanned"`
	Trimmed []string `json:"trimmed,omitempty"`
	// BytesReclaimed retains the legacy logical estimate from shard file lengths.
	// Shared inodes and clones can leave those same blocks allocated.
	BytesReclaimed int64 `json:"bytes_reclaimed"`
	// VolumeSpace records signed changes or a measurement error per attempted root.
	VolumeSpace map[string]volumeReceipt `json:"volume_space,omitempty"`
	// BytesReclaimable is what a non-dry-run pass would have deleted.
	BytesReclaimable int64             `json:"bytes_reclaimable,omitempty"`
	Skipped          map[string]string `json:"skipped,omitempty"`
	Errors           map[string]string `json:"errors,omitempty"`
}

// trimCanonicalCaches empties every configured cache root that is both
// provably a Go-style build cache and over its size budget.
//
// Only the entries inside each shard are removed. The shard directories, the
// root and its furniture (README, trim.txt, a fuzz corpus) all survive, so a
// concurrent build finds every directory it already opened.
//
// A configured path that exists but cannot even be read to run the proof is an
// error, not a skip: the dominant consumer on the host went unmeasured and
// unreclaimed, and a skip would let a successful worktree sweep leave the
// admission brake disengaged as if the disk had been remediated.
func trimCanonicalCaches(cfg canonicalCacheConfig) canonicalCacheTrimResult {
	if canonicalCacheTrimGuard != nil {
		canonicalCacheTrimGuard(cfg.Dirs)
	}
	g := cfg.withDefaults()
	res := canonicalCacheTrimResult{Skipped: map[string]string{}, Errors: map[string]string{}}

	// The budget belongs to the CONFIGURED path, not to each root discovered
	// under it. Applying it per root let a per-checkout lint-cache hierarchy
	// hold the full budget once per checkout, so any number of individually
	// in-budget caches could add up without ever being trimmed, which is the
	// unbounded growth the budget exists to stop.
	for _, group := range expandCacheRoots(cfg.Dirs) {
		var measured []cacheMeasurement
		var total int64
		for _, dir := range group.roots {
			res.Scanned++
			if !isGoBuildCacheRoot(dir) {
				// Nothing is deleted either way. A missing path, a non-directory,
				// one we do not own, or a real directory holding real work is an
				// ordinary skip; a root we could not read is a failed remediation.
				if rerr := cacheRootReadError(dir); rerr != nil {
					res.Errors[dir] = fmt.Sprintf("cannot read cache root to prove it: %v", rerr)
					continue
				}
				res.Skipped[dir] = "not a proven Go build cache root"
				continue
			}
			m, ok := measureRemovable(dir, g)
			if !ok {
				res.Skipped[dir] = "cache root became unreadable while measuring it"
				continue
			}
			for shard, merr := range m.errs {
				res.Errors[shard] = fmt.Sprintf("cannot measure shard, size is a lower bound: %v", merr)
			}
			measured = append(measured, m)
			total += m.total
		}
		if len(measured) == 0 {
			continue
		}
		if total <= cfg.MaxBytes {
			for _, m := range measured {
				res.Skipped[m.root] = fmt.Sprintf(
					"within budget (%.1f GiB removable under %s <= %.1f GiB)",
					gib(total), group.configured, gib(cfg.MaxBytes))
			}
			continue
		}
		if !g.Trim {
			for _, m := range measured {
				res.Skipped[m.root] = fmt.Sprintf("dry run (%.1f GiB over budget)",
					gib(total-cfg.MaxBytes))
				res.BytesReclaimable += m.total
			}
			continue
		}
		if res.VolumeSpace == nil {
			res.VolumeSpace = make(map[string]volumeReceipt, len(measured))
		}
		for _, m := range measured {
			res.VolumeSpace[m.root] = trimWithVolumeReceipt(m, g, &res)
			res.Trimmed = append(res.Trimmed, m.root)
		}
	}
	sort.Strings(res.Trimmed)
	return res
}

// canonicalCacheTrimGuard, when set, sees every configured path before a trim
// pass reads or deletes anything. Production leaves it nil. The package's
// TestMain sets it to panic on any path overlapping the host's real Go caches,
// so a test that forces a breach can never empty a developer's or CI runner's
// actual GOCACHE.
var canonicalCacheTrimGuard func(dirs []string)

// cacheRootReadError reports the I/O failure that kept dir from being read for
// the structural proof, or nil when dir was readable or is simply not a cache
// this watchdog owns: absent (the default lint-cache paths often are), not a
// directory, or owned by another user. Those are configuration facts, not
// remediation failures, and must not latch the admission brake on every tick.
func cacheRootReadError(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
	if !info.IsDir() || !isOwner(info, int64(os.Geteuid())) {
		return nil
	}
	entries, err := readCacheDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := entryReadError(e); err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
	}
	// The root read cleanly, but the proof also reads a sample of shards. A
	// shard the proof could not read is the same remediation failure as an
	// unreadable root (DW-61): foreign content stays an ordinary skip, an I/O
	// fault does not.
	shards, _, ok := cacheShards(dir)
	if !ok || len(shards) < minHexShards {
		return nil
	}
	for _, shard := range sampledShards(shards) {
		if err := shardReadError(shard); err != nil {
			return fmt.Errorf("shard %s: %w", filepath.Base(shard), err)
		}
	}
	return nil
}

// shardReadError repeats every read the structural proof makes inside one
// shard, its listing, each entry's metadata, and each executable-cache
// directory with its entries, and returns the first I/O failure. An entry
// that vanished mid-read is a concurrent build's ordinary churn, not a fault.
func shardReadError(shard string) error {
	entries, err := readCacheDir(shard)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := entryReadError(e); err != nil {
			return err
		}
		if !e.IsDir() || !strings.HasSuffix(e.Name(), "-d") {
			continue
		}
		execEntries, err := readCacheDir(filepath.Join(shard, e.Name()))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
		for _, ee := range execEntries {
			if err := entryReadError(ee); err != nil {
				return fmt.Errorf("%s: %w", e.Name(), err)
			}
		}
	}
	return nil
}

func entryReadError(e os.DirEntry) error {
	if _, err := e.Info(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readCacheDir lists a cache root for the structural proof and for
// cacheRootReadError. It is a variable only so a test can inject the I/O
// fault a permission bit cannot produce for root (DW-61); production never
// reassigns it.
var readCacheDir = os.ReadDir

// cacheMeasurement is one root measured once.
//
// The budget decision, the dry-run reclaimable figure, and the post-deletion
// accounting all read from this single pass. The trim used to walk the whole
// root for the budget and then walk every shard again to total the deletion,
// so a cache of several hundred thousand files paid for two full metadata
// passes before the first byte came back, during the emergency the trim
// exists to end.
type cacheMeasurement struct {
	root   string
	shards []string
	sizes  map[string]int64
	// total counts only bytes this trim can actually remove. Preserved
	// furniture, including a fuzz corpus, is not reclaimable, so counting it
	// toward the budget would let a corpus push an in-budget cache over the
	// line and wipe newly warmed shards on every breached tick without ever
	// bringing the measured size down.
	total int64 // errs holds shards whose size could not be fully read. Their bytes are a
	// lower bound, so the pass reports each one as an error.
	errs map[string]error
}

// measureRemovable walks each shard of dir exactly once.
func measureRemovable(dir string, g canonicalCacheConfig) (cacheMeasurement, bool) {
	shards, _, ok := cacheShards(dir)
	if !ok {
		return cacheMeasurement{}, false
	}
	m := cacheMeasurement{root: dir, shards: shards, sizes: make(map[string]int64, len(shards))}
	for _, shard := range shards {
		size, err := g.measure(shard)
		if err != nil {
			if m.errs == nil {
				m.errs = map[string]error{}
			}
			m.errs[shard] = err
		}
		m.sizes[shard] = size
		m.total += size
	}
	return m, true
}

// dirBytesStrict is dirBytes for the budget decision: it returns the first
// I/O error it meets instead of skipping it, so a partial sum is never taken
// for the whole. An entry that vanished mid-walk is skipped, not an error.
func dirBytesStrict(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		// An entry Go's own cache cleanup removed after the listing is churn,
		// not a fault: it holds no bytes and needs no remediation.
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if errors.Is(ierr, fs.ErrNotExist) {
			return nil
		}
		if ierr != nil {
			return ierr
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// trimCacheShards estimates the logical size removed from measured shards.
// An incomplete deletion can only contribute a nonnegative net reduction.
//
// The shard directories themselves survive. Go creates all 256 once, when it
// opens the cache, and later writes entries into them without recreating the
// parent, so removing a shard under a concurrent build turns a cache miss,
// which this trim is allowed to cause, into an ENOENT that some build paths
// propagate as a failure. Go's own cache trimming removes entries and keeps
// the shards.
func trimCacheShards(m cacheMeasurement, g canonicalCacheConfig, res *canonicalCacheTrimResult) int64 {
	var reclaimed int64
	for _, shard := range m.shards {
		before := m.sizes[shard]
		if err := emptyShard(shard, g); err != nil {
			res.Errors[shard] = err.Error()
			reclaimed += max(int64(0), before-g.sizeOf(shard))
			continue
		}
		reclaimed += before
	}
	return reclaimed
}

// emptyShard removes every entry in shard, leaving the directory itself.
func emptyShard(shard string, g canonicalCacheConfig) error {
	entries, err := os.ReadDir(shard)
	if err != nil {
		return err
	}
	var firstErr error
	for _, e := range entries {
		if rerr := g.remove(filepath.Join(shard, e.Name())); rerr != nil && firstErr == nil {
			firstErr = rerr
		}
	}
	return firstErr
}

func gib(b int64) float64 { return float64(b) / (1 << 30) }

// humanBytes renders a reclaim figure in a unit that shows it. "0.0 GiB" for a
// real 900 MiB reclaim reads as "reclaimed nothing", which is the exact
// ambiguity this watchdog keeps getting caught by.
func humanBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// defaultGoCacheDirs names the canonical caches this host actually writes.
//
// GOCACHE and GOLANGCI_LINT_CACHE are read from the environment when set, so a
// relocated cache is still covered, and fall back to the conventional
// locations under os.UserCacheDir, which is where the 48 GB that filled the
// disk was sitting, outside every scan root the watchdog had.
func defaultGoCacheDirs() string {
	var dirs []string
	add := func(dir string) {
		if dir = strings.TrimSpace(dir); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	cacheHome, err := os.UserCacheDir()
	if goCache := os.Getenv("GOCACHE"); goCache != "" {
		add(goCache)
	} else {
		// os.Getenv cannot see a GOCACHE persisted with `go env -w`, and the
		// launchd job passes only PATH, HOME and DOLT_PORT, so it cannot see a
		// shell-only override either. `go env GOCACHE` reports the effective
		// setting, which is the cache Go actually writes. The conventional
		// location stays as the fallback for a host with no usable toolchain.
		if effective := effectiveGoCache(); effective != "" {
			add(effective)
		} else if err == nil {
			add(filepath.Join(cacheHome, "go-build"))
		}
	}
	if lintCache := os.Getenv("GOLANGCI_LINT_CACHE"); lintCache != "" {
		add(lintCache)
	} else if err == nil {
		add(filepath.Join(cacheHome, "golangci-lint"))
		// scripts/preflight.sh keys the lint cache on the checkout:
		// ${XDG_CACHE_HOME:-$HOME/.cache}/dear-agent/golangci-lint/<cksum>.
		// The launchd job sets no GOLANGCI_LINT_CACHE, so without this the
		// watchdog fell back to ~/.cache/golangci-lint, a path that does not
		// normally exist on this host, and the caches preflight actually
		// grows stayed unreachable during disk pressure. This names the
		// parent; expandCacheRoots finds the per-worktree roots under it.
		add(filepath.Join(xdgCacheHome(cacheHome), "dear-agent", "golangci-lint"))
	}
	return strings.Join(dirs, ",")
}

// defaultGoCacheMaxGB is the canonical cache's size budget.
//
// Twenty GiB is comfortably more than a full build of every module here needs
// and well under the point where the cache alone can exhaust the disk. The
// cache that triggered this was 48 GB.
const defaultGoCacheMaxGB = 20

// trimOversizedCanonicalCaches runs one trim pass for a watchdog tick.
//
// It returns nil when the trim is disabled or the tick is not breached, so the
// report and the JSON stay silent about work that did not happen, and so a
// healthy host never pays for the walk.
func trimOversizedCanonicalCaches(cfg config, breached bool) *canonicalCacheTrimResult {
	if strings.TrimSpace(cfg.goCacheDirs) == "" || !breached {
		return nil
	}
	var dirs []string
	seen := map[string]bool{}
	for d := range strings.SplitSeq(cfg.goCacheDirs, ",") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		// Dedup after resolving symlinks so a cache reachable by two spellings
		// is neither walked nor counted twice.
		key := d
		if resolved, err := filepath.EvalSymlinks(d); err == nil {
			key = resolved
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		dirs = append(dirs, d)
	}
	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs:     dirs,
		MaxBytes: cfg.goCacheMaxBytes,
		Trim:     !cfg.dryRun,
	})
	return &res
}

// summarizeCanonicalCacheTrim renders one line for the watchdog's report.
func summarizeCanonicalCacheTrim(res canonicalCacheTrimResult) string {
	var b strings.Builder
	// A root can have an observation even when no removal succeeded.
	roots := slices.Sorted(maps.Keys(res.VolumeSpace))
	attempts := "trim attempts"
	if len(roots) == 1 {
		attempts = "trim attempt"
	}
	fmt.Fprintf(&b, "go cache  : %d scanned, %d %s, %s estimated logical bytes removed",
		res.Scanned, len(roots), attempts, humanBytes(res.BytesReclaimed))
	if res.BytesReclaimable > 0 {
		fmt.Fprintf(&b, " (%s logical size eligible)", humanBytes(res.BytesReclaimable))
	}
	for _, root := range roots {
		v := res.VolumeSpace[root]
		if v.spaceSample == nil {
			fmt.Fprintf(&b, ", volume change unavailable for %q (%q)", root, v.Error)
			continue
		}
		fmt.Fprintf(&b, ", available volume change for %q: %+d B", root, v.Delta)
	}
	if len(res.Errors) > 0 {
		fmt.Fprintf(&b, ", %d error(s)", len(res.Errors))
	}
	return b.String()
}

// goCacheMaxBytes converts a -go-cache-max-gb value into a byte budget.
//
// A bare "< 0" check lets NaN and both infinities through, and the
// float-to-int64 conversion of any of them, or of a finite value larger than
// math.MaxInt64 bytes, is implementation-defined. On this platform it yields
// MinInt64, under which every proven cache compares as over budget and is
// emptied on the next breached tick despite the caller having asked for a
// nonnegative or effectively unlimited budget.
func goCacheMaxBytes(gb float64) (int64, error) {
	switch {
	case math.IsNaN(gb):
		return 0, fmt.Errorf("invalid -go-cache-max-gb %v: the cache budget must be a number", gb)
	case math.IsInf(gb, 0):
		return 0, fmt.Errorf("invalid -go-cache-max-gb %v: the cache budget must be finite (pass an empty -go-cache-dirs to disable the trim)", gb)
	case gb < 0:
		return 0, fmt.Errorf("invalid -go-cache-max-gb %v: the cache budget cannot be negative (pass an empty -go-cache-dirs to disable the trim)", gb)
	}
	// Validate the SCALED value, not the input against a scaled limit.
	// float64(math.MaxInt64) rounds up to 2^63, so comparing gb against
	// float64(math.MaxInt64)/GiB admits exactly 8589934592 GiB, whose product
	// is 2^63: one past int64, which converts to MinInt64 here. Every proven
	// cache would then read as over a negative budget and be emptied on the
	// next breached tick, which is the failure the check exists to prevent.
	scaled := gb * supervisor.GiB
	if scaled >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("invalid -go-cache-max-gb %v: the cache budget does not fit in a byte count", gb)
	}
	return int64(scaled), nil
}

// xdgCacheHome returns the base directory preflight resolves its lint cache
// against. os.UserCacheDir already honours XDG_CACHE_HOME on Linux, but on
// macOS it returns ~/Library/Caches while the shell expression falls back to
// ~/.cache, so the two disagree exactly where the cache is written.
func xdgCacheHome(fallback string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return xdg
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".cache")
	}
	return fallback
}

// expandCacheRoots resolves each configured path to the cache roots under it.
//
// A configured path is usually a cache root itself. It can also be a parent of
// several, which is how preflight keys its lint cache per checkout, and a
// parent of cache roots is not itself a proven root: its entries are named
// directories rather than hex shards, so the structural proof rejects it and
// every cache beneath it stays unreachable. One level of expansion covers that
// layout without loosening the proof each root still has to pass.
//
// A child that fails the proof because it could not be read is kept in the
// group rather than dropped (DW-61). trimCanonicalCaches then records it as an
// error, exactly as it would an unreadable configured root: an unmeasured
// per-checkout cache is still an unremediated consumer, and dropping it let a
// successful worktree sweep leave the admission brake off. A missing,
// non-directory or foreign-owned child is still ignored, as before.
// cacheGroup is the roots discovered under one configured path. The budget
// applies to the group, because the configured path is what the operator sized
// it for.
type cacheGroup struct {
	configured string
	roots      []string
}

func expandCacheRoots(dirs []string) []cacheGroup {
	var out []cacheGroup
	for _, dir := range dirs {
		// A configured path that is a cache root, or one the proof could not
		// read (DW-61), is its own group: an unreadable shard must be reported
		// against the cache, not mistaken for a child cache under a parent.
		if isGoBuildCacheRoot(dir) || cacheRootReadError(dir) != nil {
			out = append(out, cacheGroup{configured: dir, roots: []string{dir}})
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			out = append(out, cacheGroup{configured: dir, roots: []string{dir}})
			continue
		}
		var children []string
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			child := filepath.Join(dir, e.Name())
			if isGoBuildCacheRoot(child) || cacheRootReadError(child) != nil {
				children = append(children, child)
			}
		}
		if len(children) == 0 {
			out = append(out, cacheGroup{configured: dir, roots: []string{dir}})
			continue
		}
		sort.Strings(children)
		out = append(out, cacheGroup{configured: dir, roots: children})
	}
	return out
}

// goEnvTimeout bounds the toolchain query. The watchdog runs on a breached
// tick, so a hung `go` must not hold the reclaim it is about to perform.
const goEnvTimeout = 5 * time.Second

// effectiveGoCache returns `go env GOCACHE`, or "" when the toolchain is absent,
// slow, or reports nothing. Every failure path is a silent fallback: this is
// discovery, and a host without a usable `go` on PATH is an ordinary case
// rather than an error worth failing a disk-pressure tick over.
func effectiveGoCache() string {
	ctx, cancel := context.WithTimeout(context.Background(), goEnvTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "go", "env", "GOCACHE").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
