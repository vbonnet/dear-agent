package main

import (
	"testing"
	"time"
)

func TestOpenJobIntervalsAtCollectionTime(t *testing.T) {
	g := newGitHub(t, 1, "", "push")
	cutoff := g.job.CompletedAt
	g.job.CompletedAt = time.Time{}
	for _, tc := range []struct {
		name  string
		start time.Time
		past  bool
		end   time.Time
	}{
		{"already running", cutoff.Add(-time.Minute), false, cutoff},
		{"starts during collection", cutoff.Add(time.Minute), false, cutoff.Add(time.Minute)},
		{"open at historical cutoff", cutoff.Add(-time.Minute), true, time.Time{}},
		{"starts after historical cutoff", cutoff.Add(time.Minute), true, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.job.StartedAt = tc.start
			f := fetcher{get: g.get, now: cutoff, past: tc.past}
			jobs, err := f.jobs(t.Context(), "o/r", g.runs[0].ID)
			if err != nil || len(jobs) != 1 {
				t.Fatalf("jobs = %+v, error = %v", jobs, err)
			}
			if !jobs[0].Started.Equal(tc.start) || !jobs[0].Ended.Equal(tc.end) {
				t.Errorf("interval %v to %v, want %v to %v", jobs[0].Started, jobs[0].Ended, tc.start, tc.end)
			}
		})
	}
}
