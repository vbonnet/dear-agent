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

func atomicWrite(path string, data []byte, perm os.FileMode, syncDir func(string) error) error {
	dir := filepath.Dir(path)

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
// When the path runs through a symlink, the ancestry of the resolved target
// is synced too, since that is where the real directories' entries live.
//
// An existing ancestor that the caller cannot open is skipped. The caller
// cannot have created it, and its entry is its owner's to persist.
func MkdirAllDurable(path string, perm os.FileMode) error {
	return mkdirAllDurable(path, perm, SyncDir)
}

func mkdirAllDurable(path string, perm os.FileMode, syncDir func(string) error) error {
	clean, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve directory %s: %w", path, err)
	}
	if err := os.MkdirAll(clean, perm); err != nil {
		return err
	}
	// A symlink on the way means the entries that reach the directory are
	// split between the lexical path (which holds the links) and the resolved
	// one (which holds the real directories). Both have to be durable.
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return fmt.Errorf("resolve directory %s: %w", clean, err)
	}
	seen := map[string]bool{}
	for _, path := range []string{clean, resolved} {
		// Persist from the root downward, so each name is durable before
		// the name beneath it.
		for _, parent := range slices.Backward(ancestors(path)) {
			if seen[parent] {
				continue
			}
			seen[parent] = true
			err := syncDir(parent)
			if err == nil || errors.Is(err, fs.ErrPermission) {
				continue
			}
			return fmt.Errorf("persist directory entry in %s: %w", parent, err)
		}
	}
	return nil
}

// ancestors lists every parent of an absolute path, nearest first, ending at
// the root.
func ancestors(clean string) []string {
	var parents []string
	for current := clean; ; {
		parent := filepath.Dir(current)
		if parent == current {
			return parents
		}
		parents = append(parents, parent)
		current = parent
	}
}

// SyncDir persists directory-entry changes such as file creation, rename, and
// removal. Syncing a file alone does not make the name that reaches it durable
// across a power loss.
//
// On Windows it only checks that the directory exists: Go cannot fsync a
// directory handle there, and NTFS journals directory entries itself.
func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("open directory for sync: %w", err)
		}
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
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
