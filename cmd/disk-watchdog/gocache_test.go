package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The canonical Go build cache is a different problem from an abandoned one.
//
// On 2026-09-04 the host hit 97% used with 12 GiB free and writes failing. The
// dominant consumer was ~/Library/Caches/go-build at 48 GB, grown by a Codex
// desktop re-run of `make test-bdd`. The watchdog's existing reaper never saw
// it: that reaper scans /tmp and $TMPDIR for *abandoned* caches, and the
// canonical cache is neither under those roots nor abandoned: every build
// touches it, so a 24h age gate can never fire on it. A human ran
// `go clean -cache` and reclaimed ~44 GiB.
//
// The gate is the size of the cold entries in this frequently used root.
// Recent build inputs must remain usable during disk pressure.

// cacheBytes sums the regular files under dir, the same accounting the trim
// reports as reclaimed.
func cacheBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	if err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return total
}

// nonEmptyShards counts shard directories that still hold entries.
//
// Cold fixtures should lose their entries and retain all 256 shards.
// Go creates the directories when it first opens the cache.
func nonEmptyShards(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !hexShard.MatchString(e.Name()) {
			continue
		}
		inner, ierr := os.ReadDir(filepath.Join(dir, e.Name()))
		if ierr != nil {
			t.Fatalf("read shard %s: %v", e.Name(), ierr)
		}
		if len(inner) > 0 {
			n++
		}
	}
	return n
}

// TestTrimCanonicalCaches_ReclaimsOverBudgetCache is the headline receipt for
// defect 1: an over-budget canonical cache is emptied and the reclaimed bytes
// are reported, which is what makes disk pressure resolve without a human.
func TestTrimCanonicalCaches_ReclaimsOverBudgetCache(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	before := cacheBytes(t, dir)
	if before == 0 {
		t.Fatal("fixture wrote no bytes")
	}

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs:     []string{dir},
		MaxBytes: before - 1, // over budget by one byte
		Trim:     true,
	})

	if len(res.Trimmed) != 1 || res.Trimmed[0] != dir {
		t.Fatalf("Trimmed = %v, want [%s]; skipped=%v errors=%v", res.Trimmed, dir, res.Skipped, res.Errors)
	}
	if res.BytesReclaimed != before {
		t.Fatalf("BytesReclaimed = %d, want %d", res.BytesReclaimed, before)
	}
	if n := nonEmptyShards(t, dir); n != 0 {
		t.Fatalf("%d shard(s) still hold entries after the trim, want 0", n)
	}
	if n := len(shardNames(t, dir)); n != 256 {
		t.Fatalf("%d shard directories survived, want all 256: removing them "+
			"breaks a concurrent build that already opened the cache", n)
	}
	// A live build expects both the root and all 256 shards to survive.
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("cache root must survive the trim: %v", err)
	}
}

// TestTrimCanonicalCaches_KeepsCacheWithinBudget: a warm cache under budget is
// worth its disk. Trimming it on every breach would throw away build time for
// no reclaim.
func TestTrimCanonicalCaches_KeepsCacheWithinBudget(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	before := cacheBytes(t, dir)

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs:     []string{dir},
		MaxBytes: before + 1,
		Trim:     true,
	})

	if len(res.Trimmed) != 0 || res.BytesReclaimed != 0 {
		t.Fatalf("within-budget cache was trimmed: %+v", res)
	}
	if !strings.Contains(res.Skipped[dir], "within budget") {
		t.Fatalf("Skipped[%s] = %q, want a within-budget reason", dir, res.Skipped[dir])
	}
	if n := len(shardNames(t, dir)); n != 256 {
		t.Fatalf("%d shards survived, want all 256 untouched", n)
	}
	if n := nonEmptyShards(t, dir); n != 256 {
		t.Fatalf("%d shards still hold entries, want all 256 untouched", n)
	}
}

// TestTrimCanonicalCaches_RefusesUnprovenDirectory is the safety core. The
// trim deletes directories, so it must accept only what it can prove is a
// content-addressed cache, never a path because it was named as one. A
// mis-set GOCACHE pointing at a worktree must reclaim nothing.
func TestTrimCanonicalCaches_RefusesUnprovenDirectory(t *testing.T) {
	root := t.TempDir()

	// A source tree that someone pointed GOCACHE at by mistake.
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "pkg", "main.go"), []byte("package main"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A cache-shaped directory that hides one foreign file among its shards.
	poisoned := newColdGoCache(t, filepath.Join(root, "poisoned"))
	if err := os.WriteFile(filepath.Join(poisoned, "00", "NOTES.md"), []byte("real work"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{worktree, poisoned} {
		res := trimCanonicalCaches(canonicalCacheConfig{
			Dirs:     []string{dir},
			MaxBytes: 0, // always over budget; only the structural proof can save it
			Trim:     true,
		})
		if len(res.Trimmed) != 0 || res.BytesReclaimed != 0 {
			t.Fatalf("%s was trimmed without proof: %+v", dir, res)
		}
		if !strings.Contains(res.Skipped[dir], "not a proven") {
			t.Fatalf("Skipped[%s] = %q, want an unproven-directory reason", dir, res.Skipped[dir])
		}
	}
	if _, err := os.Stat(filepath.Join(worktree, "pkg", "main.go")); err != nil {
		t.Fatalf("source file must be untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(poisoned, "00", "NOTES.md")); err != nil {
		t.Fatalf("foreign file must be untouched: %v", err)
	}
}

// TestTrimCanonicalCaches_DryRunDeletesNothing: --dry-run must still report
// what a real tick would reclaim, so an operator can size the budget without
// spending the cache.
func TestTrimCanonicalCaches_DryRunDeletesNothing(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	before := cacheBytes(t, dir)

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs:     []string{dir},
		MaxBytes: 0,
		Trim:     false,
	})

	if res.BytesReclaimed != 0 || len(res.Trimmed) != 0 {
		t.Fatalf("dry run deleted something: %+v", res)
	}
	if res.BytesReclaimable != before {
		t.Fatalf("BytesReclaimable = %d, want %d", res.BytesReclaimable, before)
	}
	if n := nonEmptyShards(t, dir); n != 256 {
		t.Fatalf("dry run emptied %d shard(s)", 256-n)
	}
}

// A permission failure must neither credit the protected input nor hide an
// adjacent successful deletion. Use real shard permissions and timestamps.
func TestTrimCanonicalCaches_ShardRemovalFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can unlink files in read-only directories")
	}
	dir := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	object := func(shard string) string { return filepath.Join(dir, shard, shardEntryName(shard)) }
	aged(t, object("00"), 48*time.Hour)
	aged(t, object("01"), 25*time.Hour+time.Minute)
	aged(t, object("02"), 25*time.Hour-time.Minute)
	aged(t, object("03"), -time.Minute)
	lock := func(name string) string {
		t.Helper()
		shard := filepath.Join(dir, name)
		if err := os.Chmod(shard, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(shard, 0700) })
		return shard
	}
	first, second := lock("00"), lock("01")
	cfg := canonicalCacheConfig{Dirs: []string{dir}, Trim: true}
	res := trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 0 || len(res.Errors) != 2 || res.Errors[first] == "" || res.Errors[second] == "" {
		t.Fatalf("both eligible entries are read-only: %+v", res)
	}
	if err := os.Chmod(second, 0700); err != nil {
		t.Fatal(err)
	}
	res = trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 10 || len(res.Errors) != 1 || res.Errors[first] == "" {
		t.Fatalf("one eligible entry was removed: %+v", res)
	}
	if _, err := os.Stat(object("01")); !os.IsNotExist(err) {
		t.Errorf("cold writable entry survived: %v", err)
	}
	for _, shard := range []string{"00", "02", "03"} {
		if _, err := os.Stat(object(shard)); err != nil {
			t.Errorf("lost protected entry in %s: %v", shard, err)
		}
	}
}

// DW-62. A read failure outside the structural proof sample must still
// reach the admission brake, even when measured bytes are below budget.
func TestTrimCanonicalCaches_UnmeasurableShardIsReported(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	bad := filepath.Join(dir, "ff")
	failCacheDirRead(t, bad)
	res := trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{dir}, MaxBytes: 1 << 40, Trim: true})
	if _, ok := res.Errors[bad]; !ok {
		t.Fatalf("Errors = %v, want an entry for the unreadable shard %s", res.Errors, bad)
	}
}

// Go's own cache cleanup can remove an entry between listing and stat.
func TestCacheMeasurementIgnoresVanishedPath(t *testing.T) {
	if n, err := processCacheShard(filepath.Join(t.TempDir(), "gone"), time.Now(), nil); err != nil || n != 0 {
		t.Fatalf("processCacheShard(vanished) = %d, %v; want 0, nil", n, err)
	}
}

// TestTrimOversizedCanonicalCaches_OnlyUnderDiskPressure: measuring a 48 GB
// cache means walking hundreds of thousands of files. That cost is justified
// when writes are failing and pointless every five minutes on a healthy host.
func TestTrimOversizedCanonicalCaches_OnlyUnderDiskPressure(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	cfg := config{goCacheDirs: dir, goCacheMaxBytes: 0}

	if got := trimOversizedCanonicalCaches(cfg, false); got != nil {
		t.Fatalf("unbreached tick must not walk the cache, got %+v", got)
	}
	if n := nonEmptyShards(t, dir); n != 256 {
		t.Fatalf("unbreached tick emptied %d shard(s)", 256-n)
	}

	got := trimOversizedCanonicalCaches(cfg, true)
	if got == nil || len(got.Trimmed) != 1 {
		t.Fatalf("breached tick must trim the over-budget cache, got %+v", got)
	}
}

// TestTrimOversizedCanonicalCaches_EmptyDirsDisables covers the documented off
// switch.
func TestTrimOversizedCanonicalCaches_EmptyDirsDisables(t *testing.T) {
	if got := trimOversizedCanonicalCaches(config{goCacheDirs: ""}, true); got != nil {
		t.Fatalf("empty --go-cache-dirs must disable the trim, got %+v", got)
	}
}

// TestRun_TrimsCanonicalCacheUnderDiskPressure is the end-to-end receipt: a
// real `run` tick, forced into breach the way the host was on 2026-09-04,
// empties an over-budget cache and says so in its report. This is the path
// that did not exist when the disk filled.
func TestRun_TrimsCanonicalCacheUnderDiskPressure(t *testing.T) {
	dir := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	before := cacheBytes(t, dir)

	var out bytes.Buffer
	code, err := run([]string{
		"--go-cache-dirs", dir,
		"--go-cache-max-gb", "0",
		"--build-cache-roots", "",
		"--e2e-cache-dir", "",
		"--gc-max-age", "0",
		"--trail", filepath.Join(t.TempDir(), "trail.jsonl"),
		"--brake", filepath.Join(t.TempDir(), "brake.json"),
		"--agm", "/nonexistent-agm",
		"--free-warn-gb", "9999999",
		"--free-critical-gb", "0.0001",
	}, &out)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	if code != 1 {
		t.Fatalf("forced breach should exit 1, got %d\n%s", code, out.String())
	}
	if n := nonEmptyShards(t, dir); n != 0 {
		t.Fatalf("%d shard(s) still hold entries after a breached tick\n%s", n, out.String())
	}
	want := humanBytes(before)
	if !strings.Contains(out.String(), "go cache") || !strings.Contains(out.String(), want) {
		t.Fatalf("report must state the reclaim (%s):\n%s", want, out.String())
	}
}

// TestRun_RejectsNegativeGoCacheBudget: a typo must fail loudly rather than
// silently disabling the only lever that reclaims real space.
func TestRun_RejectsNegativeGoCacheBudget(t *testing.T) {
	var out bytes.Buffer
	code, err := run([]string{"--go-cache-max-gb", "-1"}, &out)
	if code != 2 || err == nil {
		t.Fatalf("got (code=%d, err=%v), want a usage error with exit 2", code, err)
	}
	if !strings.Contains(err.Error(), "go-cache-max-gb") {
		t.Fatalf("error should name the offending flag, got %v", err)
	}
}

// TestDefaultGoCacheDirs_IncludesTheCanonicalCache: the whole defect was that
// the canonical cache was outside every configured scan root. The default must
// name it, or the fix ships switched off.
func TestDefaultGoCacheDirs_IncludesTheCanonicalCache(t *testing.T) {
	t.Setenv("GOCACHE", "/fixture/gocache")
	t.Setenv("GOLANGCI_LINT_CACHE", "/fixture/lintcache")

	got := defaultGoCacheDirs()
	for _, want := range []string{"/fixture/gocache", "/fixture/lintcache"} {
		if !strings.Contains(got, want) {
			t.Fatalf("defaultGoCacheDirs() = %q, want it to include %q", got, want)
		}
	}
}

// shardNames lists the hex shard directories present in dir.
func shardNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && hexShard.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}
