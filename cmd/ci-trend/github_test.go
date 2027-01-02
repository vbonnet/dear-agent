package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbonnet/dear-agent/pkg/citrend"
)

func TestWorkflowJobReadsShareOneRequestLimit(t *testing.T) {
	// Distinct workflows have distinct run IDs on GitHub. A shared ID would
	// make the second read eligible for reuse instead of exercising the cap.
	g := newGitHub(t, 8, "success", "push")
	other := newGitHub(t, 8, "success", "push")
	for i := range other.runs {
		other.runs[i].ID += 1000
	}
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Int32
		release := make(chan struct{})
		get := func(ctx context.Context, path string, out any) error {
			if strings.Contains(path, "/workflows/9/runs?") {
				return other.get(ctx, path, out)
			}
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

func TestDeadlineDuringTheLastReadIsDown(t *testing.T) {
	g := newGitHub(t, 2, "success", "push")
	g.workflows = g.workflows[:1]
	last := fmt.Sprintf("/runs/%d/jobs", g.runs[0].ID)
	synctest.Test(t, func(t *testing.T) {
		get := func(ctx context.Context, path string, out any) error {
			if strings.Contains(path, last) {
				<-ctx.Done() // the other run's jobs are known by then
				return ctx.Err()
			}
			return g.get(ctx, path, out)
		}
		code, out, _ := call(t, get, "--repo", "o/r", "--as-of", asOf, "--timeout", "1s")
		if code != exitDown || !strings.Contains(out, "DOWN") || !strings.Contains(out, "took too long") {
			t.Errorf("exit %d\n%s", code, out)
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
		{"no start time yet", time.Time{}, false, time.Time{}},
		{"open at historical cutoff", cutoff.Add(-time.Minute), true, time.Time{}},
		{"starts after historical cutoff", cutoff.Add(time.Minute), true, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.job.StartedAt = tc.start
			f := fetcher{get: g.get, now: cutoff, past: tc.past}
			jobs, err := f.jobs(t.Context(), "o/r", g.runs[0].ID, "latest")
			if err != nil || len(jobs) != 1 {
				t.Fatalf("jobs = %+v, error = %v", jobs, err)
			}
			if !jobs[0].Started.Equal(tc.start) || !jobs[0].Ended.Equal(tc.end) {
				t.Errorf("interval %v to %v, want %v to %v", jobs[0].Started, jobs[0].Ended, tc.start, tc.end)
			}
		})
	}
}

func TestReadsEveryPageOfWorkflows(t *testing.T) {
	get := func(_ context.Context, path string, out any) error {
		first, size := 0, 100
		if strings.Contains(path, "&page=2") {
			first, size = 100, 3
		}
		var list []apiWorkflow
		for i := range size {
			list = append(list, apiWorkflow{ID: int64(first + i), Path: fmt.Sprintf("w%d.yml", first+i), State: "active"})
		}
		raw, err := json.Marshal(map[string]any{"total_count": 103, "workflows": list})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	got, err := (fetcher{get: get}).workflows(t.Context(), "o/r")
	if err != nil || len(got) != 103 {
		t.Fatalf("read %d workflows, error %v, want 103", len(got), err)
	}
	if !slices.ContainsFunc(got, func(w apiWorkflow) bool { return w.Path == "w102.yml" }) {
		t.Error("the last workflow of the second page is missing")
	}
}

func TestForksWithTheSameBranchStayApart(t *testing.T) {
	at := func(repo string) string {
		return convert(apiRun{HeadBranch: "main", Repo: apiRepo{"o/r"}, HeadRepo: apiRepo{repo}}, "ci.yml").Branch
	}
	// GitHub gives no head repository once a fork is deleted.
	for repo, want := range map[string]string{"o/r": "main", "": "main", "x/r": "x:main", "o/fork": "o:main"} {
		if got := at(repo); got != want {
			t.Errorf("branch from %q = %q, want %q", repo, got, want)
		}
	}
}

func TestMachineTimeByRunnerLabels(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		os     string
		work   float64 // ten minutes there, in Linux minutes
	}{
		{[]string{"windows-latest"}, citrend.Windows, 17},
		{[]string{"ubuntu-latest"}, citrend.Linux, 10},
		{[]string{"big-runner"}, citrend.Linux, 10},
		{[]string{"macos-latest"}, citrend.Mac, 103},
		{[]string{"self-hosted", "macOS"}, citrend.SelfHosted, 10},
	} {
		g := newGitHub(t, 1, "success", "push")
		g.job.Labels = tc.labels
		f := fetcher{get: g.get, now: g.job.CompletedAt}
		jobs, err := f.jobs(t.Context(), "o/r", 1, "latest")
		if err != nil || len(jobs) != 1 {
			t.Fatalf("%v: jobs = %+v, error = %v", tc.labels, jobs, err)
		}
		if work := (citrend.Run{Jobs: jobs}).Work(); jobs[0].OS != tc.os || math.Abs(work-tc.work) > 0.001 {
			t.Errorf("%v: %q with %.1f minutes, want %q with %.1f", tc.labels, jobs[0].OS, work, tc.os, tc.work)
		}
	}
}
