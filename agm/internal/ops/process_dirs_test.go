package ops

import (
	"context"
	"fmt"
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

// lsof may leave a process out without saying so. Its worktree would look unused,
// so a listing counts only when it has every process of the user that was running
// all along.
func TestProcessDirsFromLsof(t *testing.T) {
	const (
		listing = `printf 'p100\nfcwd\nn/work\np101\nfcwd\nn/other\n'`
		both    = "100 $me S sh\n101 $me Ss+ sh\n"
	)
	all := []string{"/work", "/other"}
	for name, tc := range map[string]struct {
		before, lsof, after string
		want                []string
		err                 string
	}{
		"everything listed":                  {both, listing, both, all, ""},
		"an error about something else":      {both, listing + "; exit 1", both, all, ""},
		"a process of someone else":          {both + "102 $other S sh\n", listing + "; exit 1", both + "102 $other S sh\n", all, ""},
		"a process that ended":               {both + "102 $me S sh\n", listing + "; exit 1", both, all, ""},
		"one that ended unnoticed":           {both + "102 $me S sh\n", listing, both + "102 $me Z sh\n", all, ""},
		"one that is stuck while it ends":    {both + "102 $me UE sh\n", listing, both + "102 $me UE sh\n", all, ""},
		"one that started meanwhile":         {both, listing, both + "102 $me S sh\n", all, ""},
		"a running process left out":         {both + "102 $me S sh\n", listing, both + "102 $me S sh\n", nil, "process 102"},
		"one that became another program":    {both + "102 $me S sh\n", listing, both + "102 $me S node\n", nil, "process 102"},
		"one left out with an error":         {both + "102 $me S sh\n", listing + "; exit 1", both + "102 $me S sh\n", nil, "process 102"},
		"one whose folder it cannot name":    {both + "102 $me S sh\n", listing + "; printf 'p102\\nfcwd\\nncwd info error\\n'", both + "102 $me S sh\n", nil, "process 102"},
		"nothing listed":                     {both, "exit 0", both, nil, "process 10"},
		"nothing listed and nothing to list": {"", "exit 1", "", nil, "not even this one"},
		"lsof was killed":                    {both, listing + "; kill -KILL $$", both, nil, "killed"},
		"cut off after a part":               {both, listing + "; exec sleep 60", both, nil, context.DeadlineExceeded.Error()},
		"the processes cannot be listed":     {"fail", listing, both, nil, "ps"},
		"nor a second time":                  {both, listing, "fail", nil, "ps"},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			ps := func(output string) string {
				if output == "fail" {
					return "exit 1"
				}
				return fmt.Sprintf("printf \"%s\"", output)
			}
			asked := filepath.Join(bin, "asked")
			for command, script := range map[string]string{
				"lsof": tc.lsof,
				// The one on macOS takes all that follows the first "=" for a title.
				"ps": fmt.Sprintf("case \"$*\" in *=,*) exit 1;; esac; me=%d; other=%d\nif [ -e '%s' ]; then %s; else : > '%s'; %s; fi",
					os.Geteuid(), os.Geteuid()+1, asked, ps(tc.after), asked, ps(tc.before)),
			} {
				if err := os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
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

// The real thing, with whatever runs on the host: a check that no host passes
// would keep every worktree forever.
func TestProcessWorkingDirs_WorksOnThisHost(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if here, err = filepath.EvalSymlinks(here); err != nil {
		t.Fatal(err)
	}
	dirs, err := ProcessWorkingDirs()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dirs, here) {
		t.Errorf("the test's own folder %s is not in %v", here, dirs)
	}
}
