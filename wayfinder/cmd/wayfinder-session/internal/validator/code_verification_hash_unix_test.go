//go:build unix

package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestGate9HashHoldsOneDescriptorAtATime hashes more files than the process
// may hold open at once. Before, each file's Close was deferred to the end of
// the whole hash, so every file stayed open and a large repository failed with
// "too many open files" instead of being verified.
//
// It lowers this process's open-file limit, so it must not run in parallel.
func TestGate9HashHoldsOneDescriptorAtATime(t *testing.T) {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skipf("cannot count open descriptors: %v", err)
	}
	const headroom = 32
	limit := uint64(len(entries) + headroom)

	root := t.TempDir()
	var files []string
	for i := range 4 * headroom {
		path := filepath.Join(root, fmt.Sprintf("f%03d.go", i))
		mustWrite(t, path, fmt.Sprintf("package p // %d\n", i))
		files = append(files, path)
	}

	var saved syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &saved); err != nil {
		t.Fatalf("getrlimit: %v", err)
	}
	if saved.Cur < limit {
		t.Skipf("open-file limit %d is already below %d", saved.Cur, limit)
	}
	lowered := saved
	lowered.Cur = limit
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Fatalf("setrlimit: %v", err)
	}
	_, hashErr := calculateFilesHash(root, files)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &saved); err != nil {
		t.Fatalf("restore open-file limit: %v", err)
	}

	if hashErr != nil {
		t.Fatalf("hashing %d files under an open-file limit of %d: %v", len(files), limit, hashErr)
	}
}
