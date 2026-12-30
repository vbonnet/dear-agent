package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

// brokenMainPause stops the loop while a check of the default branch fails
// (MLC-28). Merging on top of a break hides which change caused it, and every
// branch update spends a CI run on a base that can't pass. The fix goes in with
// safe-merge, which this doesn't stop.
type brokenMainPause struct {
	repo  string
	fetch func(ctx context.Context, args []string) ([]byte, error)
}

func newBrokenMainPause(repo string) *brokenMainPause {
	return &brokenMainPause{repo: repo, fetch: func(ctx context.Context, args []string) ([]byte, error) {
		return ghJSON(ctx, 30*time.Second, args)
	}}
}

// mainRun is one workflow run on the default branch.
type mainRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Event      string `json:"event"`
	WorkflowID int64  `json:"workflow_id"`
	Number     int64  `json:"run_number"`
	Attempt    int    `json:"run_attempt"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// checkFailed reports whether a conclusion says that something is wrong. A
// cancelled run, such as one that the next merge replaced, says nothing.
func checkFailed(conclusion string) bool {
	switch conclusion {
	case cihealth.ConclusionFailure, cihealth.ConclusionTimedOut,
		cihealth.ConclusionStartupFailure, cihealth.ConclusionActionRequired:
		return true
	}
	return false
}

// Paused implements mergeloop.PauseSource.
func (p *brokenMainPause) Paused(ctx context.Context) (bool, string, error) {
	branch, err := p.defaultBranch(ctx)
	if err != nil {
		return false, "", err
	}
	workflows, err := p.recentRuns(ctx, branch)
	if err != nil {
		return false, "", fmt.Errorf("reading the checks of %s: %w", branch, err)
	}
	finished := false
	for _, runs := range workflows {
		broken, err := p.brokenWorkflow(ctx, branch, runs)
		if err != nil {
			return false, "", fmt.Errorf("reading the checks of %s: %w", branch, err)
		}
		if broken != "" {
			return true, fmt.Sprintf("%s is broken: %s; merge the fix with safe-merge, and run %s on %s again if that skips the job", branch, broken, runs[0].Name, branch), nil
		}
		finished = finished || slices.ContainsFunc(runs, func(r mainRun) bool {
			return r.Conclusion == cihealth.ConclusionSuccess || checkFailed(r.Conclusion)
		})
	}
	if !finished {
		return false, "", fmt.Errorf("no recent check of %s has passed or failed, so nothing says whether it works", branch)
	}
	return false, "", nil
}

func (p *brokenMainPause) defaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := p.get(ctx, &repo, "api", "repos/"+p.repo); err != nil {
		return "", fmt.Errorf("looking up the default branch: %w", err)
	}
	if repo.DefaultBranch == "" {
		return "", errors.New("looking up the default branch: the reply names none")
	}
	return repo.DefaultBranch, nil
}

// recentRuns returns the latest 100 runs that a push to branch started, one list
// per workflow, with the newest run first. In this repository that is the last
// nine merges or so.
func (p *brokenMainPause) recentRuns(ctx context.Context, branch string) ([][]mainRun, error) {
	all, err := p.runs(ctx, "actions/runs", branch, "push", 100)
	if err != nil {
		return nil, err
	}
	byWorkflow := map[int64][]mainRun{}
	for _, r := range all {
		byWorkflow[r.WorkflowID] = append(byWorkflow[r.WorkflowID], r)
	}
	workflows := slices.Collect(maps.Values(byWorkflow))
	slices.SortFunc(workflows, func(a, b []mainRun) int { return cmp.Compare(a[0].WorkflowID, b[0].WorkflowID) })
	return workflows, nil
}

// runs lists the latest runs on branch that event started, newest first.
func (p *brokenMainPause) runs(ctx context.Context, path, branch, event string, limit int) ([]mainRun, error) {
	var reply struct {
		Runs []mainRun `json:"workflow_runs"`
	}
	// -X GET because gh turns a call with fields into a POST.
	if err := p.get(ctx, &reply, "api", "-X", "GET", fmt.Sprintf("repos/%s/%s", p.repo, path),
		"-f", "branch="+branch, "-f", "event="+event, "-f", fmt.Sprintf("per_page=%d", limit)); err != nil {
		return nil, err
	}
	if reply.Runs == nil {
		return nil, fmt.Errorf("the reply for %s has no list of runs", path)
	}
	for _, r := range reply.Runs {
		if r.ID == 0 || r.Event != event || r.WorkflowID == 0 || r.Number == 0 || r.Status == "" || (r.Status == "completed" && r.Conclusion == "") {
			return nil, fmt.Errorf("run %d of %q is missing its event, workflow, number or result", r.ID, r.Name)
		}
	}
	slices.SortFunc(reply.Runs, newestFirst)
	return reply.Runs, nil
}

func newestFirst(a, b mainRun) int { return cmp.Compare(b.Number, a.Number) }

// brokenWorkflow says what is broken in one workflow, given the runs that pushes
// started with the newest first, or "" when nothing is.
//
// A job that failed stays broken until the same job passes in a later run. The
// run's own result can't tell: after a merge that only changes documentation
// the tests are skipped, and the run passes without them. A push can also leave
// out tests that the pull request already passed, so a scheduled run, or one
// that a person starts, clears a failure too.
func (p *brokenMainPause) brokenWorkflow(ctx context.Context, branch string, runs []mainRun) (string, error) {
	oldestFailure := -1
	for i, r := range runs {
		// Only a run that didn't pass is worth running again, and the new
		// attempt hides how the last one ended.
		if r.Status != "completed" && r.Attempt > 1 {
			return fmt.Sprintf("%s is running again on %.7s", r.Name, r.HeadSHA), nil
		}
		if checkFailed(r.Conclusion) {
			oldestFailure = i
		}
	}
	if oldestFailure < 0 {
		return "", nil
	}
	runs, err := p.withOtherRuns(ctx, branch, runs[:oldestFailure+1])
	if err != nil {
		return "", err
	}

	passedLater := map[string]bool{}
	for _, r := range runs {
		if r.Status != "completed" {
			continue
		}
		jobs, err := p.jobs(ctx, r)
		if err != nil {
			return "", err
		}
		// In a cancelled run a job can fail just because the ones that it
		// waits for were cancelled.
		countsAsFailed := r.Event == "push" && checkFailed(r.Conclusion)
		if failed := failedJobs(jobs, passedLater); countsAsFailed && len(failed) > 0 {
			return fmt.Sprintf("%s failed on %.7s (%s)", r.Name, r.HeadSHA, strings.Join(failed, ", ")), nil
		}
		for name, conclusion := range jobs {
			passedLater[name] = passedLater[name] || conclusion == cihealth.ConclusionSuccess
		}
	}
	return "", nil
}

// failedJobs names the jobs that failed and haven't passed later, in order.
func failedJobs(jobs map[string]string, passedLater map[string]bool) []string {
	var failed []string
	for name, conclusion := range jobs {
		if checkFailed(conclusion) && !passedLater[name] {
			failed = append(failed, name)
		}
	}
	slices.Sort(failed)
	return failed
}

// withOtherRuns adds to the runs of one workflow the newer ones that a schedule
// or a person started on branch.
func (p *brokenMainPause) withOtherRuns(ctx context.Context, branch string, pushes []mainRun) ([]mainRun, error) {
	runs, oldest := slices.Clone(pushes), pushes[len(pushes)-1]
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		others, err := p.runs(ctx, fmt.Sprintf("actions/workflows/%d/runs", oldest.WorkflowID), branch, event, 20)
		if err != nil {
			return nil, err
		}
		runs = append(slices.DeleteFunc(others, func(r mainRun) bool { return r.Number < oldest.Number }), runs...)
	}
	slices.SortFunc(runs, newestFirst)
	return runs, nil
}

// startOfRun stands for getting as far as the jobs, which a broken workflow file
// prevents. Such a run has failed without a failed job.
const startOfRun = "before any job"

// jobs returns the conclusion of each job in a finished run's latest attempt,
// and of startOfRun.
func (p *brokenMainPause) jobs(ctx context.Context, r mainRun) (map[string]string, error) {
	var pages []struct {
		Jobs []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := p.get(ctx, &pages, "api", "--paginate", "--slurp",
		fmt.Sprintf("repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", p.repo, r.ID)); err != nil {
		return nil, err
	}
	jobs := map[string]string{}
	for _, page := range pages {
		if page.Jobs == nil {
			return nil, fmt.Errorf("the jobs of run %d have no list", r.ID)
		}
		for _, j := range page.Jobs {
			if j.Name == "" || j.Conclusion == "" {
				return nil, fmt.Errorf("a job of the finished run %d has no name or result", r.ID)
			}
			if !checkFailed(jobs[j.Name]) {
				jobs[j.Name] = j.Conclusion
			}
		}
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("the jobs of run %d have no list", r.ID)
	}
	if checkFailed(r.Conclusion) && !slices.ContainsFunc(slices.Collect(maps.Values(jobs)), checkFailed) {
		jobs[startOfRun] = r.Conclusion
	} else {
		jobs[startOfRun] = cihealth.ConclusionSuccess
	}
	return jobs, nil
}

func (p *brokenMainPause) get(ctx context.Context, out any, args ...string) error {
	data, err := p.fetch(ctx, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parsing reply: %w", err)
	}
	return nil
}
