//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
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
				user, err := windows.GetCurrentProcessToken().GetTokenUser()
				if err != nil {
					t.Fatal(err)
				}
				// Deny read-data only on the new fixture. The inherited access
				// still permits attribute lookup and restoration of its ACL.
				sid := "*" + user.User.Sid.String()
				acl := func(args ...string) {
					t.Helper()
					out, err := exec.CommandContext(t.Context(), "icacls.exe", append([]string{locked}, args...)...).CombinedOutput()
					if err != nil {
						t.Fatalf("configure test file permissions: %v, %s", err, out)
					}
				}
				acl("/deny", sid+":(RD)")
				defer acl("/remove:d", sid)
				if info, err := os.Lstat(locked); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("expected readable attributes: %v, %v", info, err)
				}
				if f, err := os.Open(locked); err == nil {
					f.Close()
					t.Fatal("expected data access to be denied")
				} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Fatalf("unexpected open failure: %v", err)
				}
				var out, stderr bytes.Buffer
				code, err := run([]string{"--max-size", "1B"}, &out, &stderr)
				if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte(locked)) || bytes.Contains(out.Bytes(), []byte("no matching log files")) {
					t.Errorf("exit %d, error %v, output %q, stderr %q", code, err, out.String(), stderr.String())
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
