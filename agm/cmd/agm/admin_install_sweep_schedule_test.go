package main

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// The daily sweep is the only thing that reaches worktrees no archive ever
// happens for. Without a stale age it removes merged ones only, and the rest
// pile up again.
func TestDailySweepScheduleAlsoRemovesLongUnusedWorktrees(t *testing.T) {
	raw, err := schedulesFS.ReadFile(sweepPlistFile)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	block := regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>(.*?)</array>`).FindSubmatch(raw)
	if block == nil {
		t.Fatal("the schedule has no program arguments")
	}
	for _, m := range regexp.MustCompile(`<string>([^<]*)</string>`).FindAllSubmatch(block[1], -1) {
		args = append(args, string(m[1]))
	}

	if err := worktreeSweepCmd.Flags().Parse(args[3:]); err != nil {
		t.Fatalf("the sweep does not accept the scheduled arguments %v: %v", args[3:], err)
	}
	t.Cleanup(func() { sweepExecute, sweepStaleAfter = false, 0 })
	if !sweepExecute || sweepStaleAfter != 14*24*time.Hour {
		t.Errorf("schedule runs with execute=%v, stale-after=%v; want true and 14 days", sweepExecute, sweepStaleAfter)
	}
	if path := regexp.MustCompile(`<key>PATH</key>\s*<string>([^<]*)`).FindSubmatch(raw); path == nil ||
		!strings.Contains(string(path[1]), "/usr/sbin") {
		t.Error("the schedule's PATH leaves out /usr/sbin, where macOS keeps lsof")
	}
}
