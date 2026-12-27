//go:build darwin || linux

package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// installGit puts a shell script named `git` first on PATH.
func installGit(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// installStalledGit puts a `git` on PATH that never answers, standing in for a
// Git blocked on filesystem access or an fsmonitor integration, and shortens
// ProbeTimeout so the test observes the bound quickly.
func installStalledGit(t *testing.T) {
	t.Helper()
	installGit(t, "exec sleep 600\n")
	previous := ProbeTimeout
	ProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { ProbeTimeout = previous })
}

// TestGetModifiedSourceFilesIsBoundedWhenGitStalls is the regression test for
// the planning-phase boundary check: PROBLEM through SETUP call
// GetModifiedSourceFiles before any toolchain gate, so an unbounded Git there
// hangs complete-phase. A stalled probe must return ErrProbeTimedOut, not hang
// and not be mistaken for "not a repository", which would skip the check.
func TestGetModifiedSourceFilesIsBoundedWhenGitStalls(t *testing.T) {
	dir := t.TempDir()
	installStalledGit(t)

	type outcome struct {
		files []string
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		files, err := New(dir).GetModifiedSourceFiles(dir)
		done <- outcome{files, err}
	}()

	select {
	case got := <-done:
		if !errors.Is(got.err, ErrProbeTimedOut) {
			t.Fatalf("GetModifiedSourceFiles() = %v, %v; want ErrProbeTimedOut", got.files, got.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("GetModifiedSourceFiles hung on a stalled git")
	}
}

// TestProbeRejectsTruncatedOutput is the regression test for a status listing
// larger than boundedexec keeps: the middle is dropped, so parsing what is left
// as the full inventory could hide an uncommitted source file there and pass
// the BUILD Git gate. The probe must fail instead.
func TestProbeRejectsTruncatedOutput(t *testing.T) {
	installGit(t, "head -c 9437184 /dev/zero | tr '\\000' x\necho\necho '?? middle.go'\n")

	out, err := Probe(t.TempDir(), "status", "--porcelain")
	if !errors.Is(err, ErrProbeOutputTruncated) {
		t.Fatalf("Probe() error = %v, want ErrProbeOutputTruncated", err)
	}
	if out != "" {
		t.Fatalf("Probe() returned %d bytes of partial output alongside the error", len(out))
	}
}

// TestQueriesIgnoreGitWarnings runs the real Git behind a wrapper that warns on
// stderr first, as Git does for an unreadable directory or a bad config value
// while still exiting 0. The warning is not a path: it must neither make a
// clean tree look dirty nor become part of the first reported name.
func TestQueriesIgnoreGitWarnings(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		dirty []string
	}{
		{name: "clean tree"},
		{name: "one new file", dirty: []string{"main.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			writeRepoFile(t, repo, "README.md", "# Test\n")
			gittest.Run(t, repo, "add", ".")
			gittest.Run(t, repo, "commit", "-m", "Initial")
			for _, name := range tc.dirty {
				writeRepoFile(t, repo, name, "package main\n")
			}
			installGit(t, "echo 'warning: synthetic status message' >&2\nexec '"+realGit+"' \"$@\"\n")

			uncommitted, err := New(repo).GetUncommittedFilesInProjectDir()
			if err != nil || !slices.Equal(uncommitted, tc.dirty) {
				t.Errorf("GetUncommittedFilesInProjectDir() = %q, %v; want %q", uncommitted, err, tc.dirty)
			}
		})
	}
}

// TestProbeFailureCarriesGitDiagnostic keeps the reason Git gave, which it
// writes to stderr, in the error of every kind of failed probe, without hiding
// which kind it was.
func TestProbeFailureCarriesGitDiagnostic(t *testing.T) {
	const diagnostic, reason = "warning: synthetic diagnostic", "fatal: synthetic reason"
	flood := func(size int) string {
		return "head -c " + strconv.Itoa(size) + " /dev/zero | tr '\\000' x >&2\necho '" + reason + "' >&2\nexit 3\n"
	}
	isShortened := func(err error) bool {
		var exitErr *exec.ExitError
		return errors.As(err, &exitErr) && exitErr.ExitCode() == 3 && strings.HasSuffix(err.Error(), reason) &&
			strings.Contains(err.Error(), "[diagnostic shortened]") && len(err.Error()) < 2*maxDiagnosticBytes
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		check        func(err error) bool
		wantOut      string
	}{
		{"exit status", "echo partial\nexit 3\n", time.Minute, func(err error) bool {
			var exitErr *exec.ExitError
			return errors.As(err, &exitErr) && exitErr.ExitCode() == 3
		}, "partial\n"},
		{"long diagnostic", flood(64 << 10), time.Minute, isShortened, ""},
		{"diagnostic past the capture limit", flood(boundedexec.MaxOutputBytes + 1024), time.Minute, isShortened, ""},
		{"timeout", "exec sleep 600\n", time.Second,
			func(err error) bool { return errors.Is(err, ErrProbeTimedOut) }, ""},
		{"truncated output", "head -c 9437184 /dev/zero\n", time.Minute,
			func(err error) bool { return errors.Is(err, ErrProbeOutputTruncated) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installGit(t, "echo '"+diagnostic+"' >&2\n"+tc.script)
			previous := ProbeTimeout
			ProbeTimeout = tc.timeout
			t.Cleanup(func() { ProbeTimeout = previous })

			out, err := Probe(t.TempDir(), "status")
			if err == nil || !tc.check(err) || !strings.Contains(err.Error(), diagnostic) {
				t.Errorf("Probe() error = %.200v, want this failure with Git's message", err)
			}
			if out != tc.wantOut {
				t.Errorf("Probe() output = %.80q (%d bytes), want %q", out, len(out), tc.wantOut)
			}
		})
	}
}

// TestGetUncommittedFilesInProjectDirReportsFailedRepoCheck covers a Git that
// cannot say whether the project is in a repository. An empty list would read
// as a clean tree and let start-phase run over uncommitted work.
func TestGetUncommittedFilesInProjectDirReportsFailedRepoCheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		install func(t *testing.T)
		check   func(err error) bool
	}{
		{"stalled", installStalledGit, func(err error) bool { return errors.Is(err, ErrProbeTimedOut) }},
		{"refusing", func(t *testing.T) {
			installGit(t, "echo 'fatal: detected dubious ownership in repository' >&2\nexit 128\n")
		}, func(err error) bool { return err != nil && strings.Contains(err.Error(), "dubious ownership") }},
		{"missing", func(t *testing.T) { t.Setenv("PATH", t.TempDir()) },
			func(err error) bool { return errors.Is(err, exec.ErrNotFound) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.install(t)
			files, err := New(dir).GetUncommittedFilesInProjectDir()
			if !tc.check(err) || len(files) != 0 {
				t.Errorf("GetUncommittedFilesInProjectDir() = %q, %v; want the failed check as an error", files, err)
			}
		})
	}
}

// TestNoRepositoryIsRecognizedInAnyLanguage stands in for a localized Git
// build, which translates its message unless the environment asks for the C
// locale. A project outside any repository has no uncommitted files in every
// language, and is not a failed check.
func TestNoRepositoryIsRecognizedInAnyLanguage(t *testing.T) {
	installGit(t, `case "$LC_ALL" in
C) echo 'fatal: not a git repository (or any of the parent directories): .git' >&2 ;;
*) echo 'fatal: Kein Git-Repository (oder irgendeines der Elternverzeichnisse): .git' >&2 ;;
esac
exit 128
`)
	t.Setenv("LC_ALL", "de_DE.UTF-8")

	files, err := New(t.TempDir()).GetUncommittedFilesInProjectDir()
	if err != nil || len(files) != 0 {
		t.Errorf("GetUncommittedFilesInProjectDir() = %q, %v; want none", files, err)
	}
}

// TestCheckGitRepoReadsTheWholeDiagnostic buries the deciding line in the part
// of a long diagnostic that an error message leaves out. Shortening is for the
// operator and must not change what the check concludes.
func TestCheckGitRepoReadsTheWholeDiagnostic(t *testing.T) {
	padding := strings.Repeat("x", maxDiagnosticBytes)
	for _, tc := range []struct {
		reason  string
		wantErr bool
	}{
		{"fatal: not a git repository", false},
		{"fatal: this operation must be run in a work tree", false},
		{"fatal: failed to read index", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			installGit(t, "printf '%s\\n' '"+padding+"' '"+tc.reason+"' '"+padding+"' >&2\nexit 128\n")
			isRepo, err := New(t.TempDir()).CheckGitRepo()
			if isRepo || (err != nil) != tc.wantErr {
				t.Errorf("CheckGitRepo() = %v, %.200v; want false with error %v", isRepo, err, tc.wantErr)
			}
		})
	}
}

// TestCheckGitRepoReportsBrokenGitFile uses real Git in directories whose .git
// file is unusable. Git exits 128 there as it does outside a repository, and
// quotes the path, so a directory named after either message must not turn a
// broken checkout into "no repository".
func TestCheckGitRepoReportsBrokenGitFile(t *testing.T) {
	for _, name := range []string{"ordinary", "not a git repository", "must be run in a work tree"} {
		for content, kind := range map[string]string{"garbage\n": "malformed", "gitdir: gone\n": "dangling"} {
			t.Run(kind+" in "+name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), name)
				writeRepoFile(t, dir, ".git", content)
				if isRepo, err := New(dir).CheckGitRepo(); isRepo || err == nil {
					t.Errorf("CheckGitRepo() = %v, %v; want false with an error", isRepo, err)
				}
			})
		}
	}
}
