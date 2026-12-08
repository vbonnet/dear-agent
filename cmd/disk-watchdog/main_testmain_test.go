package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hostGoCaches are the host's real canonical caches, resolved from the
// environment the test binary started with, before TestMain isolates it.
var hostGoCaches []string

// TestMain isolates every test in this package from the host's real Go
// caches.
//
// Full-run tests force a disk breach (--free-warn-gb 9999999) and, unless they
// pass --go-cache-dirs, inherit defaultGoCacheDirs(). On a host whose real
// GOCACHE is over the 20 GiB budget, such a test used to empty that cache. The
// environment is pointed at a throwaway directory so the defaults resolve to
// paths that do not exist, and canonicalCacheTrimGuard refuses any trim that
// still reaches a real cache, whichever route a future test takes to it.
func TestMain(m *testing.M) {
	os.Exit(runIsolatedFromHostCaches(m))
}

func runIsolatedFromHostCaches(m *testing.M) int {
	hostGoCaches = resolveHostGoCaches()

	tmp, err := os.MkdirTemp("", "disk-watchdog-test-caches-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: cannot create isolated cache dir: %v\n", err)
		return 1
	}
	defer os.RemoveAll(tmp)
	for name, value := range map[string]string{
		"GOCACHE":             filepath.Join(tmp, "go-build"),
		"GOLANGCI_LINT_CACHE": filepath.Join(tmp, "golangci-lint"),
		"XDG_CACHE_HOME":      filepath.Join(tmp, "xdg-cache"),
	} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: cannot set %s: %v\n", name, err)
			return 1
		}
	}

	canonicalCacheTrimGuard = refuseHostGoCaches
	return m.Run()
}

// resolveHostGoCaches lists every path the watchdog could treat as the host's
// canonical cache: the configured defaults, the toolchain's effective GOCACHE,
// and the conventional locations they fall back to.
func resolveHostGoCaches() []string {
	var paths []string
	add := func(p string) {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	for d := range strings.SplitSeq(defaultGoCacheDirs(), ",") {
		add(d)
	}
	add(effectiveGoEnv("GOCACHE"))
	if cacheHome, err := os.UserCacheDir(); err == nil {
		add(filepath.Join(cacheHome, "go-build"))
		add(filepath.Join(cacheHome, "golangci-lint"))
		add(filepath.Join(xdgCacheHome(cacheHome), "dear-agent", "golangci-lint"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".cache", "go-build"))
		add(filepath.Join(home, ".cache", "golangci-lint"))
	}
	return paths
}

func refuseHostGoCaches(dirs []string) {
	if dir, host, ok := overlapsHostCache(dirs, hostGoCaches); ok {
		panic(fmt.Sprintf("test reached the host's real Go cache: configured %q overlaps %q; "+
			"a test must use a t.TempDir cache or --go-cache-dirs \"\"", dir, host))
	}
}

// overlapsHostCache reports the first configured dir that is, contains, or
// lies inside a protected path, comparing both the spelled and the
// symlink-resolved forms.
func overlapsHostCache(dirs, protected []string) (dir, host string, ok bool) {
	for _, d := range dirs {
		for _, p := range protected {
			for _, dd := range pathForms(d) {
				for _, pp := range pathForms(p) {
					if within(dd, pp) || within(pp, dd) {
						return d, p, true
					}
				}
			}
		}
	}
	return "", "", false
}

func pathForms(p string) []string {
	abs, err := filepath.Abs(strings.TrimSpace(p))
	if err != nil || strings.TrimSpace(p) == "" {
		return nil
	}
	forms := []string{abs}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs {
		forms = append(forms, resolved)
	}
	return forms
}

// within reports whether path is base or lies below it.
func within(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// The isolation must be complete: under the test environment, the defaults a
// full run inherits name none of the host's real caches.
func TestDefaultGoCacheDirsAreIsolatedFromHostCaches(t *testing.T) {
	if canonicalCacheTrimGuard == nil {
		t.Fatal("TestMain must install canonicalCacheTrimGuard")
	}
	dirs := strings.Split(defaultGoCacheDirs(), ",")
	if dir, host, ok := overlapsHostCache(dirs, hostGoCaches); ok {
		t.Fatalf("default --go-cache-dirs %q under test overlaps the host cache %q", dir, host)
	}
}

// The guard is what catches a future test that reaches a real cache by any
// route. It must fire before anything is read or deleted.
func TestCanonicalCacheTrimGuardRefusesHostCacheBeforeDeleting(t *testing.T) {
	protected := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	saved := hostGoCaches
	hostGoCaches = append(append([]string(nil), saved...), protected)
	t.Cleanup(func() { hostGoCaches = saved })

	for _, configured := range []string{protected, filepath.Dir(protected)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("trim of %s did not trip the host-cache guard", configured)
				}
			}()
			trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{configured}, MaxBytes: 0, Trim: true})
		}()
	}
	if n := nonEmptyShards(t, protected); n != 256 {
		t.Fatalf("the guard let the trim empty %d shard(s) of a protected cache", 256-n)
	}
}
