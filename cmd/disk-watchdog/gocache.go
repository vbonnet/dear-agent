package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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
// os.UserCacheDir, and every build touches its root.
//
// Two consequences shape this file.
//
// Apply the size budget to cold entries. The whole root stays active on
// a build host even when most of its contents have fallen out of use.
//
// The trim runs only under disk pressure. Everything here is regenerable at
// the cost of rebuild time, so spending that cost on a healthy host is a pure
// loss; measuring alone means walking hundreds of thousands of files. Under
// pressure the trade inverts completely.
//
// isGoBuildCacheRoot requires every root entry to be a hex shard or known cache
// furniture and checks that sampled shards hold only content-addressed
// entries. That proof is what keeps a mis-set GOCACHE pointing at a worktree
// from costing anyone their source.
//
// A live build can resolve an archive path minutes before a compiler opens
// it. Content addressing cannot repair an ENOENT at that point. Go's cache
// contract (cmd/go/internal/cache, Cache.Close) recommends keeping at least
// the last day of Get/Put results. markUsed coalesces mtime updates for up
// to an hour. Protect both intervals, per entry, even on a breached tick.
const cacheUseWindow = 24*time.Hour + time.Hour

type canonicalCacheConfig struct {
	Dirs     []string
	MaxBytes int64
	Trim     bool
	cutoff   time.Time
	remove   func(string) error
}

func (c canonicalCacheConfig) withDefaults() canonicalCacheConfig {
	c.cutoff = time.Now().Add(-cacheUseWindow)
	if c.remove == nil {
		c.remove = os.Remove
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
	// BytesReclaimed counts only bytes that were actually deleted.
	BytesReclaimed int64 `json:"bytes_reclaimed"`
	// BytesRecent is the logical size of entries protected at measurement.
	BytesRecent int64 `json:"bytes_recent,omitempty"`
	// BytesReclaimable is what a non-dry-run pass would have deleted.
	BytesReclaimable int64             `json:"bytes_reclaimable,omitempty"`
	Skipped          map[string]string `json:"skipped,omitempty"`
	Errors           map[string]string `json:"errors,omitempty"`
}

// trimCanonicalCaches removes cold entries from proven Go-style build
// caches whose removable size exceeds their budget.
//
// Only eligible entries inside a shard are removed. The shard directories, the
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
			res.BytesRecent += m.recent
		}
		if len(measured) == 0 {
			continue
		}
		if total <= cfg.MaxBytes {
			for _, m := range measured {
				res.Skipped[m.root] = fmt.Sprintf(
					"within budget (%s removable under %s <= %s, %s recent in this cache)",
					humanBytes(total), group.configured, humanBytes(cfg.MaxBytes), humanBytes(m.recent))
			}
			continue
		}
		if !g.Trim {
			for _, m := range measured {
				res.Skipped[m.root] = fmt.Sprintf("dry run (%s over budget)",
					humanBytes(total-cfg.MaxBytes))
				res.BytesReclaimable += m.total
			}
			continue
		}
		for _, m := range measured {
			res.BytesReclaimed += trimCacheShards(m, g, &res)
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

// cacheMeasurement records the cold bytes discovered for a root. Each shard
// is measured once. On a real trim we check last-use times again as we unlink
// entries, because a compiler can resolve a path after the budget decision.
type cacheMeasurement struct {
	root   string
	shards []string
	total  int64
	recent int64
	errs   map[string]error
}

func measureRemovable(dir string, g canonicalCacheConfig) (cacheMeasurement, bool) {
	shards, _, ok := cacheShards(dir)
	if !ok {
		return cacheMeasurement{}, false
	}
	m := cacheMeasurement{root: dir, shards: shards}
	pass := cachePass{cutoff: g.cutoff}
	for _, shard := range shards {
		size, err := pass.shard(shard)
		if err != nil {
			if m.errs == nil {
				m.errs = map[string]error{}
			}
			m.errs[shard] = err
		}
		m.total += size
	}
	m.recent = pass.recent
	return m, true
}

// trimCacheShards sums the logical sizes of successfully removed files.
// Other hard links and filesystem snapshots may retain their physical blocks.
func trimCacheShards(m cacheMeasurement, g canonicalCacheConfig, res *canonicalCacheTrimResult) int64 {
	pass := cachePass{cutoff: g.cutoff, remove: g.remove}
	failed := len(m.errs) > 0
	var reclaimed int64
	for _, shard := range m.shards {
		n, err := pass.shard(shard)
		if err != nil {
			failed = true
			res.Errors[shard] = err.Error()
		}
		reclaimed += n
	}
	if pass.removed {
		res.Trimmed = append(res.Trimmed, m.root)
	} else if !failed {
		res.Skipped[m.root] = "no cold entry removed"
	}
	return reclaimed
}

// A cachePass measures eligible entries when remove is nil. With a
// remover, it counts only successful unlinks. Another cleaner winning a race
// is neither a failure nor space reclaimed by this pass.
type cachePass struct {
	cutoff  time.Time
	remove  func(string) error
	recent  int64
	removed bool
}

func (p *cachePass) unlink(path string) error {
	err := p.remove(path)
	if err == nil {
		p.removed = true
	}
	return err
}

func (p *cachePass) shard(shard string) (int64, error) {
	entries, err := readCacheDir(shard)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var total int64
	var firstErr error
	for _, entry := range entries {
		path := filepath.Join(shard, entry.Name())
		n, err := p.entry(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
		total += n
	}
	return total, firstErr
}

func (p *cachePass) entry(path string) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	recent := !info.ModTime().Before(p.cutoff)
	if info.IsDir() {
		return p.executable(path, recent)
	}
	if !info.Mode().IsRegular() {
		return 0, nil
	}
	if recent {
		p.recent += info.Size()
		return 0, nil
	}
	if p.remove != nil {
		if err := p.unlink(path); err != nil {
			return 0, err
		}
	}
	return info.Size(), nil
}

// Go marks executable directories on use. Leave the whole entry alone if
// either its directory or any of its contents is recent. Unlink only the
// files we examined, so a newly created file is never swept up recursively.
func (p *cachePass) executable(path string, recent bool) (int64, error) {
	files, err := readCacheDir(path)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, file := range files {
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() {
			return 0, err
		}
		recent = recent || !info.ModTime().Before(p.cutoff)
		total += info.Size()
	}
	if recent {
		p.recent += total
		return 0, nil
	}
	if p.remove == nil {
		return total, nil
	}
	return p.removeExecutable(path, files)
}

func (p *cachePass) removeExecutable(path string, files []os.DirEntry) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !info.ModTime().Before(p.cutoff) {
		return 0, err
	}
	var reclaimed int64
	for _, file := range files {
		name := filepath.Join(path, file.Name())
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(p.cutoff) {
			return reclaimed, err
		}
		if err := p.unlink(name); err != nil {
			return reclaimed, err
		}
		reclaimed += info.Size()
	}
	// All listed files were removed. A new child belongs to a later build.
	err = p.unlink(path)
	if errors.Is(err, fs.ErrExist) { // ENOTEMPTY or EEXIST on Unix.
		return reclaimed, nil
	}
	return reclaimed, err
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
	fmt.Fprintf(&b, "go cache  : %d scanned, %d trimmed, %s reclaimed",
		res.Scanned, len(res.Trimmed), humanBytes(res.BytesReclaimed))
	if res.BytesRecent > 0 {
		fmt.Fprintf(&b, ", %s protected by the 25h use window", humanBytes(res.BytesRecent))
	}
	if res.BytesReclaimable > 0 {
		fmt.Fprintf(&b, " (%s reclaimable)", humanBytes(res.BytesReclaimable))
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
