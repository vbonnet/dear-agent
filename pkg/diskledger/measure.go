// Package diskledger attributes disk growth to the agent run that caused it.
//
// The host loses disk on essentially every agent run: sandboxes, worktrees,
// per-run Go build caches and append-only logs are all created by a run and
// only sometimes reclaimed when it ends. Free-space thresholds cannot tell you
// WHICH run leaked, and they only fire once the disk is already nearly full --
// by then the evidence of who did it is long gone.
//
// A ledger inverts that. Each run opens an entry naming the paths it owns and
// what they measured at the time, and closes it when the run ends. An entry
// with positive growth after close or after its owner has stopped is a
// candidate for investigation.
//
// Measurements count blocks referenced by distinct inodes. External links
// and copy-on-write clones can keep those blocks allocated after deletion.
// Reclaim requires separate filesystem evidence.
package diskledger

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Usage is one measurement of a path.
//
// AllocatedBytes and ApparentBytes are both reported because they answer
// different questions and disagree in the cases that matter here. Apparent is
// the sum of file lengths; allocated is the sum of blocks the filesystem
// charged. Sparse files make apparent much larger than allocated (the Colima
// datadisk on this host is 100 GiB apparent and 18 GiB allocated). A caller
// that trusts either number alone will be wrong on one of those shapes, so the
// ledger records both and leaves the interpretation explicit.
type Usage struct {
	// AllocatedBytes counts referenced file and directory blocks. Other trees can share them.
	AllocatedBytes int64 `json:"allocated_bytes"`
	// ApparentBytes is the sum of file lengths over distinct inodes.
	ApparentBytes int64 `json:"apparent_bytes"`
	// Files counts distinct regular-file inodes reached under the path.
	Files int64 `json:"files"`
	// Dirs counts directories walked.
	Dirs int64 `json:"dirs"`
	// Missing records that the path did not exist. This is not an error: a
	// sandbox that is already gone measures zero, and that is the normal
	// result when reconciling a run that cleaned up correctly.
	Missing bool `json:"missing,omitempty"`
	// Partial records that the walk hit unreadable entries and the totals are
	// therefore a lower bound. A silent partial sum is how an accounting bug
	// hides, so callers can surface this rather than treat a truncated walk as
	// a shrinking tree.
	Partial bool `json:"partial,omitempty"`
}

// blockSize is the unit st_blocks is denominated in. POSIX fixes this at 512
// regardless of the filesystem's own block size.
const blockSize = 512

// Measure walks path and reports its usage.
//
// Symlinks are never followed: a link into another tree belongs to that tree,
// and following one would attribute another owner's bytes to this run (and can
// loop). Hardlinks to the same inode are counted once per measurement.
// This describes the tree's footprint and does not predict space freed.
//
// A missing path is reported as zero usage with Missing set, not as an error.
func Measure(path string) (Usage, error) {
	var u Usage

	root, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			u.Missing = true
			return u, nil
		}
		return u, err
	}

	err = filepath.WalkDir(path, u.visitor(path, root))
	return u, err
}

// visitor processes the entries from one directory listing. The metadata
// lookup may race a normal eviction between enumeration and accounting.
func (u *Usage) visitor(path string, root os.FileInfo) fs.WalkDirFunc {
	rootKey, _, haveDevice := statUsage(root)
	if !haveDevice {
		u.Partial = true
	}
	// Inodes already counted, so a hardlink or a second reference to the same
	// file does not get charged twice.
	seen := make(map[inodeKey]struct{})

	return func(name string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			u.noteEviction(name == path)
			return nil
		}
		if err != nil {
			// Best-effort: an unreadable subtree must not abort the whole
			// measurement, but it must be visible in the result.
			u.Partial = true
			//nolint:nilerr // deliberate: surfaced via u.Partial, not by aborting the walk
			return nil
		}
		if !d.IsDir() && d.Type() != 0 {
			return nil // Do not follow symlinks or inspect special files.
		}
		info, ierr := d.Info()
		if ierr != nil {
			if os.IsNotExist(ierr) {
				u.noteEviction(name == path)
				return skipEntry(d)
			}
			u.Partial = true
			return skipEntry(d)
		}
		key, alloc, ok := statUsage(info)
		if !ok {
			// No syscall-level stat available: fall back to apparent size
			// only, and mark the result partial so the gap is not silent.
			u.Partial = true
			if d.IsDir() {
				return filepath.SkipDir
			}
			u.ApparentBytes += info.Size()
			u.Files++
			return nil
		}
		if _, dup := seen[key]; dup || !haveDevice || key.dev != rootKey.dev {
			return skipEntry(d)
		}
		seen[key] = struct{}{}
		u.AllocatedBytes += alloc
		if d.IsDir() {
			u.Dirs++
		} else {
			u.Files++
			u.ApparentBytes += info.Size()
		}
		return nil
	}
}

// Concurrent cache eviction is routine. A vanished child contributes no
// bytes. A vanished root has the same meaning as one missing before the walk.
func (u *Usage) noteEviction(root bool) {
	if root {
		*u = Usage{Missing: true}
	}
}

// SkipDir on a file would also skip every remaining sibling.
func skipEntry(d fs.DirEntry) error {
	if d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// inodeKey identifies an inode uniquely across devices.
type inodeKey struct {
	dev uint64
	ino uint64
}

// statUsage extracts the inode identity and allocated bytes from a FileInfo.
// It returns ok=false when the platform stat is unavailable, so the caller can
// degrade explicitly instead of silently reporting zero.
func statUsage(info os.FileInfo) (key inodeKey, allocated int64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return inodeKey{}, 0, false
	}
	return inodeKey{dev: devKey(st), ino: uint64(st.Ino)},
		int64(st.Blocks) * blockSize,
		true
}

// Sub returns the usage delta a-b, floored at zero per field. It answers "how
// much did this path grow" without ever reporting negative growth, which would
// otherwise appear when a tree shrinks between samples.
func (u Usage) Sub(b Usage) Usage {
	nonNeg := func(x int64) int64 {
		if x < 0 {
			return 0
		}
		return x
	}
	return Usage{
		AllocatedBytes: nonNeg(u.AllocatedBytes - b.AllocatedBytes),
		ApparentBytes:  nonNeg(u.ApparentBytes - b.ApparentBytes),
		Files:          nonNeg(u.Files - b.Files),
		Dirs:           nonNeg(u.Dirs - b.Dirs),
		Partial:        u.Partial || b.Partial,
	}
}
