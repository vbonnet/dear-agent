//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsLogInspectionFailure(t *testing.T) {
	for _, withNeighbor := range []bool{false, true} {
		name := "only locked log"
		if withNeighbor {
			name = "locked log and eligible neighbor"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			setLogHome(t, home)
			dir := filepath.Join(home, ".local", "state", "dear-agent")
			locked := filepath.Join(dir, "a.log")
			history := locked + ".20000101-000000.gz"
			other := filepath.Join(dir, "b.log")
			putLog(t, locked)
			putLog(t, history)
			if withNeighbor {
				putLog(t, other)
			}
			func() {
				path, err := windows.UTF16PtrFromString(locked)
				if err != nil {
					t.Fatal(err)
				}
				// Hold write and delete access without sharing. No delete is
				// requested. Readers must still respect both sharing modes.
				handle, err := windows.CreateFile(path, windows.GENERIC_WRITE|windows.DELETE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(handle)
				if info, err := os.Lstat(locked); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("expected readable attributes: %v, %v", info, err)
				}
				if f, err := os.Open(locked); err == nil {
					f.Close()
					t.Error("the test handle allowed a second reader")
				} else if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("unexpected open failure: %v", err)
				}
				var out, stderr bytes.Buffer
				code, err := run([]string{"--max-size", "1B"}, &out, &stderr)
				if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte("inspect links for "+locked)) || bytes.Contains(out.Bytes(), []byte("no matching log files")) {
					t.Errorf("exit %d, error %v, output %q, stderr %q", code, err, out.String(), stderr.String())
				}
				// Explicit selection gets as far as rotation. A successful
				// neighbor may prune only its own history in this directory.
				wantLog(t, history, testLogContent)
				if withNeighbor {
					wantLog(t, other, "")
					putLog(t, other+".20000101-000000.gz")
				}
				out.Reset()
				stderr.Reset()
				code, err = run([]string{"--max-size", "1B", filepath.Join(dir, "*.log")}, &out, &stderr)
				if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte("rotate "+locked)) {
					t.Errorf("explicit exit %d, error %v, stderr %q", code, err, stderr.String())
				}
				if withNeighbor {
					if _, err := os.Stat(other + ".20000101-000000.gz"); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("eligible neighbor history was not pruned: %v", err)
					}
				}
			}()
			wantLog(t, locked, testLogContent)
			wantLog(t, history, testLogContent)
			if withNeighbor {
				wantLog(t, other, "")
			}
		})
	}
}

// A deny-share directory handle exercises the Windows equivalent of the
// Unix permission test without changing ACLs or requiring elevated access.
func TestWindowsDirectoryDiscoveryFailure(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	state := filepath.Join(home, ".local", "state", "dear-agent")
	log := filepath.Join(state, "run.log")
	putLog(t, log)
	path, err := windows.UTF16PtrFromString(state)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if _, err := os.ReadDir(state); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("expected directory sharing denial, got %v", err)
	}
	checkBlockedDirectory(t, state)
	wantLog(t, log, testLogContent)
}
