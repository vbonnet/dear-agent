// Package fileutil provides shared file-writing helpers for dear-agent.
//
// It lives at the module root (rather than under any one command's internal
// tree) so every subpackage — wayfinder, agm, engram — can reuse the same
// crash-safe write path instead of reinventing temp-file-then-rename locally.
package fileutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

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
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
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

// MkdirAllDurable creates every missing directory component of path and
// persists each new directory entry in its parent before returning. Syncing
// only the deepest directory is not enough: after a power loss its parent can
// forget the name even though files inside it were synced.
//
// If a parent sync fails, the directories this call created are removed again
// (deepest first, and only while empty), so a retry recreates and re-syncs
// them instead of finding them present and returning success over an
// ancestry that was never made durable.
func MkdirAllDurable(path string, perm os.FileMode) error {
	return mkdirAllDurable(path, perm, SyncDir)
}

func mkdirAllDurable(path string, perm os.FileMode, syncDir func(string) error) error {
	clean := filepath.Clean(path)
	missing, err := missingComponents(clean)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		return nil
	}

	if err := os.MkdirAll(clean, perm); err != nil {
		return err
	}
	// Persist from the highest newly created component downward, so each
	// child is synced only after the name that reaches its parent is durable.
	for _, created := range slices.Backward(missing) {
		if err := syncDir(filepath.Dir(created)); err != nil {
			syncErr := fmt.Errorf("sync parent of created directory %s: %w", created, err)
			return errors.Join(syncErr, removeCreated(missing))
		}
	}
	return nil
}

// missingComponents lists the components of clean that do not exist yet,
// deepest first.
func missingComponents(clean string) ([]string, error) {
	var missing []string
	for current := clean; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return nil, fmt.Errorf("path component %s is not a directory", current)
			}
			return missing, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect directory %s: %w", current, err)
		}
		missing = append(missing, current)
		if parent := filepath.Dir(current); parent == current {
			return nil, fmt.Errorf("no existing parent for directory %s", clean)
		}
	}
}

// removeCreated undoes a partial MkdirAllDurable, deepest first. A directory
// that something else filled in the meantime is left alone: os.Remove refuses
// a non-empty directory, and that refusal is not a cleanup failure.
func removeCreated(created []string) error {
	var errs []error
	for _, dir := range created {
		err := os.Remove(dir)
		if err == nil || errors.Is(err, os.ErrNotExist) || hasEntries(dir) {
			continue
		}
		errs = append(errs, fmt.Errorf("remove partially created directory %s: %w", dir, err))
	}
	return errors.Join(errs...)
}

func hasEntries(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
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
