package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstall_FirstCopy(t *testing.T) {
	t.Run("new executable", func(t *testing.T) {
		h := newHookHost(t)
		if code := h.run(t); code != 0 {
			t.Fatalf("first install exited %d", code)
		}
		requireHook(t, h.installed, currentHook)
		if st, err := os.Stat(h.installed); err != nil {
			t.Fatal(err)
		} else if st.Mode().Perm()&0o111 == 0 {
			t.Error("git cannot execute the installed hook")
		}
	})
	t.Run("managed directory", func(t *testing.T) {
		h := newHookHost(t)
		h.chezmoiManages(t, ".config/git/hooks\n")
		if code := h.run(t); code != 3 {
			t.Errorf("managed directory returned %d, want 3", code)
		}
		if _, err := os.Lstat(h.installed); !os.IsNotExist(err) {
			t.Errorf("wrote a hook into a managed directory: %v", err)
		}
	})
	t.Run("dangling link", func(t *testing.T) {
		h := newHookHost(t)
		if err := os.MkdirAll(filepath.Dir(h.installed), 0o755); err != nil {
			t.Fatal(err)
		}
		const target = "not-yet-synced"
		if err := os.Symlink(target, h.installed); err != nil {
			t.Fatal(err)
		}
		if code := h.run(t); code == 0 {
			t.Error("installer mistook an existing link for a vacant path")
		}
		if got, err := os.Readlink(h.installed); err != nil || got != target {
			t.Errorf("original link was lost: target %q, error %v", got, err)
		}
	})
}

// A failed ownership query must be distinguishable from a working chezmoi
// reporting an empty list. Refresh is advisory, but an explicit install fails.
func TestInstall_UnknownOwnership(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		name := "initial install"
		var args []string
		if refresh {
			name = "refresh"
			args = []string{"--refresh"}
		}
		t.Run(name, func(t *testing.T) {
			h := newHookHost(t)
			if refresh {
				writeFile(t, h.installed, shippedHook, 0o755)
			}
			writeFile(t, filepath.Join(h.home, "bin", "chezmoi"), "#!/bin/sh\nexit 1\n", 0o755)
			out, err := os.CreateTemp(h.home, "output")
			if err != nil {
				t.Fatal(err)
			}
			code := run(args, out, out)
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
			result, err := os.ReadFile(out.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(result), "chezmoi") {
				t.Errorf("missing ownership diagnostic: %s", result)
			}
			if refresh {
				if code != 0 {
					t.Errorf("skipped refresh exited %d", code)
				}
				requireHook(t, h.installed, shippedHook)
			} else {
				if code == 0 {
					t.Error("wrote without confirming ownership")
				}
				if _, err := os.Lstat(h.installed); !os.IsNotExist(err) {
					t.Errorf("unexpected hook after failed ownership query: %v", err)
				}
			}
		})
	}
}
