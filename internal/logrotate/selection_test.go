package logrotate

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSelectedRetentionRequiresALiveName(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "one.log.20000101-000000.gz")
	require.NoError(t, os.WriteFile(old, []byte("history"), 0o600))
	link := filepath.Join(dir, "one.log.20000101-000001.gz")
	if err := os.Symlink(old, link); err != nil {
		const privilegeNotHeld = syscall.Errno(1314) // ERROR_PRIVILEGE_NOT_HELD
		if runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld) {
			t.Skipf("host requires privilege to create a symlink: %v", err)
		}
		t.Fatal(err)
	}
	r := New(Config{})
	for _, names := range [][]string{nil, {}, {"other.log"}} {
		require.NoError(t, r.PruneSelected(dir, names))
		if got, err := os.ReadFile(old); err != nil || string(got) != "history" {
			t.Fatalf("history changed for %v: %q %v", names, got, err)
		}
	}
	require.NoError(t, r.PruneSelected(dir, []string{"one.log"}))
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("selected history remains: %v", err)
	}
	if _, err := os.Readlink(link); err != nil {
		t.Errorf("linked entry changed: %v", err)
	}
}

func TestEmptySelectionNeedsNoDirectoryAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	for _, names := range [][]string{nil, {}} {
		if err := New(Config{}).PruneSelected(path, names); err != nil {
			t.Errorf("no logs selected: %v", err)
		}
	}
}

func TestSelectedRetentionLimitsEachLiveName(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	rotator := New(Config{MaxFiles: 1, now: func() time.Time { return now }})
	old := ".20260104-100000.gz"
	newer := ".20260105-100000"
	names := []string{"first.log", "second.log", "untouched.log"}
	for _, name := range names {
		for _, suffix := range []string{old, newer} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+suffix), nil, 0o600))
		}
	}
	require.NoError(t, rotator.PruneSelected(dir, names[:2]))
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name+newer)); err != nil {
			t.Error(err)
		}
		_, err := os.Stat(filepath.Join(dir, name+old))
		if name == "untouched.log" {
			if err != nil {
				t.Errorf("unselected history should be retained: %v", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("old history for %s should be pruned: %v", name, err)
		}
	}
}
