package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// scheduledSweep returns the installed schedule and the arguments it gives to
// agm.
func scheduledSweep(t *testing.T) (plist string, args []string) {
	t.Helper()
	raw, err := schedulesFS.ReadFile(sweepPlistFile)
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>(.*?)</array>`).FindSubmatch(raw)
	if block == nil {
		t.Fatal("the schedule has no program arguments")
	}
	for _, m := range regexp.MustCompile(`<string>([^<]*)</string>`).FindAllSubmatch(block[1], -1) {
		args = append(args, string(m[1]))
	}
	want := []string{"__AGM_BINARY__", "worktree", "sweep"}
	if len(args) < len(want) || !slices.Equal(args[:len(want)], want) {
		t.Fatalf("the schedule runs %v, want agm worktree sweep", args)
	}
	return string(raw), args[1:]
}

// restoreSweepFlags puts every flag of the sweep back after the test, whether it
// counts as set included.
func restoreSweepFlags(t *testing.T) {
	t.Helper()
	worktreeSweepCmd.Flags().VisitAll(func(f *pflag.Flag) {
		changed := f.Changed
		if list, ok := f.Value.(pflag.SliceValue); ok {
			before := list.GetSlice()
			t.Cleanup(func() { _ = list.Replace(before); f.Changed = changed })
			return
		}
		before := f.Value.String()
		t.Cleanup(func() { _ = f.Value.Set(before); f.Changed = changed })
	})
}

// setLastUsed ages everything git wrote for a worktree.
func setLastUsed(t *testing.T, wt string, lastUsed time.Time) {
	t.Helper()
	gitDir := strings.TrimSpace(gittest.Run(t, wt, "rev-parse", "--absolute-git-dir"))
	for _, f := range []string{filepath.Join(wt, ".git"), filepath.Join(gitDir, "HEAD"), filepath.Join(gitDir, "logs", "HEAD")} {
		if err := os.Chtimes(f, lastUsed, lastUsed); err != nil {
			t.Fatal(err)
		}
	}
}

// The daily sweep is the only thing that reaches worktrees no archive ever
// happens for. This runs the command as the schedule has it, on a home folder of
// its own.
func TestDailySweepScheduleRemovesWhatNobodyUsesAndKeepsTheRest(t *testing.T) {
	plist, args := scheduledSweep(t)
	if path := regexp.MustCompile(`<key>PATH</key>\s*<string>([^<]*)`).FindStringSubmatch(plist); path == nil ||
		!strings.Contains(path[1], "/usr/sbin") {
		t.Error("the schedule's PATH leaves out /usr/sbin, where macOS keeps lsof")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	repo := gittest.InitRepo(t, filepath.Join(home, "src", "project"))
	gittest.Run(t, repo, "commit", "--allow-empty", "-m", "init")
	add := func(name string, lastUsed time.Time) string {
		wt := filepath.Join(home, "worktrees", "project", name)
		gittest.Run(t, repo, "worktree", "add", "-b", name, wt)
		gittest.Run(t, wt, "commit", "--allow-empty", "-m", "unfinished "+name)
		setLastUsed(t, wt, lastUsed)
		return wt
	}
	day := 24 * time.Hour
	unused := add("unused", time.Now().Add(-15*day))
	lastWeek := add("last-week", time.Now().Add(-7*day))

	// Git hooks are given a repository, and one of them starts the sweep.
	t.Setenv("GIT_DIR", filepath.Join(home, "not-this-one"))
	restoreSweepFlags(t)
	withSweepLookups(t, "", false, noActiveSessions, noActiveSessions)
	sweepWorktreesDir = nil
	cmd, flags, err := rootCmd.Find(args)
	if err != nil || cmd != worktreeSweepCmd {
		t.Fatalf("agm %v runs %v (err=%v), want the sweep", args, cmd, err)
	}
	if err := cmd.ParseFlags(flags); err != nil {
		t.Fatalf("the sweep does not accept the scheduled arguments: %v", err)
	}
	if err := cmd.RunE(cmd, cmd.Flags().Args()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(unused); !os.IsNotExist(err) {
		t.Errorf("a worktree unused for 15 days is still there (err=%v)", err)
	}
	if got := strings.TrimSpace(gittest.Run(t, repo, "log", "-1", "--format=%s", "unused")); got != "unfinished unused" {
		t.Errorf("its branch reads %q", got)
	}
	if _, err := os.Stat(lastWeek); err != nil {
		t.Errorf("a worktree used a week ago is gone: %v", err)
	}
}
