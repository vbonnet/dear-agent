package ops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeProc is a /proc in which process 100 works in /work.
func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	addProcess(t, root, "100")
	if err := os.Symlink("/work", filepath.Join(root, "100", "cwd")); err != nil {
		t.Fatal(err)
	}
	return root
}

func addProcess(t *testing.T, root, pid string) string {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProcessDirsFromProc_SkipsAProcessThatEnded(t *testing.T) {
	root := fakeProc(t)
	addProcess(t, root, "101")

	dirs, err := processDirsFromProc(root)

	if err != nil || !slices.Equal(dirs, []string{"/work"}) {
		t.Errorf("got %v, %v", dirs, err)
	}
}

// One process that is left out is one worktree that looks unused.
func TestProcessDirsFromProc_FailsWhenAProcessOfTheUserCannotBeRead(t *testing.T) {
	for name, hide := range map[string]func(t *testing.T, process string){
		"unreadable": func(t *testing.T, process string) {
			if err := os.WriteFile(filepath.Join(process, "cwd"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"permission denied": func(t *testing.T, process string) {
			if os.Geteuid() == 0 {
				t.Skip("root may read everything")
			}
			if err := os.Chmod(process, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(process, 0o700) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := fakeProc(t)
			hide(t, addProcess(t, root, "102"))

			dirs, err := processDirsFromProc(root)

			if err == nil || !strings.Contains(err.Error(), "process 102") {
				t.Errorf("got %v, %v, want an error that names process 102", dirs, err)
			}
		})
	}
}

// lsof exits with 1 whenever one process could not be inspected, which is most
// of the time. What it did list still counts, unless it never finished.
func TestProcessDirsFromLsof(t *testing.T) {
	const listing = `printf 'p100\nfcwd\nn/work\np101\nfcwd\nn/other\n'`
	for name, tc := range map[string]struct {
		lsof string
		want []string
		err  string
	}{
		"everything listed":           {listing, []string{"/work", "/other"}, ""},
		"one process left out":        {listing + "; exit 1", []string{"/work", "/other"}, ""},
		"nothing listed":              {"exit 0", nil, "no working directory"},
		"nothing listed and an error": {"exit 1", nil, "exit status 1"},
		"cut off after a part":        {listing + "; exec sleep 60", nil, context.DeadlineExceeded.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "lsof"), []byte("#!/bin/sh\n"+tc.lsof+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			limit := time.Minute
			if tc.err == context.DeadlineExceeded.Error() {
				limit = time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()

			dirs, err := processDirsFromLsof(ctx)

			if !slices.Equal(dirs, tc.want) {
				t.Errorf("dirs = %v, want %v", dirs, tc.want)
			}
			if (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
		})
	}
}
