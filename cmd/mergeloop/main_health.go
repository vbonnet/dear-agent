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
	now   func() time.Time
	fetch func(ctx context.Context, args []string) ([]byte, error)
}

func newBrokenMainPause(repo string) *brokenMainPause {
	return &brokenMainPause{repo: repo, now: time.Now, fetch: func(ctx context.Context, args []string) ([]byte, error) {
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

// lookBack is how long a failure counts. A failure that nothing cleared keeps
// the loop stopped for this long, so a job that no longer exists can't stop it
// forever.
const lookBack = 14 * 24 * time.Hour

// Statuses to ask GitHub for. Its documentation leaves out startup_failure, but
// it does filter by it. A run that is being repeated, or whose repeat was
// cancelled, no longer shows that it failed.
var (
	failedStatuses = []string{cihealth.ConclusionFailure, cihealth.ConclusionTimedOut,
		cihealth.ConclusionStartupFailure, cihealth.ConclusionActionRequired}
	unsettledStatuses = []string{cihealth.ConclusionCancelled, "in_progress", "queued", "pending", "waiting", "requested"}
)

// Paused implements mergeloop.PauseSource.
func (p *brokenMainPause) Paused(ctx context.Context) (bool, string, error) {
	branch, err := p.defaultBranch(ctx)
	if err != nil {
		return false, "", err
	}
	broken, err := p.brokenCheck(ctx, branch)
	if err != nil {
		return false, "", fmt.Errorf("reading the checks of %s: %w", branch, err)
	}
	return broken != "", broken, nil
}

// brokenCheck says which check of branch fails, or "" when none does.
func (p *brokenMainPause) brokenCheck(ctx context.Context, branch string) (string, error) {
	if err := p.somethingPassed(ctx, branch); err != nil {
		return "", err
	}
	suspects, err := p.suspects(ctx, branch)
	if err != nil {
		return "", err
	}
	workflows := map[int64][]mainRun{}
	for _, r := range suspects {
		results, err := p.results(ctx, r)
		if err != nil {
			return "", err
		}
		var failed []string
		for name, conclusion := range results {
			if checkFailed(conclusion) {
				failed = append(failed, name)
			}
		}
		slices.Sort(failed)
		if len(failed) == 0 {
			continue
		}
		if _, known := workflows[r.WorkflowID]; !known {
			if workflows[r.WorkflowID], err = p.workflowRuns(ctx, branch, r.WorkflowID); err != nil {
				return "", err
			}
		}
		if failed, err = p.stillBroken(ctx, failed, r, workflows[r.WorkflowID]); err != nil {
			return "", err
		}
		if len(failed) > 0 && !p.retired(ctx, r.WorkflowID) {
			return fmt.Sprintf("%s is broken: %s failed on %.7s (%s); merge the fix with safe-merge, and run %s on %s again if that skips the job",
				branch, r.Name, r.HeadSHA, strings.Join(failed, ", "), r.Name, branch), nil
		}
	}
	return "", nil
}

// somethingPassed returns an error when no run for a push to branch has passed,
// since a list without failures says nothing then.
func (p *brokenMainPause) somethingPassed(ctx context.Context, branch string) error {
	var reply struct {
		Runs []mainRun `json:"workflow_runs"`
	}
	if err := p.get(ctx, &reply, "api", "-X", "GET", fmt.Sprintf("repos/%s/actions/runs", p.repo),
		"-f", "branch="+branch, "-f", "event=push", "-f", "per_page=1", "-f", "created=>="+p.since(), "-f", "status=success"); err != nil {
		return err
	}
	if len(reply.Runs) == 0 || reply.Runs[0].Conclusion != cihealth.ConclusionSuccess {
		return errors.New("none has passed lately, so nothing says whether it works")
	}
	return nil
}

// since is the day from which failures count.
func (p *brokenMainPause) since() string {
	return p.now().Add(-lookBack).UTC().Format(time.DateOnly)
}

// suspects returns the runs that a push to branch started and that failed, or
// may have failed before they were repeated, newest first.
func (p *brokenMainPause) suspects(ctx context.Context, branch string) ([]mainRun, error) {
	var suspects []mainRun
	for _, status := range slices.Concat(failedStatuses, unsettledStatuses) {
		runs, err := p.runs(ctx, "actions/runs", branch, "push", "status="+status)
		if err != nil {
			return nil, err
		}
		suspects = append(suspects, slices.DeleteFunc(runs, func(r mainRun) bool {
			return !checkFailed(r.Conclusion) && r.Attempt == 1
		})...)
	}
	slices.SortFunc(suspects, func(a, b mainRun) int { return cmp.Compare(b.ID, a.ID) })
	return suspects, nil
}

// results says how each job of r last passed or failed. It looks at every
// attempt, since a repeat can be cancelled or still run. GitHub lists the jobs
// that a repeat left alone with their earlier result, so once an attempt passed
// as a whole, no failure before it counts.
func (p *brokenMainPause) results(ctx context.Context, r mainRun) (map[string]string, error) {
	last, passed := map[string]string{}, false
	for n := r.Attempt; n > 0; n-- {
		attempt := r
		path := fmt.Sprintf("actions/runs/%d/attempts/%d", r.ID, n)
		if n < r.Attempt {
			attempt = mainRun{}
			if err := p.get(ctx, &attempt, "api", fmt.Sprintf("repos/%s/%s", p.repo, path)); err != nil {
				return nil, err
			}
			if attempt.ID != r.ID || attempt.Conclusion == "" {
				return nil, fmt.Errorf("attempt %d of run %d has no result", n, r.ID)
			}
		}
		if attempt.Conclusion == "" {
			continue
		}
		jobs, err := p.jobs(ctx, path+"/jobs?per_page=100", attempt.Conclusion)
		if err != nil {
			return nil, err
		}
		for name, conclusion := range jobs {
			// In a cancelled run a job can fail just because the ones that it
			// waits for were cancelled.
			counts := conclusion == cihealth.ConclusionSuccess || (!passed && checkFailed(conclusion) && checkFailed(attempt.Conclusion))
			if last[name] == "" && counts {
				last[name] = conclusion
			}
		}
		passed = passed || attempt.Conclusion == cihealth.ConclusionSuccess
	}
	return last, nil
}

// workflowRuns returns the runs of one workflow on branch, oldest
// first. It leaves out runs for a fork's pull request, whose branch can have
// the same name.
func (p *brokenMainPause) workflowRuns(ctx context.Context, branch string, workflow int64) ([]mainRun, error) {
	var all []mainRun
	for _, event := range []string{"push", "schedule", "workflow_dispatch"} {
		runs, err := p.runs(ctx, fmt.Sprintf("actions/workflows/%d/runs", workflow), branch, event)
		if err != nil {
			return nil, err
		}
		all = append(all, runs...)
	}
	slices.SortFunc(all, func(a, b mainRun) int { return cmp.Compare(a.Number, b.Number) })
	return all, nil
}

// retired reports whether somebody removed a workflow or turned it off, so that
// nothing can clear a failure in it. If that can't be read, the failure stands.
func (p *brokenMainPause) retired(ctx context.Context, workflow int64) bool {
	var w struct {
		State string `json:"state"`
	}
	err := p.get(ctx, &w, "api", fmt.Sprintf("repos/%s/actions/workflows/%d", p.repo, workflow))
	if err != nil {
		return false
	}
	switch w.State {
	case "deleted", "disabled_fork", "disabled_inactivity", "disabled_manually":
		return true
	}
	return false
}

// stillBroken returns those of r's failed jobs that no later run has cleared.
//
// The next run's own result can't tell: after a merge that only changes
// documentation the tests are skipped, and the run passes without them. So the
// same job has to pass. A daily run, or one that a person starts, leaves nothing
// out, so when it passes it clears every failure before it. That covers a job
// that was renamed, and tests that a push leaves out because the pull request
// already passed them.
func (p *brokenMainPause) stillBroken(ctx context.Context, failed []string, r mainRun, runs []mainRun) ([]string, error) {
	later := slices.DeleteFunc(slices.Clone(runs), func(l mainRun) bool { return l.Number <= r.Number })
	if slices.ContainsFunc(later, func(l mainRun) bool {
		return l.Event != "push" && l.Conclusion == cihealth.ConclusionSuccess
	}) {
		return nil, nil
	}
	for _, l := range later {
		results, err := p.results(ctx, l)
		if err != nil {
			return nil, err
		}
		failed = slices.DeleteFunc(failed, func(name string) bool { return results[name] == cihealth.ConclusionSuccess })
		if len(failed) == 0 {
			return nil, nil
		}
	}
	return failed, nil
}

// runs lists the runs on branch that event started within lookBack.
func (p *brokenMainPause) runs(ctx context.Context, path, branch, event string, fields ...string) ([]mainRun, error) {
	// -X GET because gh turns a call with fields into a POST.
	args := []string{"api", "--paginate", "--slurp", "-X", "GET", fmt.Sprintf("repos/%s/%s", p.repo, path)}
	for _, field := range append([]string{"branch=" + branch, "event=" + event, "per_page=100",
		"created=>=" + p.since()}, fields...) {
		args = append(args, "-f", field)
	}
	var pages []struct {
		Runs []mainRun `json:"workflow_runs"`
	}
	if err := p.get(ctx, &pages, args...); err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("the reply for %s has no list of runs", path)
	}
	var runs []mainRun
	for _, page := range pages {
		if page.Runs == nil {
			return nil, fmt.Errorf("the reply for %s has no list of runs", path)
		}
		runs = append(runs, page.Runs...)
	}
	for _, r := range runs {
		if r.ID == 0 || r.Event != event || r.WorkflowID == 0 || r.Number == 0 || r.Attempt == 0 ||
			r.Status == "" || (r.Status == "completed" && r.Conclusion == "") {
			return nil, fmt.Errorf("run %d of %q is missing its event, workflow, number or result", r.ID, r.Name)
		}
	}
	return runs, nil
}

// startOfRun stands for getting as far as the jobs, which a broken workflow file
// prevents. Such a run has failed without a failed job.
const startOfRun = "before any job"

// jobs returns the conclusion of each job at path, and of startOfRun. The path
// belongs to a finished run with this conclusion.
func (p *brokenMainPause) jobs(ctx context.Context, path, runConclusion string) (map[string]string, error) {
	var pages []struct {
		Jobs []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := p.get(ctx, &pages, "api", "--paginate", "--slurp", fmt.Sprintf("repos/%s/%s", p.repo, path)); err != nil {
		return nil, err
	}
	jobs := map[string]string{}
	for _, page := range pages {
		if page.Jobs == nil {
			return nil, fmt.Errorf("the reply for %s has no list of jobs", path)
		}
		for _, j := range page.Jobs {
			if j.Name == "" || j.Conclusion == "" {
				return nil, fmt.Errorf("a job in %s has no name or result", path)
			}
			if !checkFailed(jobs[j.Name]) {
				jobs[j.Name] = j.Conclusion
			}
		}
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("the reply for %s has no list of jobs", path)
	}
	if checkFailed(runConclusion) && !slices.ContainsFunc(slices.Collect(maps.Values(jobs)), checkFailed) {
		jobs[startOfRun] = runConclusion
	} else if len(jobs) > 0 {
		jobs[startOfRun] = cihealth.ConclusionSuccess
	}
	return jobs, nil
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
