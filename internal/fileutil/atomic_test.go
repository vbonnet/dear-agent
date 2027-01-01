package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAtomicWrite_CreatesFileWithContentAndPerm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	want := []byte("hello: world\n")
	if err := AtomicWrite(path, want, 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("content = %q, want %q", got, want)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("perm = %o, want 600", info.Mode().Perm())
	}
}

func TestAtomicWrite_OverwritesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	if err := AtomicWrite(path, []byte("v1"), 0o644); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWrite(path, []byte("version-two-longer"), 0o644); err != nil {
		t.Fatalf("second write: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "version-two-longer" {
		t.Errorf("content = %q, want overwrite", got)
	}
}

func TestAtomicWrite_CreatesMissingParentDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "deeper", "state.yaml")

	if err := AtomicWrite(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file to exist: %v", err)
	}
}

// The kernel follows link before applying "..". A lexical parent would
// create a sibling of real and sync that directory instead.
func TestAtomicWrite_FollowsLinkBeforeDotDotInPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this case exercises Unix path resolution")
	}
	base := t.TempDir()
	deep := filepath.Join(base, "real", "existing")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(deep, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, name := range []string{"new", "existing"} {
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(base, "real", name)
			var lastSync string
			err := atomicWrite(link+"/../"+name+"/state", []byte("saved"), 0o600, func(dir string) error {
				lastSync = dir
				return SyncDir(dir)
			})
			if err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(parent, "state")); err != nil || string(data) != "saved" {
				t.Fatalf("read published state = %q, %v", data, err)
			}
			if got, want := resolvedDir(t, lastSync), resolvedDir(t, parent); got != want {
				t.Errorf("synced %s after rename, want %s", got, want)
			}
			if _, err := os.Stat(filepath.Join(base, name)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("unexpected lexical parent for %s: %v", name, err)
			}
		})
	}
}

// TestAtomicWrite_NoTempLeftBehind verifies the temp file is renamed away (not
// left as clutter) on the success path.
func TestAtomicWrite_NoTempLeftBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")

	if err := AtomicWrite(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.yaml" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dir contents = %v, want exactly [state.yaml]", names)
	}
}

func TestAtomicWrite_PublishesFinalModeBeforeDirectorySync(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ordered.txt")
	want := []byte("durable contents")
	wantErr := errors.New("directory sync failed")
	called := false

	err := atomicWrite(path, want, 0o640, func(synced string) error {
		if synced != dir {
			return nil // the parent ancestry, synced before the write
		}
		called = true
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("file was not published before the directory sync: %v", readErr)
		}
		if string(got) != string(want) {
			t.Fatalf("published content = %q, want %q", got, want)
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat published file: %v", statErr)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
			t.Fatalf("published perm = %o, want 640", info.Mode().Perm())
		}
		return wantErr
	})
	if !called {
		t.Fatal("AtomicWrite did not sync the destination directory")
	}
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "sync parent directory") {
		t.Fatalf("AtomicWrite error = %v, want the directory-sync failure", err)
	}
}

func TestSyncDir_RejectsMissingDirectory(t *testing.T) {
	err := SyncDir(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("SyncDir error = %v, want a missing-directory error", err)
	}
}

// The sync callback receives real directories, even when the test's own
// temporary directory is reached through a symlink.
func resolvedDir(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// assertWholeAncestrySynced checks that every ancestor of dir, from the
// filesystem root down, was synced, each after its own parent.
func assertWholeAncestrySynced(t *testing.T, synced []string, dir string) {
	t.Helper()
	at := map[string]int{}
	for i, path := range synced {
		if _, dup := at[path]; !dup {
			at[path] = i
		}
	}
	abs := resolvedDir(t, dir)
	for child := abs; ; {
		parent := filepath.Dir(child)
		if parent == child {
			return
		}
		pi, ok := at[parent]
		if !ok {
			t.Fatalf("ancestor %q of %q was never synced: %v", parent, dir, synced)
		}
		if ci, ok := at[child]; ok && child != abs && ci < pi {
			t.Fatalf("synced %q before its parent %q: %v", child, parent, synced)
		}
		child = parent
	}
}

func recordSyncs(synced *[]string) func(string) error {
	return func(path string) error {
		*synced = append(*synced, path)
		return nil
	}
}

func TestMkdirAllDurable_SyncsWholeAncestryTopDown(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "first", "nested")
	var synced []string

	if err := mkdirAllDurable(nested, 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("mkdirAllDurable: %v", err)
	}
	assertWholeAncestrySynced(t, synced, nested)
	if info, err := os.Stat(nested); err != nil || !info.IsDir() {
		t.Fatalf("stat created directory = (%v, %v), want a directory", info, err)
	}
}

// Windows also accepts forward slashes. Each directory in that spelling
// still needs its own entry persisted.
func TestMkdirAllDurable_SyncsSlashSeparatedAncestors(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "first", "second", "nested")
	var synced []string
	if err := mkdirAllDurable(filepath.ToSlash(nested), 0o700, recordSyncs(&synced)); err != nil {
		t.Fatal(err)
	}
	assertWholeAncestrySynced(t, synced, nested)
}

func TestMkdirAllDurable_AnchorsPaths(t *testing.T) {
	base := resolvedDir(t, t.TempDir())
	t.Chdir(base)
	// A leading separator starts at the volume root. On Windows, a drive
	// letter without a separator starts at that drive's current directory.
	volume := filepath.VolumeName(base)
	rooted := strings.TrimPrefix(base, volume)
	paths := map[string]string{
		"relative": filepath.Join("relative", "sub"),
		"rooted":   filepath.Join(rooted, "rooted", "sub"),
		"slash":    filepath.ToSlash(filepath.Join(rooted, "slash", "sub")),
	}
	if strings.HasSuffix(volume, ":") {
		paths["drive"] = volume + filepath.Join("drive", "sub")
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			var synced []string
			if err := mkdirAllDurable(path, 0o700, recordSyncs(&synced)); err != nil {
				t.Fatal(err)
			}
			assertWholeAncestrySynced(t, synced, filepath.Join(base, name, "sub"))
		})
	}
}

// A directory that already exists may have been made by a concurrent writer
// that has not synced its parent yet, so its presence must not skip the sync.
func TestMkdirAllDurable_ResyncsAncestryOfExistingDirectory(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "first", "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	var synced []string

	if err := mkdirAllDurable(nested, 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("mkdirAllDurable: %v", err)
	}
	assertWholeAncestrySynced(t, synced, nested)
}

func TestMkdirAllDurable_RetryAfterFailedSyncResyncsAncestry(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(resolvedDir(t, base), "first")
	nested := filepath.Join(base, "first", "nested")
	wantErr := errors.New("directory sync failed")

	err := mkdirAllDurable(nested, 0o700, func(path string) error {
		if path == first {
			return wantErr
		}
		return nil
	})
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "persist directory entry in "+first) {
		t.Fatalf("mkdirAllDurable error = %v, want the failed sync of %s", err, first)
	}

	var synced []string
	if err := mkdirAllDurable(nested, 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("retry: %v", err)
	}
	assertWholeAncestrySynced(t, synced, nested)
}

func TestAtomicWrite_RefusesDeniedAncestorPersistence(t *testing.T) {
	for _, op := range []string{"sync", "close"} {
		t.Run(op, func(t *testing.T) {
			ancestor := resolvedDir(t, t.TempDir())
			path := filepath.Join(ancestor, "nested", "state")
			if err := AtomicWrite(path, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			denied := &fs.PathError{Op: op, Path: ancestor, Err: fs.ErrPermission}
			err := atomicWrite(path, []byte("replacement"), 0o600, func(dir string) error {
				if dir == ancestor {
					return fmt.Errorf("persist directory: %w", denied)
				}
				return SyncDir(dir)
			})
			if !errors.Is(err, denied) {
				t.Errorf("AtomicWrite returned %v, want the denied %s", err, op)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "original" {
				t.Fatalf("destination after refusal = %q, %v", got, err)
			}
		})
	}
}

func TestAtomicWrite_ThroughSearchOnlyAncestor(t *testing.T) {
	base := t.TempDir()
	nested := filepath.Join(base, "writable")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(base, 0o700); err != nil {
			t.Error(err)
		}
	})
	// Only exercise the exception on systems that enforce directory read access.
	if dir, err := os.Open(base); err == nil {
		_ = dir.Close()
		t.Skip("directory can still be opened")
	} else if !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	path := filepath.Join(nested, "state")
	if err := AtomicWrite(path, []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "saved" {
		t.Fatalf("destination = %q, %v", got, err)
	}
}

func TestMkdirAllDurable_SkipsAncestorItCannotOpen(t *testing.T) {
	for _, op := range []string{"open", "CreateFile", "GetFileAttributesEx"} {
		t.Run(op, func(t *testing.T) {
			base := t.TempDir()
			nested := filepath.Join(base, "first", "nested")
			parent := filepath.Dir(resolvedDir(t, base))
			denied := false
			var synced []string

			err := mkdirAllDurable(nested, 0o700, func(path string) error {
				synced = append(synced, path)
				if path == parent {
					denied = true
					return &dirAccessError{&fs.PathError{Op: op, Path: path, Err: fs.ErrPermission}}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("mkdirAllDurable with an unreadable ancestor: %v", err)
			}
			if !denied {
				t.Fatalf("never exercised the permission error at %s", parent)
			}
			assertWholeAncestrySynced(t, synced, nested)
		})
	}
}

// With /base/link pointing at /base/target/new, the entry that holds "new"
// is in /base/target, which the lexical path never passes through.
func TestMkdirAllDurable_SyncsAncestryOfSymlinkTarget(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target", "new")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	// A target rooted without a drive belongs to the link's volume.
	if err := os.Symlink(strings.TrimPrefix(target, filepath.VolumeName(target)), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var synced []string

	nested := filepath.Join(link, "sub")
	if err := mkdirAllDurable(nested, 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("mkdirAllDurable through a symlink: %v", err)
	}
	// The link itself is not a directory to sync; the directory holding it
	// is, and so is every real directory on the resolved path.
	realBase := resolvedDir(t, base)
	if !slices.Contains(synced, realBase) {
		t.Fatalf("synced = %v, want %s, which holds the link", synced, realBase)
	}
	assertWholeAncestrySynced(t, synced, nested)
}

// With /base/link -> /base/b/hop and /base/b/hop -> /base/c/new, the entry
// "hop" lives in /base/b, which neither the lexical nor the final resolved
// path passes through.
func TestMkdirAllDurable_SyncsDirectoriesHoldingIntermediateLinks(t *testing.T) {
	base := t.TempDir()
	final := filepath.Join(base, "c", "new")
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(base, "b", "hop")
	if err := os.Symlink(final, hop); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(hop, link); err != nil {
		t.Fatal(err)
	}
	var synced []string

	if err := mkdirAllDurable(filepath.Join(link, "sub"), 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("mkdirAllDurable through two links: %v", err)
	}
	realBase := resolvedDir(t, base)
	for _, want := range []string{filepath.Join(realBase, "b"), filepath.Join(realBase, "c", "new")} {
		if !slices.Contains(synced, want) {
			t.Fatalf("synced = %v, want %s (it holds an entry on the way)", synced, want)
		}
	}
	assertWholeAncestrySynced(t, synced, filepath.Join(realBase, "c", "new", "sub"))
}

// With /base/a/mid -> /base/b/deep and /base/a/link -> mid/../leaf, the
// kernel reaches /base/b/leaf: ".." applies after mid is followed. A lexical
// clean would wrongly look for /base/a/leaf.
func TestMkdirAllDurable_FollowsLinkBeforeDotDotInTarget(t *testing.T) {
	base := resolvedDir(t, t.TempDir())
	deep := filepath.Join(base, "b", "deep")
	leaf := filepath.Join(base, "b", "leaf")
	for _, dir := range []string{deep, leaf, filepath.Join(base, "a")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(deep, filepath.Join(base, "a", "mid")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	link := filepath.Join(base, "a", "link")
	if err := os.Symlink("mid/../leaf", link); err != nil {
		t.Fatal(err)
	}
	var synced []string

	if err := mkdirAllDurable(link+string(filepath.Separator)+"sub", 0o700, recordSyncs(&synced)); err != nil {
		t.Fatalf("mkdirAllDurable through mid/../leaf: %v", err)
	}
	if _, err := os.Stat(filepath.Join(leaf, "sub")); err != nil {
		t.Fatalf("directory was not created under %s: %v", leaf, err)
	}
	for _, want := range []string{filepath.Join(base, "a"), filepath.Join(base, "b"), leaf} {
		if !slices.Contains(synced, want) {
			t.Fatalf("synced = %v, want %s", synced, want)
		}
	}
	if slices.Contains(synced, filepath.Join(base, "a", "leaf")) {
		t.Fatalf("synced the lexically cleaned %s, which the kernel never reaches", filepath.Join(base, "a", "leaf"))
	}
}

func TestMkdirAllDurable_FailsOnSymlinkCycle(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	if err := mkdirAllDurable(filepath.Join(a, "sub"), 0o700, func(string) error { return nil }); err == nil {
		t.Fatal("mkdirAllDurable through a symlink cycle succeeded, want an error")
	}
	// The kernel can reject the cycle in MkdirAll before the walk starts.
	if _, err := entryHolders(a); err == nil {
		t.Fatal("entryHolders followed a symlink cycle without reporting an error")
	}
}

func TestMkdirAllDurable_RejectsFileInPath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := mkdirAllDurable(filepath.Join(file, "child"), 0o700, func(string) error { return nil })
	if err == nil {
		t.Fatal("mkdirAllDurable under a regular file succeeded, want an error")
	}
}

// A destination name near the filesystem's 255-byte limit must still be
// writable: the temp file may not carry the whole name.
func TestAtomicWrite_AcceptsNameNearFilenameLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("n", 250))
	if err := AtomicWrite(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("AtomicWrite with a 250-byte name: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "x" {
		t.Fatalf("read back = (%q, %v), want x", got, err)
	}
}

func TestTempPattern_CutsOnRuneBoundary(t *testing.T) {
	base := strings.Repeat("a", tempNameHintBytes-1) + "é-and-more"
	got := tempPattern(base)
	hint := strings.TrimSuffix(strings.TrimPrefix(got, ".tmp-"), "-*")
	if !utf8.ValidString(hint) || len(hint) > tempNameHintBytes {
		t.Fatalf("tempPattern(%q) = %q, want at most %d bytes of valid UTF-8", base, got, tempNameHintBytes)
	}
	if short := tempPattern("state.yaml"); short != ".tmp-state.yaml-*" {
		t.Fatalf("tempPattern(state.yaml) = %q, want the whole short name", short)
	}
}

func TestAtomicWrite_RefusesDirectoryAndRemovesReadOnlyStage(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "destination")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(dst, "keep")
	if err := os.WriteFile(original, []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := AtomicWrite(dst, []byte("replacement"), 0o400)
	if _, ok := errors.AsType[*os.LinkError](err); !ok {
		t.Fatalf("expected a failed rename, got %v", err)
	}
	if got, err := os.ReadFile(original); err != nil || string(got) != "saved" {
		t.Fatalf("existing destination = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected staging file, directory contains %v, %v", entries, err)
	}
}
