package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/vbonnet/dear-agent/pkg/citrend"
)

const (
	pageSize = 100 // GitHub's largest page
	parallel = 8   // requests at once
	oldRuns  = 20  // runs read for the comparison with months ago
	sampled  = 30  // runs of any outcome read for cancelled time, and for billed time
	// reachable is how many runs GitHub lists for one question.
	reachable = 1000
	// longestJob is GitHub's limit for a job on its own machines.
	longestJob = 6 * time.Hour
	// slowEnough is the run time below which a workflow's speed is not worth
	// a request per run.
	slowEnough = 3 * time.Minute
)

// getFunc reads one GitHub API path into out. Tests replace it.
type getFunc func(ctx context.Context, path string, out any) error

// Workflows and their job lists fan out independently. Limit the requests
// themselves so a workflow never holds a slot while waiting for its jobs.
func limitRequests(get getFunc) getFunc {
	slots := semaphore.NewWeighted(parallel)
	return func(ctx context.Context, path string, out any) error {
		if err := slots.Acquire(ctx, 1); err != nil {
			return err
		}
		defer slots.Release(1)
		return get(ctx, path, out)
	}
}

// ghGet reads through the gh command, which holds the session's credentials.
func ghGet(ctx context.Context, path string, out any) error {
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, "gh", "api", path) // #nosec G204 -- fixed command, no shell; paths are built from flags and GitHub's own ids
	cmd.Stderr = &stderr
	body, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("gh api %s: %w: %s", path, err, strings.TrimSpace(stderr.String()))
	}
	return json.Unmarshal(body, out)
}

// once remembers the answers, because the time a run used is read for a speed
// rule and for the included time.
func once(get getFunc) getFunc {
	var seen sync.Map
	return func(ctx context.Context, path string, out any) error {
		if body, ok := seen.Load(path); ok {
			return json.Unmarshal(body.(json.RawMessage), out)
		}
		var body json.RawMessage
		if err := get(ctx, path, &body); err != nil {
			return err
		}
		seen.Store(path, body)
		return json.Unmarshal(body, out)
	}
}

type apiRun struct {
	ID         int64     `json:"id"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"run_started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Conclusion string    `json:"conclusion"`
	Attempt    int       `json:"run_attempt"`
	PRs        []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
	Repo     apiRepo `json:"repository"`
	HeadRepo apiRepo `json:"head_repository"`
}

type apiRepo struct {
	Name string `json:"full_name"`
}

// branch names a fork's branch owner:branch, as GitHub's pages do. GitHub gives
// no pull request number for a fork.
func (r apiRun) branch() string {
	if owner, _, ok := strings.Cut(r.HeadRepo.Name, "/"); ok && r.HeadRepo != r.Repo {
		return owner + ":" + r.HeadBranch
	}
	return r.HeadBranch
}

type runPage struct {
	Total int      `json:"total_count"`
	Runs  []apiRun `json:"workflow_runs"`
}

type apiWorkflow struct {
	ID    int64  `json:"id"`
	Path  string `json:"path"`
	State string `json:"state"`
}

type apiJob struct {
	Name        string    `json:"name"`
	Labels      []string  `json:"labels"`
	RunnerName  string    `json:"runner_name"`
	Conclusion  string    `json:"conclusion"`
	CreatedAt   time.Time `json:"created_at"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// fetched is one repository's runs, and what it used if it is private.
type fetched struct {
	input   citrend.Input
	private bool
	used    citrend.Usage // this month, estimated from a sample
	missed  int           // runs whose jobs could not be read
}

type fetcher struct {
	get getFunc
	now time.Time
	cfg citrend.Config
	// past means that now is a moment in the past.
	past bool
	// publicLog means that anyone can read what the command prints.
	publicLog bool
}

// errPrivate names no repository, because it is printed in a public log.
var errPrivate = errors.New("not reporting on a private repository in a GitHub Actions log; run it somewhere only the owner can read")

func (f fetcher) repo(ctx context.Context, repo string) (fetched, error) {
	f.get = limitRequests(f.get)
	var meta struct {
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	err := f.get(ctx, "repos/"+repo, &meta)
	switch {
	case err != nil && f.publicLog:
		return fetched{}, errors.New("could not read one of the repositories; it may be private, so this log doesn't name it")
	case err != nil:
		return fetched{}, err
	case meta.Private && f.publicLog:
		return fetched{}, errPrivate
	}
	workflows, err := f.workflows(ctx, repo)
	if err != nil {
		return fetched{}, err
	}
	res := fetched{
		private: meta.Private,
		input:   citrend.Input{Repo: repo, Default: meta.DefaultBranch, Now: f.now},
	}
	var active []apiWorkflow
	for _, w := range workflows {
		switch {
		case w.State == "active" || f.past: // it may have been on then
			active = append(active, w)
		case w.State == "disabled_inactivity":
			res.input.Disabled = append(res.input.Disabled, w.Path)
		}
	}
	parts := make([]part, len(active))
	errs := make([]error, len(active))
	each(len(active), func(i int) { parts[i], errs[i] = f.workflow(ctx, repo, active[i]) })
	for i, err := range errs {
		if err != nil {
			return fetched{}, err
		}
		res.input.Runs = append(res.input.Runs, parts[i].runs...)
		res.missed += parts[i].missed
	}
	if meta.Private {
		// A workflow that was switched off this month has used time all the same.
		if err := f.billed(ctx, &res, workflows); err != nil {
			return fetched{}, err
		}
	}
	return res, nil
}

func (f fetcher) workflows(ctx context.Context, repo string) ([]apiWorkflow, error) {
	var all []apiWorkflow
	for n := 1; ; n++ {
		var page struct {
			Total     int           `json:"total_count"`
			Workflows []apiWorkflow `json:"workflows"`
		}
		if err := f.get(ctx, fmt.Sprintf("repos/%s/actions/workflows?per_page=%d&page=%d", repo, pageSize, n), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Workflows...)
		if len(all) >= page.Total || len(page.Workflows) == 0 {
			return all, nil
		}
	}
}

type part struct {
	runs   []citrend.Run
	missed int
}

// workflow reads the newest runs of every outcome, the successful runs to
// compare, and jobs only for the runs that a rule will look at.
func (f fetcher) workflow(ctx context.Context, repo string, w apiWorkflow) (part, error) {
	base := fmt.Sprintf("repos/%s/actions/workflows/%d/runs?per_page=", repo, w.ID)
	until := func(t time.Time) string { return "&created=" + url.QueryEscape("<="+t.UTC().Format(time.RFC3339)) }

	var newest runPage
	if err := f.get(ctx, base+fmt.Sprint(pageSize)+until(f.now), &newest); err != nil {
		return part{}, err
	}
	wanted := map[int64]bool{}
	runs := map[int64]apiRun{}
	keep := func(list []apiRun, jobs bool) {
		for _, r := range list {
			runs[r.ID] = r
			wanted[r.ID] = wanted[r.ID] || jobs
		}
	}
	keep(newest.Runs, false)
	seen, err := f.outcomes(ctx, base, until(f.now), newest.Runs, keep)
	if err != nil {
		return part{}, err
	}
	timed := isSlow(seen, "success")
	if timed {
		if err := f.comparison(ctx, base, until, keep); err != nil {
			return part{}, err
		}
	}
	// The share needs runs without a gap between them, so runs that were read by
	// their outcome don't count here. Behind a page of skips it stays unknown.
	ended := slices.DeleteFunc(slices.Clone(newest.Runs), func(r apiRun) bool {
		return r.Conclusion == "" || r.Conclusion == "skipped" || f.now.Sub(r.CreatedAt) > f.cfg.RecentAge
	})
	if timed || isSlow(ended, "cancelled") {
		keep(spread(ended, sampled), true)
	}
	return f.measure(ctx, repo, w.Path, runs, wanted), nil
}

// measure reads the jobs of the wanted runs.
func (f fetcher) measure(ctx context.Context, repo, path string, runs map[int64]apiRun, wanted map[int64]bool) part {
	ids := make([]int64, 0, len(runs))
	for id, r := range runs {
		ids = append(ids, id)
		// GitHub only tells how a run ended, not that it was still going at that
		// moment. Its jobs tell, and none of them may take longer than this.
		// A retry keeps the original creation time, even days later.
		if f.past && r.Conclusion != "skipped" && f.now.Sub(r.attemptStart()) < longestJob {
			wanted[id] = true
		}
	}
	out := part{runs: make([]citrend.Run, len(ids))}
	var mu sync.Mutex
	each(len(ids), func(i int) {
		r := convert(runs[ids[i]], path)
		if wanted[ids[i]] {
			jobs, err := f.jobs(ctx, repo, ids[i], "latest")
			if err != nil {
				mu.Lock()
				out.missed++
				mu.Unlock()
			}
			r.Jobs = jobs
			if f.past && slices.ContainsFunc(jobs, func(j citrend.Job) bool { return j.Ended.IsZero() }) {
				r.Conclusion = ""
			}
		}
		out.runs[i] = r
	})
	return out
}

// comparison reads the successful runs that the speed rules compare: the
// newest ones, and a few from months ago.
func (f fetcher) comparison(ctx context.Context, base string, until func(time.Time) string, keep func([]apiRun, bool)) error {
	var good, old runPage
	if err := f.get(ctx, base+fmt.Sprint(pageSize)+"&status=success"+until(f.now), &good); err != nil {
		return err
	}
	// The rules compare first attempts of the usual trigger only.
	var events []string
	for _, r := range good.Runs {
		if r.Attempt == 1 && f.now.Sub(r.CreatedAt) <= f.cfg.BaseAge {
			events = append(events, r.Event)
		}
	}
	usual := citrend.UsualTrigger(events)
	if usual == "" {
		return nil
	}
	first := func(runs []apiRun, n int) []apiRun {
		runs = slices.DeleteFunc(slices.Clone(runs), func(r apiRun) bool { return r.Attempt != 1 || r.Event != usual })
		return runs[:min(n, len(runs))]
	}
	keep(first(good.Runs, f.cfg.Recent+f.cfg.Baseline), true)
	if err := f.get(ctx, base+fmt.Sprint(pageSize)+"&status=success&event="+url.QueryEscape(usual)+until(f.now.Add(-f.cfg.LongAgo)), &old); err != nil {
		return err
	}
	keep(first(old.Runs, oldRuns), true)
	return nil
}

// failures reads which jobs failed, for each trigger that failed on several
// branches. Other triggers can fill the given page, so such a trigger gets a
// page of its own.
func (f fetcher) failures(ctx context.Context, base, until string, known []apiRun, keep func([]apiRun, bool)) error {
	failed := func(runs []apiRun) []apiRun {
		return slices.DeleteFunc(slices.Clone(runs), func(r apiRun) bool { return r.Conclusion != "failure" && r.Conclusion != "timed_out" })
	}
	all := failed(known)
	keep(all[:min(1, len(all))], true) // enough to see if it got a machine
	branches := map[string]map[string]bool{}
	for _, r := range all {
		if branches[r.Event] == nil {
			branches[r.Event] = map[string]bool{}
		}
		branches[r.Event][r.branch()] = true
	}
	for event, names := range branches {
		if len(names) < f.cfg.FailingBranches/2 {
			continue
		}
		var page runPage
		if err := f.get(ctx, base+fmt.Sprint(pageSize)+"&event="+url.QueryEscape(event)+until, &page); err != nil {
			return err
		}
		keep(page.Runs, false)
		keep(failed(page.Runs), true)
	}
	return nil
}

// enoughOutcomes checks whether a full page can settle the failure streak.
// One topic can fail repeatedly while older failures on main remain hidden.
func enoughOutcomes(runs []apiRun, needed int) bool {
	finished, passed := 0, false
	branches := map[string]bool{}
	for _, r := range runs {
		switch r.Conclusion {
		case "", "skipped", "cancelled":
			continue
		case "success", "neutral":
			passed = true
		}
		finished++
		if r.HeadBranch != "" {
			branches[r.branch()] = true
		}
	}
	return finished >= needed && (passed || len(branches) >= needed)
}

// outcomes reads what the newest page alone cannot answer: how a workflow that
// mostly skips did when it ran, when its schedule last fired, and what failures
// have in common. It returns the runs that say how the workflow usually does.
func (f fetcher) outcomes(ctx context.Context, base, until string, newest []apiRun, keep func([]apiRun, bool)) ([]apiRun, error) {
	// A busy workflow's newest page holds no scheduled run, and an old one read
	// for another rule would look like a schedule that stopped.
	var scheduled runPage
	if err := f.get(ctx, base+"10&event=schedule"+until, &scheduled); err != nil {
		return nil, err
	}
	keep(scheduled.Runs, false)
	if len(newest) < pageSize || enoughOutcomes(newest, f.cfg.FailingBranches) {
		return newest, f.failures(ctx, base, until, newest, keep)
	}
	var behind []apiRun
	for _, status := range []string{"success", "neutral", "failure", "timed_out", "startup_failure", "cancelled"} {
		var last runPage
		if err := f.get(ctx, base+fmt.Sprint(pageSize)+"&status="+status+until, &last); err != nil {
			return nil, err
		}
		keep(last.Runs, false)
		behind = append(behind, last.Runs...)
	}
	return behind, f.failures(ctx, base, until, behind, keep)
}

func (r apiRun) attemptStart() time.Time {
	if r.StartedAt.IsZero() {
		return r.CreatedAt
	}
	return r.StartedAt
}

// billed adds up what the workflows of a repository used this month.
func (f fetcher) billed(ctx context.Context, res *fetched, workflows []apiWorkflow) error {
	used := make([]citrend.Usage, len(workflows))
	errs := make([]error, len(workflows))
	each(len(used), func(i int) { used[i], errs[i] = f.usage(ctx, res.input.Repo, workflows[i].ID) })
	for _, u := range used {
		res.used.Minutes += u.Minutes
		res.used.LastDay += u.LastDay
	}
	return errors.Join(errs...)
}

// usage estimates what a workflow used this month and in the last 24 hours.
func (f fetcher) usage(ctx context.Context, repo string, workflow int64) (citrend.Usage, error) {
	monthStart := time.Date(f.now.Year(), f.now.Month(), 1, 0, 0, 0, 0, time.UTC)
	dayStart := f.now.Add(-24 * time.Hour)
	month, hasRuns, err := f.spent(ctx, repo, workflow, monthStart)
	// A zero estimate can miss billed runs. Only an empty search covering
	// the entire rolling day makes the second search unnecessary.
	if err != nil || (!hasRuns && !dayStart.Before(monthStart)) {
		return citrend.Usage{}, err
	}
	day, _, err := f.spent(ctx, repo, workflow, dayStart)
	return citrend.Usage{Minutes: month, LastDay: day}, err
}

// spent estimates what a workflow used since from: the mean billed time of a
// sample, times the number of runs. Runs that skipped, still wait or never got
// a machine are in the sample too, at zero. The sample comes from the newest,
// the middle and the oldest runs, because what a run costs changes. It misses a
// run of an earlier month that somebody starts again. The boolean reports
// whether the search found any runs, regardless of their estimated cost.
func (f fetcher) spent(ctx context.Context, repo string, workflow int64, from time.Time) (float64, bool, error) {
	var page runPage
	var runs []apiRun
	created := from.Add(-longestJob) // such a run may still have worked after from
	span := url.QueryEscape(created.UTC().Format(time.RFC3339) + ".." + f.now.UTC().Format(time.RFC3339))
	read := func(n int) error {
		page.Runs = nil
		err := f.get(ctx, fmt.Sprintf("repos/%s/actions/workflows/%d/runs?per_page=%d&page=%d&created=%s", repo, workflow, pageSize, n, span), &page)
		runs = append(runs, page.Runs...)
		return err
	}
	if err := read(1); err != nil {
		return 0, false, err
	}
	total := page.Total
	last := (min(total, reachable) + pageSize - 1) / pageSize
	for _, n := range slices.Compact([]int{(last + 1) / 2, last}) {
		if n <= 1 {
			continue
		}
		if err := read(n); err != nil {
			return 0, false, err
		}
	}
	minutes, err := f.sample(ctx, repo, runs, total, from)
	return minutes, total > 0, err
}

// sample reads the jobs of some of the runs, and returns their mean billed time
// since from, times total.
func (f fetcher) sample(ctx context.Context, repo string, runs []apiRun, total int, from time.Time) (float64, error) {
	sum, read, missed := 0.0, 0, 0
	for _, r := range spread(runs, sampled) {
		filter := "latest"
		if r.Attempt > 1 {
			filter = "all" // every attempt used time
		}
		jobs, err := f.jobs(ctx, repo, r.ID, filter)
		if err != nil {
			missed++
			continue
		}
		read++
		// These jobs have a runner. Count work through the cutoff for a
		// running job in this billing sample only. The outcome is still open.
		for i, job := range jobs {
			if !job.Started.IsZero() && job.Ended.IsZero() && job.Conclusion == "" {
				jobs[i].Ended = f.now
			}
		}
		sum += citrend.Run{Jobs: between(jobs, from, f.now)}.Billed()
	}
	if missed > read {
		return 0, fmt.Errorf("%s: could not read the jobs of %s", repo, runCount(missed))
	}
	return sum / float64(max(read, 1)) * float64(total), nil
}

// between leaves out the job time before from and after to.
func between(jobs []citrend.Job, from, to time.Time) []citrend.Job {
	var out []citrend.Job
	for _, j := range jobs {
		// Clipping a missing start to the window would invent billed time.
		if j.Started.IsZero() || j.Ended.IsZero() {
			continue
		}
		if j.Started.Before(from) {
			j.Started = from
		}
		if j.Ended.After(to) {
			j.Ended = to
		}
		if j.Started.Before(j.Ended) {
			out = append(out, j)
		}
	}
	return out
}

// isSlow reports whether runs that ended this way usually take long enough to
// be worth reading. GitHub touches old runs, which makes them look slow; that
// only costs requests.
func isSlow(runs []apiRun, conclusion string) bool {
	var took []time.Duration
	for _, r := range runs {
		if start := r.attemptStart(); r.Conclusion == conclusion && !start.IsZero() {
			took = append(took, r.UpdatedAt.Sub(start))
		}
	}
	slices.Sort(took)
	return len(took) > 0 && took[len(took)/2] >= slowEnough
}

// spread takes up to n runs evenly across the list, so one busy hour does not
// speak for all of it.
func spread(runs []apiRun, n int) []apiRun {
	if len(runs) <= n {
		return runs
	}
	out := make([]apiRun, 0, n)
	for i := range n {
		out = append(out, runs[i*len(runs)/n])
	}
	return out
}

// jobs reads a run's jobs; filter "all" adds those of earlier attempts.
func (f fetcher) jobs(ctx context.Context, repo string, id int64, filter string) ([]citrend.Job, error) {
	var list []apiJob
	for n := 1; ; n++ {
		var page struct {
			Total int      `json:"total_count"`
			Jobs  []apiJob `json:"jobs"`
		}
		if err := f.get(ctx, fmt.Sprintf("repos/%s/actions/runs/%d/jobs?per_page=%d&page=%d&filter=%s", repo, id, pageSize, n, filter), &page); err != nil {
			return nil, err
		}
		list = append(list, page.Jobs...)
		if len(list) >= page.Total || len(page.Jobs) == 0 {
			break
		}
	}
	jobs := []citrend.Job{}
	for _, j := range list {
		// A job that never got a machine has no runner and cost nothing.
		if j.RunnerName == "" {
			continue
		}
		if !f.past && !j.StartedAt.IsZero() && j.CompletedAt.IsZero() { // live usage accrues until now
			j.CompletedAt = f.now
			// A job can start while we are still collecting pages. It had
			// accrued no time at the instant we began the report.
			if j.StartedAt.After(f.now) {
				j.CompletedAt = j.StartedAt
			}
		}
		jobs = append(jobs, citrend.Job{
			Name: j.Name, OS: system(j.Labels), Conclusion: j.Conclusion,
			Created: j.CreatedAt, Started: j.StartedAt, Ended: j.CompletedAt,
		})
	}
	return jobs, nil
}

func system(labels []string) string {
	all := strings.ToLower(strings.Join(labels, " "))
	switch {
	case slices.Contains(labels, "self-hosted"):
		return citrend.SelfHosted
	case strings.Contains(all, "mac"):
		return citrend.Mac
	case strings.Contains(all, "windows"):
		return citrend.Windows
	default:
		return citrend.Linux
	}
}

func convert(r apiRun, path string) citrend.Run {
	out := citrend.Run{
		ID: r.ID, Workflow: path, Event: r.Event, Branch: r.branch(), SHA: r.HeadSHA,
		Created: r.CreatedAt, Conclusion: r.Conclusion, Attempt: r.Attempt,
	}
	if len(r.PRs) > 0 {
		out.PR = r.PRs[0].Number
	}
	return out
}

// each runs f for every index, a few at a time.
func each(n int, f func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(parallel, n) {
		wg.Go(func() {
			for i := range next {
				f(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}
