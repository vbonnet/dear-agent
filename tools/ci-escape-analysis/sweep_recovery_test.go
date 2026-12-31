package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// CI-ESCAPE-16: a workflow-level brief closes only on a success newer than the failure.
func TestNewestCompletedRunSucceeded(t *testing.T) {
	cases := []struct {
		name  string
		lines string
		want  bool
	}{
		{"success after the failure closes", "completed success\ncompleted startup_failure\n", true},
		{"older success before the failure keeps it open", "completed startup_failure\ncompleted success\n", false},
		{"newest failure keeps it open", "completed failure\ncompleted success\ncompleted success\n", false},
		{"in-progress newest is skipped", "in_progress \ncompleted success\ncompleted startup_failure\n", true},
		{"queued newest then failure keeps it open", "queued \ncompleted startup_failure\ncompleted success\n", false},
		{"cancelled newest keeps it open", "completed cancelled\ncompleted success\n", false},
		{"no runs keeps it open", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := newestCompletedRunSucceeded(tc.lines); got != tc.want {
				t.Fatalf("newestCompletedRunSucceeded(%q) = %v, want %v", tc.lines, got, tc.want)
			}
		})
	}
}

// TestSelectMainRunRecordsWhatCameBefore: the latest evaluated run is picked,
// and the main-evaluating run just before it is kept as it is. A superseded
// cancel in between is that predecessor, not something to step over, because
// the cancelled commit may be where the failure started.
func TestSelectMainRunRecordsWhatCameBefore(t *testing.T) {
	run := func(sha, conclusion, event string) mainRun {
		return mainRun{WorkflowName: "CI", HeadSHA: sha, Conclusion: conclusion, Event: event}
	}
	tests := []struct {
		name     string
		all      []mainRun
		wantSHA  string
		wantPrev string // "" for none
	}{
		{"green before red", []mainRun{run("c", "failure", "push"), run("b", "success", "push")}, "c", "b success"},
		{"red before red", []mainRun{run("c", "failure", "push"), run("b", "failure", "push"), run("a", "success", "push")}, "c", "b failure"},
		{"a superseded push is the predecessor", []mainRun{run("c", "failure", "push"), run("x", "cancelled", "push"), run("b", "success", "push")}, "c", "x cancelled"},
		{"non-main events are skipped", []mainRun{run("c", "failure", "push"), run("y", "failure", "issue_comment"), run("b", "success", "push")}, "c", "b success"},
		{"nothing before it", []mainRun{run("c", "failure", "push")}, "c", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := selectMainRun(tt.all)
			prev := ""
			if got.previous != nil {
				prev = got.previous.HeadSHA + " " + got.previous.Conclusion
			}
			if !ok || got.HeadSHA != tt.wantSHA || prev != tt.wantPrev {
				t.Errorf("selectMainRun = %s (previous %q), %v; want %s (previous %q)", got.HeadSHA, prev, ok, tt.wantSHA, tt.wantPrev)
			}
		})
	}
}

// fakeOnsetGH puts a gh on PATH that answers the commit lookup with parent and
// the job lookup with jobs; "FAIL" makes that call fail.
func fakeOnsetGH(t *testing.T, parent, jobs string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{"parent": parent, "jobs": jobs} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
dir=$(dirname "$0")
case "$1 $2" in
  "api repos/o/r/commits/c") f=parent ;;
  "run view") f=jobs ;;
  *) exit 1 ;;
esac
grep -q '^FAIL' "$dir/$f" && exit 1
cat "$dir/$f"
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestOnsetProven: the head of main is credited with the failure only when
// the run just before it succeeded on the head's first parent and passed the
// failing check itself.
func TestOnsetProven(t *testing.T) {
	green := &mainRun{DatabaseID: 7, HeadSHA: "b", Conclusion: "success"}
	tests := []struct {
		name         string
		previous     *mainRun
		parent, jobs string
		want         bool
	}{
		{"green parent that passed the check", green, "b\n", "success\n", true},
		{"last green run is not the parent", green, "x\n", "success\n", false},
		{"check was skipped on the parent", green, "b\n", "skipped\n", false},
		{"check did not run on the parent", green, "b\n", "", false},
		{"one of the matrix legs failed", green, "b\n", "success\nfailure\n", false},
		{"predecessor was cancelled", &mainRun{DatabaseID: 7, HeadSHA: "b", Conclusion: "cancelled"}, "b\n", "success\n", false},
		{"no predecessor", nil, "b\n", "success\n", false},
		{"parent lookup fails", green, "FAIL", "success\n", false},
		{"job lookup fails", green, "b\n", "FAIL", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeOnsetGH(t, tt.parent, tt.jobs)
			run := mainRun{HeadSHA: "c", Conclusion: "failure", previous: tt.previous}
			if got := onsetProven("o/r", run, "lint", io.Discard); got != tt.want {
				t.Errorf("onsetProven = %v, want %v", got, tt.want)
			}
		})
	}
	t.Run("no failing job name", func(t *testing.T) {
		fakeOnsetGH(t, "b\n", "success\n")
		if onsetProven("o/r", mainRun{HeadSHA: "c", previous: green}, "", io.Discard) {
			t.Error("a workflow-level failure has no check to prove the onset on")
		}
	})
}
