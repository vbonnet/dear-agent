package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestWorkflowJobReadsShareOneRequestLimit(t *testing.T) {
	// Both ci.yml and off.yml have eight runs at this historical cutoff.
	// Hold the job responses until every caller is waiting.
	g := newGitHub(t, 8, "success", "push")
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Int32
		release := make(chan struct{})
		get := func(ctx context.Context, path string, out any) error {
			if strings.Contains(path, "/jobs?") {
				started.Add(1)
				<-release
			}
			return g.get(ctx, path, out)
		}
		done := make(chan int, 1)
		go func() {
			code, _, _ := call(t, get, "--repo", "o/r", "--as-of", asOf)
			done <- code
		}()
		synctest.Wait()
		active := started.Load()
		close(release)
		if code := <-done; code != exitHealthy || started.Load() <= active {
			t.Errorf("exit %d, read %d jobs before release and %d total, want queued reads to finish", code, active, started.Load())
		}
		if active == 0 || active > 8 {
			t.Errorf("%d simultaneous job requests across workflows, want 1 to 8", active)
		}
	})
}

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
