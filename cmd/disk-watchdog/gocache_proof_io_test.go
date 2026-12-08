package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
