// Package diskledger measures the footprint of a filesystem tree.
// Referenced blocks can survive deletion through other links or clones.
package diskledger

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Usage reports distinct files and directories on one device.
type Usage struct {
	// AllocatedBytes counts blocks referenced by files and directories.
	AllocatedBytes int64 `json:"allocated_bytes"`
	// ApparentBytes sums regular file lengths, including sparse regions.
	ApparentBytes int64 `json:"apparent_bytes"`
	Files         int64 `json:"files"`
	Dirs          int64 `json:"dirs"`
	// Missing is a confirmed absent root. Partial indicates an incomplete walk.
	Missing bool `json:"missing,omitempty"`
	Partial bool `json:"partial,omitempty"`
}

// Measure counts inode usage without following symlinks or crossing devices.
// An absent root returns a missing measurement. Unreadable descendants leave
// the readable total intact and mark it partial.
func Measure(path string) (Usage, error) {
	root, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Usage{Missing: true}, nil
	}
	if err != nil {
		return Usage{}, err
	}
	var u Usage
	err = filepath.WalkDir(path, u.visitor(path, root))
	return u, err
}

func (u *Usage) visitor(path string, root os.FileInfo) fs.WalkDirFunc {
	base, ok := root.Sys().(*syscall.Stat_t)
	if !ok || base == nil {
		u.Partial = true
	}
	// All counted inodes are on the root device, so the inode number alone
	// identifies a repeat. Directory aliases must also stop descent.
	seen := make(map[uint64]struct{})
	return func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			u.noteError(name == path, err)
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			u.noteError(name == path, err)
			return skipEntry(d)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return skipEntry(d)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st == nil || base == nil {
			u.Partial = true
			return skipEntry(d)
		}
		if devKey(st) != devKey(base) {
			return skipEntry(d)
		}
		ino := uint64(st.Ino)
		if _, counted := seen[ino]; counted {
			return skipEntry(d)
		}
		seen[ino] = struct{}{}
		u.AllocatedBytes += int64(st.Blocks) * 512
		if info.IsDir() {
			u.Dirs++
		} else {
			u.Files++
			u.ApparentBytes += info.Size()
		}
		return nil
	}
}

// A child evicted between listing and lookup consumes no more space here.
func (u *Usage) noteError(root bool, err error) {
	if !errors.Is(err, fs.ErrNotExist) {
		u.Partial = true
	} else if root {
		*u = Usage{Missing: true}
	}
}

// WalkDir interprets SkipDir on a file as skipping every remaining sibling.
func skipEntry(d fs.DirEntry) error {
	if d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}
