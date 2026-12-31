// Package fileutil provides shared file-writing helpers for dear-agent.
//
// It lives at the module root (rather than under any one command's internal
// tree) so every subpackage — wayfinder, agm, engram — can reuse the same
// crash-safe write path instead of reinventing temp-file-then-rename locally.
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
	"unicode/utf8"
)

// tempNameHintBytes bounds how much of the destination name the temp file
// carries. The full name would make a destination that fits a 255-byte
// filename limit fail only because its temp name does not.
const tempNameHintBytes = 32

// AtomicWrite writes data to path atomically and durably: it writes to a temp
// file in the same directory, applies the requested permissions, fsyncs it,
// renames it over the destination and then fsyncs the directory. POSIX
// guarantees rename is atomic, so a reader (or a crash) never observes a
// half-written file — it sees either the old contents or the complete new
// contents. The directory sync is what makes the new name itself survive a
// power loss.
//
// Use this for state, config, and plan files where a partial write on crash
// would corrupt the artifact. It is not meant for append-only logs or streams.
func AtomicWrite(path string, data []byte, perm os.FileMode) error {
	return atomicWrite(path, data, perm, SyncDir)
}

// writeDir keeps Unix directory components intact so the kernel follows
// symlinks before applying "..". Split includes the final separator. Let
// Dir handle bare names, the root and Windows volume semantics.
func writeDir(path string) string {
	if dir, _ := filepath.Split(path); runtime.GOOS != "windows" && len(dir) > 1 {
		return dir[:len(dir)-1]
	}
	return filepath.Dir(path)
}

func atomicWrite(path string, data []byte, perm os.FileMode, syncDir func(string) error) error {
	dir := writeDir(path)

	// Ensure the parent directory exists, durably; CreateTemp below needs it,
	// and the rename target must share a filesystem with the temp file.
	if err := mkdirAllDurable(dir, 0o700, syncDir); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}

	// Create the temp file in the SAME directory as the destination so the
	// final rename stays within one filesystem (cross-device rename is not
	// atomic and fails with EXDEV).
	tmp, err := os.CreateTemp(dir, tempPattern(filepath.Base(path)))
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()

	// On any error path, clean up the temp file. Set tmp=nil on success so
	// this becomes a no-op once the rename has happened.
	defer func() {
		if tmp != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}

	// CreateTemp makes the file 0600. Apply the caller's permissions before
	// the sync, so the mode is part of the durable file state rather than a
	// metadata change that a crash could still lose.
	if err := tmp.Chmod(perm); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}

	// fsync before rename: without it, the rename can be persisted while the
	// data blocks are not, leaving an empty file after a power loss.
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file into place: %w", err)
	}
	tmp = nil // rename succeeded; suppress deferred cleanup

	if err := syncDir(dir); err != nil {
		return fmt.Errorf("sync parent directory %s: %w", dir, err)
	}
	return nil
}

// tempPattern names the temp file after the first bytes of the destination,
// cut on a rune boundary, so a stray temp file still says what it was for.
func tempPattern(base string) string {
	if len(base) > tempNameHintBytes {
		cut := tempNameHintBytes
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		base = base[:cut]
	}
	return ".tmp-" + base + "-*"
}

// MkdirAllDurable creates every missing directory component of path and then
// persists the directory entry of every component, from the root down, before
// returning.
//
// The whole ancestry is synced on every call, not only the components this
// call created. A directory's presence does not prove it is durable: another
// writer may have created it and not yet synced its parent, or an earlier
// attempt may have created it and then failed before syncing. Syncing a
// directory with no pending changes is cheap.
//
// When the path runs through symlinks, every directory that holds an entry
// on the way is synced: the ones holding the links, and the ones holding
// each intermediate and final target.
//
// An existing ancestor that the caller cannot open is skipped. An ancestor
// created here still needs a sync even if its mode or the umask denies reads.
func MkdirAllDurable(path string, perm os.FileMode) error {
	return mkdirAllDurable(path, perm, SyncDir)
}

func mkdirAllDurable(path string, perm os.FileMode, syncDir func(string) error) error {
	abs, err := rawAbs(path, "")
	if err != nil {
		return fmt.Errorf("resolve directory %s: %w", path, err)
	}
	// Only an existing holder qualifies for the access exception. Keep
	// MkdirAll's native path semantics and walk again after creation so we
	// also sync any entries made concurrently.
	var before *holderWalk
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		before = &holderWalk{seen: make(map[string]bool), missing: make(map[string]bool)}
		if _, err := before.resolve(abs); err != nil {
			return err
		}
		if err := os.MkdirAll(path, perm); err != nil {
			return err
		}
	}
	holders, err := entryHolders(abs)
	if err != nil {
		return err
	}
	// Persist from the root downward, so each name is durable before the
	// name beneath it: a real directory always has fewer components than
	// any directory inside it.
	slices.SortStableFunc(holders, func(a, b string) int {
		return strings.Count(a, string(filepath.Separator)) - strings.Count(b, string(filepath.Separator))
	})
	for _, dir := range holders {
		err := syncDir(dir)
		if err == nil {
			continue
		}
		// FILEUTIL-06 only exempts ancestors we could not open. Once open,
		// a denied sync or close means persistence is unconfirmed.
		if access, ok := errors.AsType[*dirAccessError](err); ok && errors.Is(access, fs.ErrPermission) &&
			(before == nil || (before.seen[dir] && !before.missing[dir])) {
			continue
		}
		return fmt.Errorf("persist directory entry in %s: %w", dir, err)
	}
	return nil
}

// rawAbs anchors path at the link's directory, or the working directory
// when base is empty. Keep ".." until earlier links have been followed.
func rawAbs(path, base string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	var err error
	if volume := filepath.VolumeName(path); volume != "" {
		// A drive-relative path like C:dir starts at that drive's working
		// directory. Ask Windows for the anchor alone, never the suffix.
		base, err = filepath.Abs(volume + ".")
		path = path[len(volume):]
	} else if base == "" {
		base, err = os.Getwd()
	}
	if err != nil {
		return "", err
	}
	if len(path) > 0 && os.IsPathSeparator(path[0]) {
		// A rooted name without a drive uses the containing volume's root.
		return filepath.VolumeName(base) + path, nil
	}
	return base + string(filepath.Separator) + path, nil
}

// maxSymlinkHops bounds symlink resolution, as the kernel's own ELOOP limit
// does, so a cycle fails instead of recursing forever.
const maxSymlinkHops = 40

// entryHolders walks an absolute path one component at a time, following
// every symlink, and returns each real directory that holds an entry the walk
// went through: the lexical parents, the directories holding each symlink,
// and those holding each intermediate and final link target. A crash that
// drops any one of those entries makes the path unreachable.
func entryHolders(abs string) ([]string, error) {
	w := &holderWalk{seen: map[string]bool{}}
	if _, err := w.resolve(abs); err != nil {
		return nil, err
	}
	return w.order, nil
}

type holderWalk struct {
	seen    map[string]bool
	order   []string
	hops    int
	missing map[string]bool // non-nil only for the walk before MkdirAll
}

func (w *holderWalk) record(dir string) {
	if !w.seen[dir] {
		w.seen[dir] = true
		w.order = append(w.order, dir)
	}
}

// resolve returns the real path of abs, recording every directory whose
// entry it read on the way.
func (w *holderWalk) resolve(abs string) (string, error) {
	// Normalize Windows separators on every walk, including link targets.
	// Cleaning the path here would resolve ".." before following symlinks.
	abs = filepath.FromSlash(abs)
	volume := filepath.VolumeName(abs)
	cur := volume + string(filepath.Separator)
	rest := strings.TrimPrefix(abs[len(volume):], string(filepath.Separator))
	for name := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			// cur is already a real directory, so its parent is the
			// one the kernel would reach.
			cur = filepath.Dir(cur)
			continue
		}
		w.record(cur)
		next := filepath.Join(cur, name)
		info, err := os.Lstat(next)
		if w.missing != nil && errors.Is(err, fs.ErrNotExist) {
			// A later ".." may bring us back to an existing directory.
			w.missing[next] = true
			cur = next
			continue
		}
		if err != nil {
			return "", fmt.Errorf("inspect path component %s: %w", next, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		w.hops++
		if w.hops > maxSymlinkHops {
			return "", fmt.Errorf("resolve %s: too many levels of symbolic links", abs)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("read symlink %s: %w", next, err)
		}
		target, err = rawAbs(target, cur)
		if err != nil {
			return "", fmt.Errorf("resolve symlink %s: %w", next, err)
		}
		if cur, err = w.resolve(target); err != nil {
			return "", err
		}
	}
	return cur, nil
}

// A directory lookup can report platform-specific operations such as
// CreateFile. Keep the phase separate from the underlying OS operation.
type dirAccessError struct{ cause error }

func (e *dirAccessError) Error() string { return "open directory for sync: " + e.cause.Error() }
func (e *dirAccessError) Unwrap() error { return e.cause }

// SyncDir persists directory-entry changes such as file creation, rename, and
// removal. Syncing a file alone does not make the name that reaches it durable
// across a power loss.
//
// On Windows it only checks that the directory exists: Go cannot fsync a
// directory handle there, and NTFS journals directory entries itself.
func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(path); err != nil {
			return &dirAccessError{err}
		}
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return &dirAccessError{err}
	}
	if err := dir.Sync(); err != nil {
		_ = dir.Close()
		return fmt.Errorf("sync directory: %w", err)
	}
	if err := dir.Close(); err != nil {
		return fmt.Errorf("close synced directory: %w", err)
	}
	return nil
}
