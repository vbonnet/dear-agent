package main

import "testing"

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
