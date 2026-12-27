//go:build unix

// Package diskledger measures the footprint of a filesystem tree.
// Referenced blocks can survive deletion through other links or clones.
package diskledger

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const statBlockBytes = 512

// Usage reports distinct files and directories on one device.
type Usage struct {
	// AllocatedBytes counts blocks referenced by files and directories.
	AllocatedBytes int64 `json:"allocated_bytes"`
	// ApparentBytes sums regular file lengths, including sparse regions.
	ApparentBytes int64 `json:"apparent_bytes"`
	// Files counts distinct regular files.
	Files int64 `json:"files"`
	// Dirs counts distinct directories, including the root.
	Dirs int64 `json:"dirs"`
	// Missing is a confirmed absent root.
	Missing bool `json:"missing,omitempty"`
	// Partial indicates an incomplete walk.
	Partial bool `json:"partial,omitempty"`
}

// Measure counts inode usage without following symlinks or crossing devices.
// An absent root returns a missing measurement. Unreadable descendants leave
// the readable total intact and mark it partial.
func Measure(path string) (Usage, error) {
	return MeasureContext(context.Background(), path)
}

// MeasureContext is Measure with cancellation before lookup and between entries.
// It retains one inode number per distinct entry. WalkDir reads and sorts
// each directory before visiting the children, so a read can delay cancellation.
func MeasureContext(ctx context.Context, path string) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	// A final slash or /. asks Unix to follow even a root symlink.
	// Preserve the root, an empty input and the caller's parent traversal.
	requested := path
	for len(path) > 1 && (strings.HasSuffix(path, "/") || strings.HasSuffix(path, "/.")) {
		path = path[:len(path)-1]
	}
	root, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Usage{Missing: true}, nil
	}
	if err != nil {
		return Usage{}, err
	}
	if requested != path && !root.IsDir() && root.Mode()&fs.ModeSymlink == 0 {
		return Usage{}, &fs.PathError{Op: "lstat", Path: requested, Err: syscall.ENOTDIR}
	}
	var u Usage
	err = filepath.WalkDir(path, u.visitor(ctx, path, root))
	return u, err
}

func (u *Usage) visitor(ctx context.Context, path string, root os.FileInfo) fs.WalkDirFunc {
	base := unixStat(root)
	if base == nil {
		u.Partial = true
	}
	// All counted inodes are on the root device, so the inode number alone
	// identifies a repeat. Renames can repeat even a single-link file.
	seen := make(map[uint64]struct{})
	return func(name string, d fs.DirEntry, err error) error {
		if stop := ctx.Err(); stop != nil {
			u.Partial = true
			return stop
		}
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
		st := unixStat(info)
		if st == nil || base == nil {
			u.Partial = true
			return skipEntry(d)
		}
		if !sameDevice(st, base) {
			return skipEntry(d)
		}
		ino := uint64(st.Ino)
		if _, counted := seen[ino]; counted {
			return skipEntry(d)
		}
		seen[ino] = struct{}{}
		u.AllocatedBytes += int64(st.Blocks) * statBlockBytes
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

func unixStat(info os.FileInfo) *syscall.Stat_t {
	st, _ := info.Sys().(*syscall.Stat_t)
	return st
}

// Compare dev_t directly, preserving its full width on each Unix platform.
func sameDevice(a, b *syscall.Stat_t) bool { return a.Dev == b.Dev }
