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
	"testing/synctest"
	"time"

	"github.com/vbonnet/dear-agent/pkg/citrend"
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
		{}, {"--repo", "o/r", "--data", "x"}, {"--repo", "o/r", "--config", "x"}, {"--repo", "nope"}, {"--repo", "o/r/x"}, {"--repo", "o/r?x=1"},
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

func TestPrivateUseCountsTheMonth(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	g.private = true
	code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf, "--included-minutes", "3000", "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	// 48 runs of a ten-minute Mac job in ci.yml and in off.yml, which used its
	// time before it was switched off. The job of each run ends now, so the last
	// day also counts the runs that were created up to six hours before it.
	if len(got.Usage) != 1 || int(got.Usage[0].Minutes) != 2*4944 || int(got.Usage[0].LastDay) != 2*30*103 {
		t.Errorf("usage = %+v", got.Usage)
	}
	if code != exitDegraded || len(got.Account) != 1 {
		t.Errorf("exit %d, account = %+v", code, got.Account)
	}
}

func TestABusyDayCountsEveryRun(t *testing.T) {
	g := newGitHub(t, 150, "success", "pull_request") // more than one page
	g.private = true
	for i := range g.runs {
		g.runs[i].CreatedAt = g.runs[0].CreatedAt.Add(time.Duration(i) * -time.Minute)
	}
	_, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Usage) != 1 || int(got.Usage[0].LastDay) != 2*150*103 {
		t.Errorf("usage = %+v", got.Usage)
	}
}

// withJobs gives run i a Linux job that took this long.
func (g *github) withJobs(took func(i int) time.Duration) getFunc {
	return func(ctx context.Context, path string, out any) error {
		for i, r := range g.runs {
			if !strings.Contains(path, fmt.Sprintf("/runs/%d/jobs", r.ID)) {
				continue
			}
			raw, err := json.Marshal(map[string]any{"jobs": []apiJob{{RunnerName: "r1", StartedAt: r.CreatedAt, CompletedAt: r.CreatedAt.Add(took(i))}}})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		}
		return g.get(ctx, path, out)
	}
}

// The newest runs of the month say nothing about what the older ones cost.
func TestTheMonthIsSampledFromEndToEnd(t *testing.T) {
	g := newGitHub(t, 900, "success", "pull_request")
	g.private = true
	for i := range g.runs {
		g.runs[i].CreatedAt = g.runs[0].CreatedAt.Add(time.Duration(i) * -10 * time.Minute)
	}
	get := g.withJobs(func(i int) time.Duration {
		if i < 100 {
			return time.Minute
		}
		return 10 * time.Minute
	})
	_, out, _ := call(t, get, "--repo", "o/r", "--as-of", asOf, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	// 8100 minutes in each of two workflows; a third of the sample is new.
	if len(got.Usage) != 1 || got.Usage[0].Minutes < 2*6000 || got.Usage[0].Minutes > 2*8200 {
		t.Errorf("usage = %+v", got.Usage)
	}
}

// One long run today says more about the pace than a month of short ones.
func TestTheLastDayHasItsOwnSample(t *testing.T) {
	g := newGitHub(t, 20, "success", "pull_request")
	g.private = true
	for i := range g.runs {
		g.runs[i].CreatedAt = g.runs[i].CreatedAt.Add(time.Duration(i) * -23 * time.Hour) // one a day
	}
	get := g.withJobs(func(i int) time.Duration {
		if i == 0 {
			return time.Hour
		}
		return time.Minute
	})
	_, out, _ := call(t, get, "--repo", "o/r", "--as-of", asOf, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Usage) != 1 || int(got.Usage[0].LastDay) != 2*60 {
		t.Errorf("usage = %+v", got.Usage)
	}
}

func TestLastDayFindsBilledWorkMissedByTheMonthlySample(t *testing.T) {
	g := newGitHub(t, 300, "skipped", "pull_request")
	g.private = true
	// Only the second newest run used a machine. The monthly sample
	// misses it, but the rolling day has few enough runs to read them all.
	g.runs[1].Conclusion = "success"
	get := g.withJobs(func(i int) time.Duration {
		if i == 1 {
			return 15 * time.Minute
		}
		return 0
	})
	code, out, _ := call(t, get, "--repo", "o/r", "--as-of", asOf, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if code != exitHealthy || len(got.Usage) != 1 || got.Usage[0].LastDay != 2*15 {
		t.Errorf("exit %d, usage %+v, want fifteen minutes in each of two workflows today", code, got.Usage)
	}
}

// Runs that still wait for a machine are many and have used nothing.
func TestWaitingRunsAreNotBilled(t *testing.T) {
	g := newGitHub(t, 100, "", "pull_request")
	g.private = true
	synctest.Test(t, func(t *testing.T) {
		// Exercise the live clock. A historical report cannot infer when
		// an unfinished job ended.
		time.Sleep(time.Until(g.job.CompletedAt))
		g.job.CompletedAt = time.Time{}
		for _, tt := range []struct {
			runner string
			want   int
		}{
			{"", 0},
			{"r1", 2 * 100 * 103}, // ten Mac minutes per run so far
		} {
			g.job.RunnerName = tt.runner
			_, out, _ := call(t, g.get, "--repo", "o/r", "--json")
			var got report
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Usage) != 1 || int(got.Usage[0].Minutes) != tt.want {
				t.Errorf("runner %q: usage %+v, want %d minutes", tt.runner, got.Usage, tt.want)
			}
		}
	})
}

func TestAsOfBillsWorkWithoutFinishingTheRun(t *testing.T) {
	g := newGitHub(t, 3, "", "schedule")
	g.private = true
	g.job.Labels = []string{"ubuntu-latest"}
	cutoff, start := g.job.CompletedAt, g.job.StartedAt
	// Three scheduled runs in each of two workflows have used ten minutes
	// apiece by the cutoff. Only failures already complete count as broken.
	for _, tt := range []struct {
		name           string
		started, ended time.Time
		outcome        string
		exit           int
		minutes        float64
	}{
		{"still running", start, time.Time{}, "", exitHealthy, 60},
		{"finished later", start, cutoff.Add(time.Hour), "failure", exitHealthy, 60},
		{"finished at cutoff", start, cutoff, "failure", exitDegraded, 60},
		{"started later", cutoff.Add(time.Minute), time.Time{}, "", exitHealthy, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g.job.StartedAt, g.job.CompletedAt, g.job.Conclusion = tt.started, tt.ended, tt.outcome
			for i := range g.runs {
				g.runs[i].Conclusion = tt.outcome
			}
			code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf, "--json")
			var got report
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if code != tt.exit || len(got.Usage) != 1 || got.Usage[0].Minutes != tt.minutes || got.Usage[0].LastDay != tt.minutes {
				t.Errorf("exit %d, usage %+v, want exit %d and %g minutes in each window", code, got.Usage, tt.exit, tt.minutes)
			}
		})
	}
}

func TestUnreadableBillingReportsOneRun(t *testing.T) {
	g := newGitHub(t, 1, "success", "pull_request")
	g.private = true
	g.fail = "/jobs?"
	g.runs[0].UpdatedAt = g.runs[0].StartedAt
	code, out, diagnostic := call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if code != exitDown || !strings.Contains(out+diagnostic, "jobs of 1 run") || strings.Contains(out+diagnostic, "1 runs") {
		t.Errorf("exit %d, output %q, diagnostic %q", code, out, diagnostic)
	}
}

func TestUnreadableBillingIsNotFree(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	g.private = true
	g.fail = "/jobs?"
	for i := range g.runs {
		g.runs[i].UpdatedAt = g.runs[i].StartedAt // too fast for the speed rules to read jobs
	}
	if code, out, _ := call(t, g.get, "--repo", "o/r"); code == exitDown {
		t.Fatalf("no run this month: exit %d\n%s", code, out)
	}
	if code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); code != exitDown {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestEarlierAttemptsAreBilled(t *testing.T) {
	g := newGitHub(t, 10, "success", "pull_request")
	g.private = true
	g.runs[0].Attempt = 2
	call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	all := slices.DeleteFunc(g.asked, func(path string) bool { return !strings.Contains(path, "filter=all") })
	all = slices.Compact(all) // two of the fake's workflows share their runs
	if len(all) != 1 || !strings.Contains(all[0], fmt.Sprint(g.runs[0].ID)) {
		t.Errorf("asked for every attempt of %v", all)
	}
}

func TestLastDayIncludesWorkBeforeTheNewMonth(t *testing.T) {
	g := newGitHub(t, 1, "success", "pull_request")
	g.private = true
	start := time.Date(2026, 8, 31, 15, 0, 0, 0, time.UTC)
	g.runs[0].CreatedAt, g.runs[0].StartedAt = start, start
	g.runs[0].UpdatedAt = start.Add(10 * time.Minute)
	get := g.withJobs(func(int) time.Duration { return 10 * time.Minute })
	for cutoff, want := range map[string]float64{
		"2026-09-01T01:00:00Z": 20, // one ten-minute Linux job in each of two workflows
		"2026-09-01T16:00:00Z": 0,  // both jobs have left the rolling window
	} {
		code, out, _ := call(t, get, "--repo", "o/r", "--as-of", cutoff, "--json")
		var got report
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if code != exitHealthy || len(got.Usage) != 1 || got.Usage[0].Minutes != 0 || got.Usage[0].LastDay != want {
			t.Errorf("at %s: exit %d, usage %+v, want 0 this month and %g in the last day", cutoff, code, got.Usage, want)
		}
	}
}

func TestTheMonthIsCountedInUTC(t *testing.T) {
	g := newGitHub(t, 1, "success", "pull_request")
	g.private = true
	call(t, g.get, "--repo", "o/r", "--as-of", "2026-09-01T01:00:00+02:00")
	if !slices.ContainsFunc(g.asked, func(path string) bool {
		return strings.Contains(path, url.QueryEscape("2026-07-31T18:00:00Z..2026-08-31T23:00:00Z"))
	}) {
		t.Errorf("asked %v", g.asked)
	}
}

func TestBetweenCutsJobTime(t *testing.T) {
	at := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	from := at.Add(-2 * time.Hour)
	jobs := between([]citrend.Job{
		{Ended: at},
		{Started: from},
		{Started: from.Add(-time.Hour), Ended: from},
		{Started: from.Add(-time.Hour), Ended: from.Add(time.Minute)},
		{Started: at.Add(-time.Minute), Ended: at.Add(time.Hour)},
		{Started: at.Add(time.Minute), Ended: at.Add(time.Hour)},
	}, from, at)
	if len(jobs) != 2 || !jobs[0].Started.Equal(from) || !jobs[1].Ended.Equal(at) {
		t.Errorf("jobs = %+v", jobs)
	}
}

func TestMissingJobStartDoesNotBillTheWholeWindow(t *testing.T) {
	g := newGitHub(t, 1, "success", "pull_request")
	g.private = true
	g.job.StartedAt = time.Time{}
	code, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if code != exitHealthy || len(got.Usage) != 1 || got.Usage[0].Minutes != 0 || got.Usage[0].LastDay != 0 {
		t.Errorf("exit %d, usage %+v, want zero minutes in both windows", code, got.Usage)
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

func TestRepeatedPrivateRepositoryIsCountedOnce(t *testing.T) {
	file := writeFile(t, `{"repos":["o/R","O/r"]}`)
	for source, value := range map[string]string{"--repo": "o/R,o/R", "--config": file} {
		t.Run(source, func(t *testing.T) {
			g := newGitHub(t, 48, "success", "pull_request")
			g.private = true
			// Once is below a third of the allowance. Counting it twice
			// would put the account on course to run out.
			code, out, _ := call(t, g.get, source, value, "--as-of", asOf, "--included-minutes", "30000", "--json")
			var got report
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if code != exitHealthy || len(got.Account) != 0 || len(got.Repos) != 1 ||
				len(got.Usage) != 1 || got.Usage[0].Repo != "o/R" || got.Usage[0].Minutes == 0 {
				t.Errorf("exit %d, reports %d, usage %+v, account %+v", code, len(got.Repos), got.Usage, got.Account)
			}
		})
	}
}

func TestConfigNamesTheRepositories(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	g.private = true
	file := writeFile(t, `{"repos": ["o/a", "o/b"], "included_minutes": 3000}`)
	_, out, _ := call(t, g.get, "--config", file, "--as-of", asOf)
	for _, want := range []string{"o/a:", "o/b:", "[allowance]"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

func TestZeroIncludedMinutesOverridesTheConfig(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	g.private = true
	file := writeFile(t, `{"repos": ["o/a"], "included_minutes": 1}`)
	if _, out, _ := call(t, g.get, "--config", file, "--as-of", asOf, "--included-minutes", "0"); strings.Contains(out, "[allowance]") {
		t.Error(out)
	}
}

func TestBadConfigIsUsage(t *testing.T) {
	for _, body := range []string{
		"", "{}", `{"repos": ["nope"]}`, `{"repo": ["o/r"]}`,
		`{"repos":["o/r"],"included_minutes":-1}`,
		`{"repos":["o/r"]} {}`, `{"repos":["o/r"]} trailing`,
	} {
		g := newGitHub(t, 0, "", "")
		code, _, _ := call(t, g.get, "--config", writeFile(t, body))
		if code != exitUsage || len(g.asked) != 0 {
			t.Errorf("%q: exit %d, requests %v", body, code, g.asked)
		}
	}
	if code, _, _ := call(t, nil, "--config", "/nonexistent"); code != exitUsage {
		t.Errorf("missing file: exit %d, want %d", code, exitUsage)
	}
}

func TestInvalidIncludedMinutesAreUsage(t *testing.T) {
	for _, value := range []string{"-1", "-0.5", "NaN", "+Inf", "-Inf"} {
		g := newGitHub(t, 0, "", "")
		code, _, _ := call(t, g.get, "--repo", "o/r", "--included-minutes", value)
		if code != exitUsage || len(g.asked) != 0 {
			t.Errorf("--included-minutes %s: exit %d, requests %v", value, code, g.asked)
		}
	}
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
		if strings.Contains(path, "&page=2&") {
			size = 20
		}
		raw, err := json.Marshal(map[string]any{"total_count": 120, "jobs": slices.Repeat([]apiJob{{RunnerName: "r", CompletedAt: time.Now()}}, size)})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	if jobs, err := (fetcher{get: get}).jobs(context.Background(), "o/r", 1, "latest"); err != nil || len(jobs) != 120 {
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

func TestPublicUseIsFree(t *testing.T) {
	g := newGitHub(t, 48, "success", "pull_request")
	_, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf, "--included-minutes", "1", "--json")
	if strings.Contains(out, "private_usage") || strings.Contains(out, "allowance") {
		t.Error(out)
	}
}

func TestSkipsDoNotHideAFailingJob(t *testing.T) {
	g := newGitHub(t, 200, "skipped", "pull_request_review")
	for i := range g.runs {
		g.runs[i].CreatedAt = g.runs[0].CreatedAt.Add(time.Duration(i) * -10 * time.Minute)
		if i >= 100 {
			g.runs[i].Event, g.runs[i].Conclusion = "pull_request", []string{"failure", "success"}[i%2]
		}
	}
	g.job.Conclusion = "failure"
	if _, out, _ := call(t, g.get, "--repo", "o/r", "--as-of", asOf); !strings.Contains(out, "[failing] ci.yml: test failed first") {
		t.Error(out)
	}
}

func TestSkipsDoNotHideASlowWorkflow(t *testing.T) {
	g := newGitHub(t, 160, "skipped", "pull_request_review")
	for i := 100; i < len(g.runs); i++ {
		g.runs[i].Event, g.runs[i].Conclusion = "pull_request", "success"
	}
	call(t, g.get, "--repo", "o/r", "--as-of", asOf)
	if jobs := slices.DeleteFunc(g.asked, func(path string) bool { return !strings.Contains(path, "/jobs?") }); len(jobs) < 60 {
		t.Errorf("read the jobs of %d runs, want the 60 that succeeded", len(jobs))
	}
}

func TestForksWithTheSameBranchStayApart(t *testing.T) {
	at := func(repo string) string {
		return apiRun{HeadBranch: "main", Repo: apiRepo{"o/r"}, HeadRepo: apiRepo{repo}}.branch()
	}
	if at("o/r") != "main" || at("") != "main" || at("x/r") != "x:main" || at("o/fork") != "o:main" {
		t.Errorf("got %q, %q, %q, %q", at("o/r"), at(""), at("x/r"), at("o/fork"))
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
