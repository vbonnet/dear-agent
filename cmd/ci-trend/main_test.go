package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const asOf = "2026-08-20T12:00:00Z"

// broken is a schedule that failed three times in a row.
const broken = `{"repo": "o/r", "default_branch": "main", "now": "2026-08-20T12:00:00Z", "runs": [
	{"id": 3, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-20T03:00:00Z", "conclusion": "failure"},
	{"id": 2, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-19T03:00:00Z", "conclusion": "failure"},
	{"id": 1, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-18T03:00:00Z", "conclusion": "failure"}
]}`

// github is a fake API whose runs, newest first, belong to every workflow but
// quiet.yml.
type github struct {
	mu        sync.Mutex
	private   bool
	workflows []apiWorkflow
	runs      []apiRun
	job       apiJob // every run's only job
	fail      string // paths containing this return an error
	asked     []string
}

func (g *github) get(_ context.Context, path string, out any) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, path)
	if g.fail != "" && strings.Contains(path, g.fail) {
		return errors.New("boom")
	}
	u, err := url.Parse(path)
	if err != nil {
		return err
	}
	var body any
	switch {
	case strings.HasSuffix(u.Path, "/jobs"):
		body = map[string]any{"jobs": []apiJob{g.job}}
	case strings.HasSuffix(u.Path, "/workflows/8/runs"):
		body = runPage{}
	case strings.HasSuffix(u.Path, "/runs"):
		body = g.list(u.Query())
	case strings.HasSuffix(u.Path, "/workflows"):
		body = map[string]any{"workflows": g.workflows}
	default:
		body = map[string]any{"default_branch": "main", "private": g.private}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (g *github) list(q url.Values) runPage {
	var page runPage
	size, skip := 0, 0
	fmt.Sscan(q.Get("per_page"), &size)
	if fmt.Sscan(q.Get("page"), &skip); skip > 0 {
		skip = (skip - 1) * size
	}
	from, to, isRange := strings.Cut(q.Get("created"), "..")
	if !isRange {
		from, to = "", strings.TrimPrefix(q.Get("created"), "<=")
	}
	for _, r := range g.runs {
		at := r.CreatedAt.Format(time.RFC3339)
		if at < from || at > to || (q.Has("status") && q.Get("status") != r.Conclusion) || (q.Has("event") && q.Get("event") != r.Event) {
			continue
		}
		page.Total++
		if page.Total > skip && len(page.Runs) < size {
			page.Runs = append(page.Runs, r)
		}
	}
	return page
}

func newGitHub(t *testing.T, n int, conclusion, event string) *github {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "") // these tests run there too
	now, err := time.Parse(time.RFC3339, asOf)
	if err != nil {
		t.Fatal(err)
	}
	g := &github{job: apiJob{
		Name: "test", Labels: []string{"macos-latest"}, RunnerName: "r1", Conclusion: conclusion,
		CreatedAt: now.Add(-10 * time.Minute), StartedAt: now.Add(-10 * time.Minute), CompletedAt: now,
	}}
	g.workflows = []apiWorkflow{
		{ID: 7, Path: ".github/workflows/ci.yml", State: "active"},
		{ID: 8, Path: ".github/workflows/quiet.yml", State: "disabled_inactivity"},
		{ID: 9, Path: ".github/workflows/off.yml", State: "disabled_manually"},
	}
	for i := range n {
		at := now.Add(-time.Duration(i+1) * time.Hour)
		g.runs = append(g.runs, apiRun{
			ID: int64(1000 - i), Event: event, HeadBranch: fmt.Sprintf("b%d", i), CreatedAt: at,
			StartedAt: at, UpdatedAt: at.Add(10 * time.Minute), Conclusion: conclusion, Attempt: 1,
		})
	}
	return g
}

func call(t *testing.T, get getFunc, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, get)
	return code, stdout.String(), stderr.String()
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--repo", "o/r", "--data", "x"}, {"--repo", "nope"}, {"--repo", "o/r/x"}, {"--repo", "o/r?x=1"},
		{"--repo", "o/r", "--as-of", "yesterday"}, {"--repo", "o/r", "extra"}, {"--nope"},
	} {
		if code, _, _ := call(t, nil, args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

func TestRepositoryNeedsLiteralOwnerAndName(t *testing.T) {
	for _, name := range []string{"./project", "../project", "owner/.", "owner/.."} {
		g := newGitHub(t, 0, "", "")
		code, _, _ := call(t, g.get, "--repo", name)
		if code != exitUsage || len(g.asked) != 0 {
			t.Errorf("%s: exit %d with %d requests", name, code, len(g.asked))
		}
	}
}

func TestNonpositiveTimeoutIsUsageBeforeReadingGitHub(t *testing.T) {
	for _, timeout := range []string{"0s", "-1s"} {
		g := newGitHub(t, 0, "", "")
		code, out, stderr := call(t, g.get, "--repo", "o/r", "--timeout", timeout)
		if code != exitUsage || out != "" || !strings.Contains(stderr, "--timeout") || len(g.asked) != 0 {
			t.Errorf("--timeout %s: exit %d, output %q, error %q, requests %v", timeout, code, out, stderr, g.asked)
		}
	}
}

func TestReportsDisabledSchedule(t *testing.T) {
	g := newGitHub(t, 60, "success", "pull_request")
	if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitHealthy {
		t.Errorf("nobody knows whether it was off then: exit %d\n%s", code, out)
	}
	code, out, _ := call(t, g.get, "--repo", "o/r")
	if code != exitDegraded || !strings.Contains(out, "[off] quiet.yml") || strings.Contains(out, "off.yml") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if strings.Count(out, "next:") != 1 {
		t.Errorf("want one finding:\n%s", out)
	}
}

func TestSavedDisabledSchedule(t *testing.T) {
	file := writeFile(t, `{"repo":"o/r","now":"2026-08-20T12:00:00Z","runs":[],"disabled":["quiet.yml"]}`)
	if code, out, _ := call(t, nil, "--data", file); code != exitDegraded || !strings.Contains(out, "[off] quiet.yml") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if code, out, _ := call(t, nil, "--data", file, "--as-of", asOf); code != exitHealthy || strings.Contains(out, "[off]") {
		t.Errorf("nobody knows whether it was off then: exit %d\n%s", code, out)
	}
}

func TestUnreadableGitHubIsDownNotHealthy(t *testing.T) {
	for _, path := range []string{"repos/o/r", "/runs?", "/jobs?"} {
		g := newGitHub(t, 60, "success", "pull_request")
		g.fail = path
		if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitDown || !strings.Contains(out, "DOWN") {
			t.Errorf("%s fails: exit %d\n%s", path, code, out)
		}
	}
}

// A busy workflow's scheduled runs are not on its newest page.
func TestScheduleBehindABusyPageIsNotOverdue(t *testing.T) {
	g := newGitHub(t, 150, "success", "pull_request")
	for i := range g.runs {
		at := g.runs[i].CreatedAt.Add(time.Duration(i) * -time.Hour)
		if i%24 == 23 {
			g.runs[i].Event = "schedule"
		}
		g.runs[i].CreatedAt = at
	}
	_, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if strings.Contains(out, "overdue") {
		t.Error(out)
	}
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestActionsLogNeverShowsAPrivateRepository(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	t.Setenv("GITHUB_ACTIONS", "true")
	if code, _, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitHealthy {
		t.Errorf("public: exit %d, want %d", code, exitHealthy)
	}
	g.asked = nil
	g.fail = "/runs?"
	code, out, stderr := call(t, g.get, "--repo", "o/r")
	if code != exitDown || !slices.ContainsFunc(g.asked, func(path string) bool { return strings.Contains(path, "/runs?") }) {
		t.Errorf("public runs unavailable: exit %d, requests %v, printed %q and %q", code, g.asked, out, stderr)
	}

	g.private = true
	for fail, want := range map[string]int{"": exitUsage, "repos/o/secret": exitDown} {
		g.asked, g.fail = nil, fail
		code, out, stderr := call(t, g.get, "--repo", "o/secret", "--as-of", asOf)
		if code != want || strings.Contains(out+stderr, "secret") || (want == exitUsage && out != "") {
			t.Errorf("private (failure %q): exit %d, printed %q and %q", fail, code, out, stderr)
		}
		if !slices.Equal(g.asked, []string{"repos/o/secret"}) {
			t.Errorf("should stop after checking visibility: requests %v", g.asked)
		}
	}
}

func TestReadsEveryPageOfJobs(t *testing.T) {
	get := func(_ context.Context, path string, out any) error {
		size := 100
		if strings.Contains(path, "&page=2") {
			size = 20
		}
		raw, err := json.Marshal(map[string]any{"total_count": 120, "jobs": slices.Repeat([]apiJob{{RunnerName: "r", CompletedAt: time.Now()}}, size)})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	if jobs, err := (fetcher{get: get}).jobs(context.Background(), "o/r", 1); err != nil || len(jobs) != 120 {
		t.Errorf("%d jobs, %v; want 120", len(jobs), err)
	}
}

func TestFirstPageDoesNotHideDefaultBranchFailures(t *testing.T) {
	for _, tc := range []struct {
		name, conclusion string
		topicFailures    int
	}{
		{"unfinished", "", 0},
		{"cancelled", "cancelled", 0},
		{"one failing branch among skips", "skipped", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitHub(t, 103, tc.conclusion, "pull_request_review")
			for i := range tc.topicFailures {
				g.runs[i].Conclusion, g.runs[i].HeadBranch = "failure", "topic"
			}
			for i := 100; i < len(g.runs); i++ {
				r := &g.runs[i]
				r.Conclusion, r.Event, r.HeadBranch = "failure", "push", "main"
			}
			code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
			if code != exitDegraded || !strings.Contains(out, "[broken] ci.yml") {
				t.Errorf("missing failure streak on main: exit %d\n%s", code, out)
			}
		})
	}
}

func TestSkipsDoNotHideABrokenWorkflow(t *testing.T) {
	for conclusion, want := range map[string]string{
		"failure": "[broken] ci.yml: its last 3", "startup_failure": "[broken] ci.yml: GitHub refused to start its last 3",
	} {
		g := newGitHub(t, 103, "skipped", "pull_request_review")
		for i := range 3 {
			r := &g.runs[100+i]
			r.Conclusion, r.Event, r.HeadBranch = conclusion, "push", "main"
		}
		if _, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); !strings.Contains(out, want) {
			t.Errorf("%s: %s", conclusion, out)
		}
	}
}

// off.yml runs too, because it may have been on at that moment.
func TestAsOfChecksTheCurrentAttempt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		retry bool
	}{
		{"old runs being retried", true},
		{"recent runs without start times", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitHub(t, 4, "failure", "push")
			cutoff := g.job.CompletedAt
			for i := range g.runs {
				r := &g.runs[i]
				r.HeadBranch = "main"
				r.StartedAt = time.Time{}
				if tc.retry {
					r.CreatedAt = r.CreatedAt.Add(-24 * time.Hour)
					r.Attempt = 2
					r.StartedAt = g.job.StartedAt
				}
				r.UpdatedAt = cutoff.Add(time.Minute)
			}
			g.job.CompletedAt = cutoff.Add(time.Minute)
			if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitHealthy {
				t.Errorf("attempts still running at cutoff: exit %d\n%s", code, out)
			}
			g.job.CompletedAt = cutoff
			code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
			if code != exitDegraded || !strings.Contains(out, "[broken] ci.yml") {
				t.Errorf("attempts finished at cutoff: exit %d\n%s", code, out)
			}
		})
	}
}

func TestAsOfDoesNotFinishOpenJobs(t *testing.T) {
	g := newGitHub(t, 4, "failure", "schedule")
	cutoff := g.job.CompletedAt
	g.job.CompletedAt = time.Time{}
	g.job.Conclusion = ""
	for _, start := range []time.Time{cutoff.Add(-time.Minute), cutoff.Add(time.Minute)} {
		g.job.StartedAt = start
		if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitHealthy {
			t.Errorf("unfinished job starting %s changed report: exit %d\n%s", start, code, out)
		}
	}
}

func TestAPastMomentKnowsOnlyWhatWasKnownThen(t *testing.T) {
	g := newGitHub(t, 5, "failure", "schedule")
	if _, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); !strings.Contains(out, "[broken] off.yml") {
		t.Error(out)
	}
	g.job.CompletedAt = g.job.CompletedAt.Add(time.Hour) // every run was still going
	if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitHealthy {
		t.Error(out)
	}
}

func TestReviewsDoNotHideAFailingTrigger(t *testing.T) {
	g := newGitHub(t, 150, "success", "pull_request")
	for i := range g.runs {
		g.runs[i].CreatedAt = g.runs[0].CreatedAt.Add(time.Duration(i) * -10 * time.Minute)
		if i < 90 {
			g.runs[i].Event = "pull_request_review" // leaves ten of the newest page
		} else if i%2 == 0 {
			g.runs[i].Conclusion = "failure"
		}
	}
	g.job.Conclusion = "failure"
	_, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if !strings.Contains(out, "[failing] ci.yml: test failed first") || !strings.Contains(out, "of its last 60") {
		t.Error(out)
	}
}

func TestOldRunsAreReadForTheUsualTrigger(t *testing.T) {
	g := newGitHub(t, 90, "success", "pull_request")
	for i := range g.runs {
		if i%3 == 0 {
			g.runs[i].Event = "push"
		}
	}
	call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if !slices.ContainsFunc(g.asked, func(path string) bool { return strings.Contains(path, "status=success&event=pull_request") }) {
		t.Errorf("asked %v", g.asked)
	}
}

func TestOldRunsDoNotHideRecentCancellations(t *testing.T) {
	for _, oldDuration := range []time.Duration{time.Minute, 10 * time.Minute} {
		t.Run(oldDuration.String(), func(t *testing.T) {
			g := newGitHub(t, 100, "cancelled", "pull_request")
			// Twenty recent measurements are enough to judge wasted work.
			// The last eligible cancellation is exactly seven days old.
			for i := 19; i < len(g.runs); i++ {
				r := &g.runs[i]
				r.CreatedAt = g.job.CompletedAt.Add(-7*24*time.Hour - time.Duration(i-19)*time.Hour)
				r.StartedAt = r.CreatedAt
				r.UpdatedAt = r.StartedAt.Add(10 * time.Minute)
				if i >= 20 {
					r.UpdatedAt = r.StartedAt.Add(oldDuration)
				}
			}
			code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
			if code != exitDegraded || !strings.Contains(out, "[cancelled] ci.yml") {
				t.Errorf("missing recent cancellation work: exit %d\n%s", code, out)
			}
		})
	}
}

func TestSkipsDoNotHideCancelledWork(t *testing.T) {
	g := newGitHub(t, 100, "cancelled", "pull_request")
	for i := range 50 {
		g.runs[i].Conclusion = "skipped"
	}
	if _, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); !strings.Contains(out, "[cancelled] ci.yml") {
		t.Error(out)
	}
}

func TestSkippedRunsCostNoJobRequests(t *testing.T) {
	g := newGitHub(t, 100, "skipped", "issue_comment")
	_, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if !strings.Contains(out, "[never-runs]") {
		t.Error(out)
	}
	for _, path := range g.asked {
		if strings.Contains(path, "/jobs") {
			t.Fatalf("asked for %s", path)
		}
	}
}

func TestFastRunsWithoutStartTimesDoNotRequireJobHistory(t *testing.T) {
	g := newGitHub(t, 30, "success", "push")
	for i := range g.runs {
		r := &g.runs[i]
		r.StartedAt = time.Time{}
		r.CreatedAt = r.CreatedAt.Add(-24 * time.Hour)
		r.UpdatedAt = r.CreatedAt.Add(time.Minute)
	}
	code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if code != exitHealthy || len(g.asked) == 0 {
		t.Fatalf("exit %d, requests %d: %s", code, len(g.asked), out)
	}
	for _, path := range g.asked {
		if strings.Contains(path, "/jobs") {
			t.Fatalf("requested job history for a one-minute run: %s", path)
		}
	}
}

func TestOneSlowRunCostsNoJobRequests(t *testing.T) {
	g := newGitHub(t, 60, "success", "pull_request")
	for i := range g.runs[1:] {
		g.runs[i+1].UpdatedAt = g.runs[i+1].StartedAt.Add(time.Minute)
	}
	call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	asked := 0
	for _, path := range g.asked {
		if strings.Contains(path, "/jobs") {
			asked++
		}
	}
	if asked > 2*5 { // in both workflows, the ones that may not have ended at that moment
		t.Errorf("asked for the jobs of %d runs", asked)
	}
}

func TestReportsAFinding(t *testing.T) {
	file := writeFile(t, broken)
	code, out, _ := call(t, nil, "--data", file)
	if code != exitDegraded || !strings.Contains(out, "[broken] nightly.yml: its last 3 finished runs all failed (run 3)") {
		t.Errorf("exit %d\n%s", code, out)
	}
	code, out, _ = call(t, nil, "--data", file, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.CheckedAt.Format(time.RFC3339) != asOf { // the moment saved with the runs
		t.Errorf("checked_at = %s, want %s", got.CheckedAt, asOf)
	}
	if code != exitDegraded || got.Status != "degraded" || len(got.Repos) != 1 || len(got.Repos[0].Findings) != 1 {
		t.Errorf("exit %d, report = %+v", code, got)
	}
}

func TestAsOfReadsNoLaterRun(t *testing.T) {
	file := writeFile(t, broken)
	if code, out, _ := call(t, nil, "--data", file, "--as-of", "2026-08-20T02:59:59Z"); code != exitHealthy {
		t.Errorf("exit %d\n%s", code, out)
	}
	if code, out, _ := call(t, nil, "--data", file, "--as-of", "2026-08-20T03:00:00Z"); code != exitDegraded || !strings.Contains(out, "[broken] nightly.yml") {
		t.Errorf("at the third failure: exit %d\n%s", code, out)
	}
}

func TestSavedRuns(t *testing.T) {
	file := writeFile(t, `{"repo":"o/r","now":"2026-08-20T12:00:00Z","runs":[]}`)
	if code, out, _ := call(t, nil, "--data", file); code != exitHealthy {
		t.Errorf("exit %d\n%s", code, out)
	}
	for _, unreadable := range []string{file + "x", writeFile(t, "{")} {
		if code, out, _ := call(t, nil, "--data", unreadable); code != exitDown || !strings.Contains(out, "DOWN") {
			t.Errorf("unreadable file: exit %d\n%s", code, out)
		}
	}
}
