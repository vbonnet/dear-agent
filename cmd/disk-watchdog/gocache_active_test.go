package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the same contract as a multi-stage build: once go has resolved a
// packagefile, the compiler opens that exact pathname without a second lookup.
func TestTrimPreservesResolvedGoArchive(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "go-build")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module fixture.test/cache\n\ngo 1.24\n")
	write("lib.go", "package lib\nconst Value = 42\n")
	runGo := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GOCACHE=" + cache, "GOENV=off", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	archive := runGo("list", "-export", "-f", "{{.Export}}", ".")
	if !within(archive, cache) {
		t.Fatalf("archive %q outside disposable cache", archive)
	}
	write("importcfg", "packagefile fixture.test/cache="+archive+"\n")
	write("client.go", "package client\nimport \"fixture.test/cache\"\nconst Answer = lib.Value\n")
	compile := func() { runGo("tool", "compile", "-importcfg", "importcfg", "-o", "client.o", "client.go") }
	compile()
	// Put a cold object alongside the warm one in the same shard.
	shard := filepath.Base(filepath.Dir(archive))
	stale := filepath.Join(cache, shard, shardEntryName(shard))
	if stale == archive {
		t.Fatal("fixture would replace live archive")
	}
	if err := os.WriteFile(stale, []byte("cold"), 0600); err != nil {
		t.Fatal(err)
	}
	aged(t, stale, 48*time.Hour)
	cfg := canonicalCacheConfig{Dirs: []string{cache}, MaxBytes: 3}
	dry := trimCanonicalCaches(cfg)
	if !strings.Contains(dry.Skipped[cache], "1 B over budget") || dry.BytesRecent == 0 {
		t.Errorf("dry run should distinguish the one-byte overage from protected inputs: %+v", dry)
	}
	if dry.BytesReclaimable != 4 || len(dry.Errors) != 0 {
		t.Errorf("only the old object is reclaimable: %+v", dry)
	}
	cfg.Trim = true
	res := trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 4 || len(res.Errors) != 0 {
		t.Errorf("expected only the old object removed: %+v", res)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old object survived: %v", err)
	}
	compile()
}

func newColdGoCache(t *testing.T, dir string) string {
	t.Helper()
	mkBuildCache(t, dir)
	for _, shard := range shardNames(t, dir) {
		aged(t, filepath.Join(dir, shard, shardEntryName(shard)), 48*time.Hour)
	}
	return dir
}

func TestTrimRechecksGoArchiveAfterMeasurement(t *testing.T) {
	cache := newColdGoCache(t, filepath.Join(t.TempDir(), "go-build"))
	object := func(shard string) string { return filepath.Join(cache, shard, shardEntryName(shard)) }
	// Go coalesces last-use updates over one hour. Preserve that margin even
	// when an archive was last used nearly a day ago.
	aged(t, object("aa"), 24*time.Hour+30*time.Minute)
	before := cacheBytes(t, cache)
	cfg := canonicalCacheConfig{Dirs: []string{cache}, Trim: true}
	cfg.remove = func(path string) error {
		if path == object("00") {
			aged(t, object("fe"), 0)
			if err := os.Remove(object("ff")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Dir(object("ff"))); err != nil {
				t.Fatal(err)
			}
		}
		return os.Remove(path)
	}
	res := trimCanonicalCaches(cfg)
	for _, shard := range []string{"aa", "fe"} {
		if _, err := os.Stat(object(shard)); err != nil {
			t.Errorf("recently used object lost: %v", err)
		}
	}
	if len(res.Errors) != 0 || res.BytesReclaimed != before-30 {
		t.Fatalf("two hot objects and a concurrent deletion must not be credited: %+v", res)
	}
}

func TestTrimPreservesRecentlyUsedExecutables(t *testing.T) {
	cache := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	cold := 48 * time.Hour
	executable := func(shard string, directoryAge, fileAge time.Duration) string {
		t.Helper()
		dir := filepath.Join(cache, shard, shardEntryName(shard))
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "tool")
		if err := os.WriteFile(file, []byte("tool"), 0700); err != nil {
			t.Fatal(err)
		}
		aged(t, file, fileAge)
		aged(t, dir, directoryAge)
		return file
	}
	inUse := executable("00", 0, cold)
	justBuilt := executable("01", cold, 0)
	unused := executable("02", cold, cold)
	newlyUsed := executable("03", cold, cold)
	cfg := canonicalCacheConfig{Dirs: []string{cache}, MaxBytes: 8, Trim: true}
	cfg.remove = func(path string) error {
		if path == unused {
			aged(t, filepath.Dir(newlyUsed), 0)
		}
		return os.Remove(path)
	}
	if res := trimCanonicalCaches(cfg); len(res.Trimmed) != 0 || len(res.Errors) != 0 {
		t.Fatalf("hot objects must not trigger a trim at the eight-byte budget: %+v", res)
	}
	cfg.MaxBytes--
	res := trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 4 || len(res.Errors) != 0 {
		t.Fatalf("only the cold executable is eligible: %+v", res)
	}
	for _, path := range []string{inUse, justBuilt, newlyUsed} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("warm executable lost: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Dir(unused)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cold executable directory survived: %v", err)
	}
}

func TestTrimReportsRecentCacheBytes(t *testing.T) {
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	object := func(shard string) string { return filepath.Join(root, shard, shardEntryName(shard)) }
	aged(t, object("00"), 25*time.Hour+time.Minute)
	aged(t, object("01"), 25*time.Hour-time.Minute)
	aged(t, object("02"), -time.Minute)
	cfg := canonicalCacheConfig{Dirs: []string{root}, MaxBytes: 10}
	dry := trimCanonicalCaches(cfg)
	if len(dry.Errors) != 0 || !strings.Contains(dry.Skipped[root], "2550 B") || !strings.Contains(dry.Skipped[root], "recent") {
		t.Errorf("the skip reason must distinguish cold bytes from protected data: %+v", dry)
	}
	cfg.MaxBytes, cfg.Trim = 0, true
	res := trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 10 || len(res.Errors) != 0 || !strings.Contains(summarizeCanonicalCacheTrim(res), "2550 B") {
		t.Fatalf("report one cold entry and the 255 protected entries: %+v", res)
	}
	if _, err := os.Stat(object("00")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("25h01m old entry survived: %v", err)
	}
	for _, shard := range []string{"01", "02"} {
		if _, err := os.Stat(object(shard)); err != nil {
			t.Errorf("lost protected entry in shard %s: %v", shard, err)
		}
	}
}

func TestTrimDoesNotCreditConcurrentDeletion(t *testing.T) {
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	cold := filepath.Join(root, "00", shardEntryName("00"))
	aged(t, cold, 48*time.Hour)
	cfg := canonicalCacheConfig{Dirs: []string{root}, Trim: true}
	cfg.remove = func(path string) error {
		if path != cold {
			t.Fatalf("unexpected removal of %q", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return os.Remove(path)
	}
	res := trimCanonicalCaches(cfg)
	if len(res.Trimmed) != 0 || res.BytesReclaimed != 0 || len(res.Errors) != 0 || res.Skipped[root] == "" {
		t.Fatalf("another cleaner won the race, not this pass: %+v", res)
	}
	if _, err := os.Stat(cold); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("concurrent cleaner never ran: %v", err)
	}
}

func TestTrimPreservesNewExecutableDuringRemoval(t *testing.T) {
	for _, platform := range []string{"local filesystem", "POSIX EEXIST"} {
		t.Run(platform, func(t *testing.T) {
			root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
			dir := filepath.Join(root, "00", shardEntryName("00"))
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			cold := filepath.Join(dir, "old")
			fresh := filepath.Join(dir, "new")
			if err := os.WriteFile(cold, []byte("old"), 0700); err != nil {
				t.Fatal(err)
			}
			aged(t, cold, 48*time.Hour)
			aged(t, dir, 48*time.Hour)
			cfg := canonicalCacheConfig{Dirs: []string{root}, Trim: true}
			cfg.remove = func(path string) error {
				if path == dir {
					if err := os.WriteFile(fresh, []byte("new"), 0700); err != nil {
						t.Fatal(err)
					}
					if platform == "POSIX EEXIST" {
						if err := os.Remove(path); !errors.Is(err, os.ErrExist) {
							t.Fatalf("expected a nonempty directory: %v", err)
						}
						return &os.PathError{Op: "remove", Path: path, Err: os.ErrExist}
					}
				}
				return os.Remove(path)
			}
			res := trimCanonicalCaches(cfg)
			if len(res.Errors) != 0 || res.BytesReclaimed != 3 {
				t.Errorf("a new entry makes the directory ineligible: %+v", res)
			}
			if data, err := os.ReadFile(fresh); err != nil || string(data) != "new" {
				t.Errorf("new executable lost: %q, %v", data, err)
			}
		})
	}
}

// Model an immutable file at the filesystem boundary. This runs even as root,
// where 0500 on a directory cannot exercise a refused unlink.
func TestTrimSeparatesFailedRootsFromSkips(t *testing.T) {
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	shard := filepath.Join(root, "00")
	immutable := filepath.Join(shard, shardEntryName("00"))
	aged(t, immutable, 48*time.Hour)
	cfg := canonicalCacheConfig{Dirs: []string{root}, Trim: true}
	cfg.remove = func(path string) error {
		if path == immutable {
			return &os.PathError{Op: "remove", Path: path, Err: os.ErrPermission}
		}
		return os.Remove(path)
	}
	res := trimCanonicalCaches(cfg)
	if len(res.Trimmed) != 0 || len(res.Skipped) != 0 || res.Errors[shard] == "" || res.BytesReclaimed != 0 {
		t.Errorf("total failure is neither a skip nor a trim: %+v", res)
	}
	other := filepath.Join(shard, strings.Repeat("0", 63)+"2-d")
	if err := os.WriteFile(other, []byte("cold"), 0600); err != nil {
		t.Fatal(err)
	}
	aged(t, other, 48*time.Hour)
	res = trimCanonicalCaches(cfg)
	if len(res.Trimmed) != 1 || len(res.Skipped) != 0 || res.Errors[shard] == "" || res.BytesReclaimed != 4 {
		t.Errorf("a refused unlink must not suppress progress in its own shard: %+v", res)
	}
	if _, err := os.Stat(immutable); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cold sibling survived: %v", err)
	}
}

// A parent budget can be breached by just one checkout. A sibling with
// only recently used inputs must stay intact and must not earn any credit.
func TestTrimMixedCheckoutAges(t *testing.T) {
	parent := t.TempDir()
	cold := mkBuildCache(t, filepath.Join(parent, "cold"))
	warm := mkBuildCache(t, filepath.Join(parent, "warm"))
	fatten(t, cold, 4)
	eligible, recent := cacheBytes(t, cold), cacheBytes(t, warm)
	cfg := canonicalCacheConfig{Dirs: []string{parent}, MaxBytes: eligible - 1}
	dry := trimCanonicalCaches(cfg)
	if dry.Skipped[warm] == "" || strings.Contains(dry.Skipped[warm], "over budget") {
		t.Errorf("a checkout with only recent files is not over budget: %q", dry.Skipped[warm])
	}
	if dry.BytesReclaimable != eligible || dry.BytesRecent != recent || len(dry.Errors) > 0 {
		t.Fatalf("dry-run totals do not separate the two checkouts: %+v", dry)
	}
	cfg.Trim = true
	res := trimCanonicalCaches(cfg)
	if len(res.Trimmed) != 1 || res.Trimmed[0] != cold || res.Skipped[warm] == "" || len(res.Errors) > 0 ||
		res.BytesReclaimed != eligible || res.BytesRecent != recent || cacheBytes(t, warm) != recent || cacheBytes(t, cold) != 0 {
		t.Fatalf("expected only the cold checkout to be trimmed: %+v", res)
	}
}

// Another cleaner can move a whole shard before it is listed or a single
// entry after listing. Neither is a failure or space this pass can claim.
func TestTrimDryRunExcludesVanishedObject(t *testing.T) {
	for _, kind := range []string{"entry", "shard"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			root := mkBuildCache(t, filepath.Join(base, "go-build"))
			fatten(t, root, 4)
			shard := filepath.Join(root, "ff")
			outside := filepath.Join(base, "moved-out")
			before := cacheBytes(t, root)

			saved := readCacheDir
			t.Cleanup(func() { readCacheDir = saved })
			moved := false
			readCacheDir = func(path string) ([]os.DirEntry, error) {
				if path != shard || moved {
					return saved(path)
				}
				moved = true
				if kind == "shard" {
					if err := os.Rename(shard, outside); err != nil {
						t.Fatal(err)
					}
					return saved(path)
				}
				entries, err := saved(path)
				if err := os.Rename(filepath.Join(shard, shardEntryName("ff")), outside); err != nil {
					t.Fatal(err)
				}
				return entries, err
			}
			dry := trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{root}})
			left, gone := cacheBytes(t, root), cacheBytes(t, outside)
			if gone == 0 || left+gone != before || len(dry.Errors) != 0 ||
				dry.BytesReclaimable != left || dry.BytesReclaimed != 0 {
				t.Fatalf("vanished %s: before=%d left=%d gone=%d report=%+v", kind, before, left, gone, dry)
			}
		})
	}
}

// Go's DiskCache.OutputFile accepts exactly one file in an executable
// entry. Never guess which file to remove when that invariant is lost.
func TestTrimLeavesAmbiguousExecutableIntact(t *testing.T) {
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	dir := filepath.Join(root, "00", shardEntryName("00"))
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0700); err != nil {
			t.Fatal(err)
		}
		aged(t, path, 48*time.Hour)
	}
	aged(t, dir, 48*time.Hour)
	old := filepath.Join(root, "01", shardEntryName("01"))
	aged(t, old, 48*time.Hour)
	cfg := canonicalCacheConfig{Dirs: []string{root}}
	if dry := trimCanonicalCaches(cfg); dry.BytesReclaimable != 10 || len(dry.Errors) > 0 {
		t.Errorf("only the ordinary cold archive should be reclaimable: %+v", dry)
	}
	cfg.Trim = true
	res := trimCanonicalCaches(cfg)
	if res.BytesReclaimed != 10 || len(res.Errors) > 0 {
		t.Errorf("unexpected trim: %+v", res)
	}
	for _, name := range []string{"first", "second"} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != name {
			t.Errorf("lost %s: %v", name, err)
		}
	}
}
