package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// DW-61: a configured cache path that exists but cannot be read to run the
// structural proof is a remediation failure, not a quiet skip.
//
// Before this, isGoBuildCacheRoot returned false for an I/O fault exactly as it
// did for a source tree, the path landed in Skipped, Errors stayed empty, and a
// breached tick with a successful worktree sweep left the admission brake off
// while the dominant consumer on the host was neither measured nor reclaimed.
//
// A symlink loop is used because it is an I/O failure that fires for every
// user, root included, unlike a permission bit.
func TestTrimCanonicalCaches_UnreadableRootIsAnError(t *testing.T) {
	root := t.TempDir()
	loop := filepath.Join(root, "go-build")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs: []string{loop}, MaxBytes: 0, Trim: true,
	})

	if len(res.Trimmed) != 0 || res.BytesReclaimed != 0 {
		t.Fatalf("an unreadable path must never be trimmed: %+v", res)
	}
	if _, ok := res.Errors[loop]; !ok {
		t.Fatalf("Errors = %v, Skipped = %v; want an error for the unreadable root %s",
			res.Errors, res.Skipped, loop)
	}
	if _, ok := res.Skipped[loop]; ok {
		t.Errorf("Skipped[%s] = %q; an unreadable root must not also read as an ordinary skip",
			loop, res.Skipped[loop])
	}

	d := decideBrake(true, &sweepResult{Removed: []string{"/w/a"}}, &res)
	if !d.Engage {
		t.Fatalf("decideBrake = %+v; a breached tick whose cache could not be read must engage the brake", d)
	}
}

// DW-61: the default lint-cache paths often do not exist, and a path that is a
// file is a configuration fact. Neither may read as a failed remediation, or
// the brake would latch on every breached tick of a healthy configuration.
func TestTrimCanonicalCaches_AbsentOrNonDirectoryIsASkip(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "golangci-lint")
	file := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	underFile := filepath.Join(file, "go-build")

	for _, dir := range []string{missing, file, underFile} {
		res := trimCanonicalCaches(canonicalCacheConfig{
			Dirs: []string{dir}, MaxBytes: 0, Trim: true,
		})
		if len(res.Errors) != 0 {
			t.Errorf("%s: Errors = %v, want none", dir, res.Errors)
		}
		if !strings.Contains(res.Skipped[dir], "not a proven") {
			t.Errorf("Skipped[%s] = %q, want a not-a-cache reason", dir, res.Skipped[dir])
		}
	}
}

// DW-61 applies to roots discovered under a configured parent too (DW-59).
//
// An unreadable per-checkout cache under the lint-cache parent used to fail the
// proof and vanish from discovery. With a readable sibling only the sibling was
// measured; without one the parent read as an ordinary non-cache skip. Either
// way Errors stayed empty and a successful worktree sweep left the brake off
// while that cache went unmeasured and unreclaimed.
//
// The fault is injected at the directory read because no real filesystem
// fault makes a directory unreadable to root, which is who CI and the sandbox
// run as; a permission bit would make this test a no-op there.
func TestTrimCanonicalCaches_UnreadableDiscoveredChildIsAnError(t *testing.T) {
	for _, withSibling := range []bool{true, false} {
		parent := t.TempDir()
		var sibling string
		if withSibling {
			sibling = mkBuildCache(t, filepath.Join(parent, "1111111111"))
		}
		broken := mkBuildCache(t, filepath.Join(parent, "2222222222"))
		failCacheDirRead(t, broken)

		res := trimCanonicalCaches(canonicalCacheConfig{
			Dirs: []string{parent}, MaxBytes: 1 << 40, Trim: true,
		})

		if _, ok := res.Errors[broken]; !ok {
			t.Fatalf("withSibling=%v: Errors = %v, Skipped = %v; want an error for the unreadable child %s",
				withSibling, res.Errors, res.Skipped, broken)
		}
		if _, ok := res.Skipped[parent]; ok {
			t.Errorf("withSibling=%v: Skipped[%s] = %q; the parent of an unreadable cache must not read as an ordinary skip",
				withSibling, parent, res.Skipped[parent])
		}
		if withSibling && !strings.Contains(res.Skipped[sibling], "within budget") {
			t.Errorf("Skipped[%s] = %q; the readable sibling must still be measured", sibling, res.Skipped[sibling])
		}
		if len(res.Trimmed) != 0 || nonEmptyShards(t, broken) != 256 {
			t.Fatalf("withSibling=%v: an unreadable child must never be trimmed: %+v", withSibling, res)
		}

		d := decideBrake(true, &sweepResult{Removed: []string{"/w/a"}}, &res)
		if !d.Engage {
			t.Fatalf("withSibling=%v: decideBrake = %+v; an unreadable discovered cache must engage the brake", withSibling, d)
		}
	}
}

// A child that is not a cache this watchdog owns is still no remediation
// failure: a plain file, a dangling symlink, a readable directory of other
// content, or (where the test may chown) a directory owned by another user.
func TestTrimCanonicalCaches_ForeignOrNonDirectoryChildIsNoError(t *testing.T) {
	parent := t.TempDir()
	sibling := mkBuildCache(t, filepath.Join(parent, "1111111111"))
	if err := os.WriteFile(filepath.Join(parent, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "nowhere"), filepath.Join(parent, "dangling")); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(parent, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(parent, "foreign")
	if err := os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	// Only root can give a directory away; elsewhere the chown fails and the
	// directory stays ours and readable, which is an ordinary skip as well.
	_ = os.Chown(foreign, os.Geteuid()+1, os.Getegid())

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs: []string{parent}, MaxBytes: 1 << 40, Trim: true,
	})
	if len(res.Errors) != 0 {
		t.Fatalf("Errors = %v, want none for non-cache children", res.Errors)
	}
	if !strings.Contains(res.Skipped[sibling], "within budget") {
		t.Errorf("Skipped[%s] = %q, want the sibling measured within budget", sibling, res.Skipped[sibling])
	}
}

// failCacheDirRead makes the structural proof's directory read of dir fail
// with EACCES for the rest of the test.
func failCacheDirRead(t *testing.T, dir string) {
	t.Helper()
	saved := readCacheDir
	readCacheDir = func(name string) ([]os.DirEntry, error) {
		if name == dir {
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EACCES}
		}
		return saved(name)
	}
	t.Cleanup(func() { readCacheDir = saved })
}

// The budget belongs to the configured path (DW-59), so the help text must say
// that rather than promise a budget per cache: with two 15 GiB checkout caches
// under one configured parent and a 20 GiB budget, both are emptied.
func TestGoCacheMaxGBHelpDescribesPerPathBudget(t *testing.T) {
	var buf bytes.Buffer
	_, _ = run([]string{"-h"}, &buf)
	usage := buf.String()
	_, after, ok := strings.Cut(usage, "-go-cache-max-gb")
	if !ok {
		t.Fatalf("help does not document -go-cache-max-gb:\n%s", usage)
	}
	line, _, _ := strings.Cut(after, "\n  -")
	if strings.Contains(line, "each canonical Go build cache") {
		t.Errorf("help still promises a per-cache budget: %q", line)
	}
	if !strings.Contains(line, "each -go-cache-dirs path") {
		t.Errorf("help must say the budget applies per configured path: %q", line)
	}
}

// DW-61: a readable root whose sampled shard cannot be read fails the proof
// for an I/O reason, so it is an error too, not an ordinary skip.
func TestTrimCanonicalCaches_UnreadableSampledShardIsAnError(t *testing.T) {
	dir := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	bad := filepath.Join(dir, "00")
	orig := readCacheDir
	readCacheDir = func(p string) ([]os.DirEntry, error) {
		if p == bad {
			return nil, syscall.EIO
		}
		return orig(p)
	}
	t.Cleanup(func() { readCacheDir = orig })

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs: []string{dir}, MaxBytes: 0, Trim: true,
	})

	if len(res.Trimmed) != 0 {
		t.Fatalf("a cache that failed its proof must never be trimmed: %+v", res)
	}
	if _, ok := res.Errors[dir]; !ok {
		t.Fatalf("Errors = %v, Skipped = %v; want an error for the unreadable shard", res.Errors, res.Skipped)
	}
}

// DW-61: an unreadable executable-cache directory inside a sampled shard fails
// the proof for an I/O reason too, even though the shard itself lists.
func TestTrimCanonicalCaches_UnreadableExecDirIsAnError(t *testing.T) {
	dir := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	execDir := filepath.Join(dir, "00", "00"+strings.Repeat("a", 62)+"-d")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !isGoBuildCacheRoot(dir) {
		t.Fatal("fixture with an executable-cache directory must prove as a cache before the fault")
	}
	orig := readCacheDir
	readCacheDir = func(p string) ([]os.DirEntry, error) {
		if p == execDir {
			return nil, syscall.EIO
		}
		return orig(p)
	}
	t.Cleanup(func() { readCacheDir = orig })

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs: []string{dir}, MaxBytes: 0, Trim: true,
	})

	if len(res.Trimmed) != 0 {
		t.Fatalf("a cache that failed its proof must never be trimmed: %+v", res)
	}
	if _, ok := res.Errors[dir]; !ok {
		t.Fatalf("Errors = %v, Skipped = %v; want an error for the unreadable executable directory", res.Errors, res.Skipped)
	}
}

// faultyEntry is a directory entry whose metadata read fails, as an I/O error
// on one top-level entry of a readable root would.
type faultyEntry struct{ os.DirEntry }

func (faultyEntry) Info() (fs.FileInfo, error) { return nil, syscall.EIO }

// DW-61: a readable root whose top-level entry cannot be stat'ed fails the
// proof for an I/O reason, so it is an error, not foreign content.
func TestTrimCanonicalCaches_UnreadableRootEntryIsAnError(t *testing.T) {
	dir := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	orig := readCacheDir
	readCacheDir = func(p string) ([]os.DirEntry, error) {
		entries, err := orig(p)
		if p == dir && err == nil && len(entries) > 0 {
			entries[0] = faultyEntry{entries[0]}
		}
		return entries, err
	}
	t.Cleanup(func() { readCacheDir = orig })

	res := trimCanonicalCaches(canonicalCacheConfig{
		Dirs: []string{dir}, MaxBytes: 0, Trim: true,
	})

	if len(res.Trimmed) != 0 {
		t.Fatalf("a cache that failed its proof must never be trimmed: %+v", res)
	}
	if _, ok := res.Errors[dir]; !ok {
		t.Fatalf("Errors = %v, Skipped = %v; want an error for the unreadable root entry", res.Errors, res.Skipped)
	}
}

// A single failed read must stop deletion and reach the admission brake.
// Exercise every root listing of a real trim without pinning the number
// of discovery, proof, or measurement passes.
func TestCacheRootReadFailureDuringTrim(t *testing.T) {
	saved := readCacheDir
	t.Cleanup(func() { readCacheDir = saved })
	fixture := func(t *testing.T) string {
		t.Helper()
		root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
		aged(t, filepath.Join(root, "00", shardEntryName("00")), 48*time.Hour)
		return root
	}
	trim := func(root string) canonicalCacheTrimResult {
		return trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{root}, Trim: true})
	}

	control := fixture(t)
	reads := 0
	readCacheDir = func(name string) ([]os.DirEntry, error) {
		if name == control {
			reads++
		}
		return saved(name)
	}
	if res := trim(control); len(res.Errors) != 0 || reads == 0 || res.BytesReclaimed == 0 {
		t.Fatalf("fixture not trimmed: %+v", res)
	}
	for i := range reads {
		for _, fault := range []string{"transient", "persistent", "disappeared", "metadata"} {
			t.Run(fmt.Sprintf("%s/read-%d", fault, i+1), func(t *testing.T) {
				root := fixture(t)
				before := cacheBytes(t, root)
				retained := root
				n := 0
				readCacheDir = func(name string) ([]os.DirEntry, error) {
					if name != root {
						return saved(name)
					}
					n++
					if n == i+1 || fault == "persistent" && n > i {
						switch fault {
						case "disappeared":
							retained += ".moved"
							if err := os.Rename(root, retained); err != nil {
								t.Fatal(err)
							}
						case "metadata":
							entries, err := saved(name)
							if err != nil || len(entries) == 0 {
								t.Fatalf("missing fixture: %v", err)
							}
							entries[0] = faultyEntry{entries[0]}
							return entries, nil
						default:
							return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EIO}
						}
					}
					return saved(name)
				}
				res := trim(root)
				if n <= i || res.BytesReclaimed != 0 || len(res.Trimmed) != 0 || cacheBytes(t, retained) != before {
					t.Errorf("failed read must leave all files intact: %+v", res)
				}
				if fault == "disappeared" {
					if len(res.Errors) != 0 || res.Skipped[root] == "" {
						t.Errorf("missing cache must be a skip: %+v", res)
					}
					return
				}
				if !strings.Contains(res.Errors[root], syscall.EIO.Error()) || res.Skipped[root] != "" {
					t.Errorf("original read failure lost: %+v", res)
				}
				if d := decideBrake(true, &sweepResult{Removed: []string{"/w/a"}}, &res); !d.Engage {
					t.Error("a breached tick with an unreadable cache did not engage the brake")
				}
			})
		}
	}
}

// Discovery errors on a child must survive even if the next read would
// succeed. The same rule covers the shard sampled by the structural proof.
func TestDiscoveredCacheReadErrorIsNotRetriedAway(t *testing.T) {
	for _, where := range []string{"child", "sampled-shard"} {
		t.Run(where, func(t *testing.T) {
			parent := t.TempDir()
			root := mkBuildCache(t, filepath.Join(parent, "go-build"))
			aged(t, filepath.Join(root, "00", shardEntryName("00")), 48*time.Hour)
			before := cacheBytes(t, root)
			failed := root
			if where == "sampled-shard" {
				failed = filepath.Join(root, "00")
			}
			saved := readCacheDir
			t.Cleanup(func() { readCacheDir = saved })
			readCacheDir = func(name string) ([]os.DirEntry, error) {
				if name == failed {
					readCacheDir = saved
					return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EIO}
				}
				return saved(name)
			}
			res := trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{parent}, Trim: true})
			if !strings.Contains(res.Errors[root], syscall.EIO.Error()) || res.Skipped[root] != "" ||
				res.BytesReclaimed != 0 || len(res.Trimmed) != 0 || cacheBytes(t, root) != before {
				t.Errorf("want original error at the child root with all files intact: %+v", res)
			}
		})
	}
}
