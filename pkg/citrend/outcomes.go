package citrend

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// newest is how many runs an outcome rule looks at.
const newest = 100

// outcomes finds workflows that stopped working, whatever their speed.
func (w workflow) outcomes() []Finding {
	month := w.runs[:w.within(w.runs, w.cfg.BaseAge)]
	var out []Finding
	if f, ok := w.idle(); ok {
		out = append(out, f)
	} else if f, ok := w.broken(month); ok {
		out = append(out, f)
	} else {
		out = append(out, w.failingByEvent(month)...)
	}
	// Skips on one trigger say nothing about a schedule that stopped.
	if f, ok := w.overdue(); ok {
		out = append(out, f)
	}
	return out
}

// within counts the leading runs no older than age.
func (w workflow) within(runs []Run, age time.Duration) int {
	if i := slices.IndexFunc(runs, func(r Run) bool { return w.age(r) > age }); i >= 0 {
		return i
	}
	return len(runs)
}

// finished leaves out runs that say nothing about whether the workflow works.
func finished(r Run) bool {
	return r.Conclusion != conclusionCancelled && r.Conclusion != conclusionSkipped
}

func passed(r Run) bool {
	return r.Conclusion == conclusionSuccess || r.Conclusion == conclusionNeutral
}

// onDefault tells a run of the default branch from a pull request's. A fork can
// open a pull request from its own branch of that name.
func (w workflow) onDefault(r Run) bool {
	return w.in.Default != "" && r.Branch == w.in.Default && !strings.HasPrefix(r.Event, "pull_request")
}

// idle needs a month without one real run. A burst of a hundred skips can be a
// single busy hour of a workflow that does its job the rest of the time. A run
// that hasn't ended may still turn out to be real.
func (w workflow) idle() (Finding, bool) {
	month := w.started[:w.within(w.started, w.cfg.BaseAge)]
	if len(month) < newest/2 || slices.ContainsFunc(month, func(r Run) bool { return r.Conclusion != conclusionSkipped }) {
		return Finding{}, false
	}
	return Finding{
		Kind: KindIdle, Workflow: w.path, Example: month[0].ID,
		Summary: fmt.Sprintf("it did nothing for a month: its last %d runs all skipped every job", min(newest, len(month))),
		Next:    "Narrow its trigger, or remove it if nothing uses it.",
	}, true
}

// broken looks for an unbroken row of failures. Failures of one pull request
// prove nothing about the workflow, so on pull requests the row has to cross
// many branches. A schedule or the default branch always runs the same thing.
// It takes the whole month, so that skipped runs can't crowd the failures out.
func (w workflow) broken(month []Run) (Finding, bool) {
	streak, steady := 0, 0
	branches := map[string]bool{}
	var last Run
	startup := true
	for _, r := range month {
		if !finished(r) {
			continue
		}
		if passed(r) {
			break
		}
		if streak == 0 {
			last = r
		}
		streak++
		startup = startup && r.Conclusion == "startup_failure"
		if r.Branch != "" {
			branches[r.Branch] = true
		}
		if r.Event == "schedule" || w.onDefault(r) {
			steady++
		}
	}
	if steady < w.cfg.ScheduledFailStreak && len(branches) < w.cfg.FailingBranches {
		return Finding{}, false
	}
	f := Finding{
		Kind: KindBroken, Workflow: w.path, Example: last.ID,
		Summary: fmt.Sprintf("its last %s all failed", plural(streak, "finished run")),
		Next:    "Read the newest failure. Propose a fix if the cause is in the repository; a setting or a permission is the owner's.",
	}
	switch {
	case startup:
		f.Summary = fmt.Sprintf("GitHub refused to start its last %s", plural(streak, "run"))
		f.Next = "No job started, so there is no log. Check the workflow file, then the repository's Actions policies, which only the owner can change."
	case last.Jobs != nil && len(last.Jobs) == 0:
		f.Summary = fmt.Sprintf("its last %s all failed, and the newest never got a machine", plural(streak, "finished run"))
		f.Next = "Read the job's annotation. On a private repository this usually means that the account's included time is used up."
	}
	return f, true
}

// failingByEvent judges each trigger by itself. A workflow can pass without
// doing anything on one trigger, which would hide its failures on another. A job
// that fails on several triggers is reported once, for the first by name.
func (w workflow) failingByEvent(month []Run) []Finding {
	byEvent := map[string][]Run{}
	for _, r := range month {
		if finished(r) && w.age(r) <= w.cfg.RecentAge && len(byEvent[r.Event]) < newest {
			byEvent[r.Event] = append(byEvent[r.Event], r)
		}
	}
	var out []Finding
	reported := map[string]bool{}
	for _, event := range slices.Sorted(maps.Keys(byEvent)) {
		if job, f := w.failing(byEvent[event]); job != "" && !reported[job] {
			reported[job] = true
			out = append(out, f)
		}
	}
	return out
}

// failing looks for one job that fails on many branches while others pass: a
// shared cause, not many separate mistakes. A run counts for the job that
// failed first, because a job that sums up the others always fails with them. It
// counts in a run that passed too, when the workflow lets that job fail. The
// result names the job, or is empty when there is none.
func (w workflow) failing(runs []Run) (string, Finding) {
	type tally struct {
		runs     int
		branches map[string]bool
		last     Run
	}
	jobs := map[string]*tally{}
	for _, r := range runs {
		name := firstFailure(r)
		if name == "" {
			continue
		}
		if jobs[name] == nil {
			jobs[name] = &tally{branches: map[string]bool{}, last: r}
		}
		jobs[name].runs++
		if r.Branch != "" {
			jobs[name].branches[r.Branch] = true
		}
	}
	worst := ""
	for name, t := range jobs {
		if len(t.branches) < w.cfg.FailingBranches || float64(t.runs) < w.cfg.FailingShare*float64(len(runs)) {
			continue
		}
		if worst == "" || t.runs > jobs[worst].runs || (t.runs == jobs[worst].runs && name < worst) {
			worst = name
		}
	}
	if worst == "" {
		return "", Finding{}
	}
	t := jobs[worst]
	return worst, Finding{
		Kind: KindFailing, Workflow: w.path, Example: t.last.ID,
		Summary: fmt.Sprintf("%s failed first in %d of its last %d finished runs, on %s", worst, t.runs, len(runs), plural(len(t.branches), "branch")),
		Next:    "Compare two failures from different branches. The same message on both means one shared cause.",
	}
}

func firstFailure(r Run) string {
	var first Job
	for _, j := range r.Jobs {
		if j.Conclusion != "failure" && j.Conclusion != "timed_out" {
			continue
		}
		if first.Conclusion == "" || failedEarlier(j, first) {
			first = j
		}
	}
	return first.Name
}

// Prefer observed end times. Names settle ties, including two missing times,
// so reordering jobs cannot change the reported cause.
func failedEarlier(a, b Job) bool {
	if a.Ended.IsZero() != b.Ended.IsZero() {
		return !a.Ended.IsZero()
	}
	if a.Ended.Equal(b.Ended) {
		return a.Name < b.Name
	}
	return a.Ended.Before(b.Ended)
}

// overdue compares the time since the last scheduled run with the usual gap.
// GitHub often starts schedules hours late, hence the wide allowance. A run that
// hasn't ended counts too: the schedule fired.
func (w workflow) overdue() (Finding, bool) {
	var times []time.Time
	for _, r := range w.started {
		if r.Event == "schedule" && len(times) < 10 {
			times = append(times, r.Created)
		}
	}
	if len(times) < 3 {
		return Finding{}, false
	}
	gaps := make([]float64, 0, len(times)-1)
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i-1].Sub(times[i]).Hours())
	}
	usual, silent := median(gaps), w.in.Now.Sub(times[0]).Hours()
	if silent <= 2*usual+24 {
		return Finding{}, false
	}
	return Finding{
		Kind: KindOverdue, Workflow: w.path, Now: silent, Before: usual,
		Summary: fmt.Sprintf("its schedule last fired %.0f hours ago and usually fires every %.0f", silent, usual),
		Next:    "Check whether the schedule was removed or the workflow switched off.",
	}, true
}
