package citrend

import (
	"fmt"
	"slices"
	"time"
)

// newest is how many of a workflow's latest runs the outcome rules look at.
const newest = 100

// outcomes finds workflows that stopped working, whatever their speed.
func (w workflow) outcomes() []Finding {
	recent := w.runs[:min(newest, len(w.runs))]
	recent = recent[:w.within(recent, w.cfg.BaseAge)]
	var out []Finding
	if f, ok := w.idle(recent); ok {
		return []Finding{f}
	}
	if f, ok := w.broken(recent); ok {
		out = append(out, f)
	}
	if f, ok := w.overdue(); ok {
		out = append(out, f)
	}
	return out
}

// within counts the leading runs that are younger than age.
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

// idle needs a month without one real run. A burst of a hundred skips can be a
// single busy hour of a workflow that does its job the rest of the time.
func (w workflow) idle(recent []Run) (Finding, bool) {
	if len(recent) < newest/2 {
		return Finding{}, false
	}
	month := w.runs[:w.within(w.runs, w.cfg.BaseAge)]
	if slices.ContainsFunc(month, func(r Run) bool { return r.Conclusion != conclusionSkipped }) {
		return Finding{}, false
	}
	return Finding{
		Kind: KindIdle, Workflow: w.path, Example: recent[0].ID,
		Summary: fmt.Sprintf("it did nothing for a month: its last %d runs all skipped every job", len(recent)),
		Next:    "Narrow its trigger, or remove it if nothing uses it.",
	}, true
}

// broken looks for an unbroken row of failures. Failures of one pull request
// prove nothing about the workflow, so on pull requests the row has to cross
// many branches. A schedule or the default branch always runs the same thing.
func (w workflow) broken(recent []Run) (Finding, bool) {
	streak, steady := 0, 0
	branches := map[string]bool{}
	var last Run
	startup := true
	for _, r := range recent {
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
		branches[r.Branch] = true
		if r.Event == "schedule" || r.Branch == w.in.Default {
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

// overdue compares the time since the last scheduled run with the usual gap.
// GitHub often starts schedules hours late, hence the wide allowance.
func (w workflow) overdue() (Finding, bool) {
	var times []time.Time
	for _, r := range w.runs {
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
	if silent < 2*usual+24 {
		return Finding{}, false
	}
	return Finding{
		Kind: KindOverdue, Workflow: w.path, Now: silent, Before: usual,
		Summary: fmt.Sprintf("its schedule last fired %.0f hours ago and usually fires every %.0f", silent, usual),
		Next:    "Check whether the schedule was removed or the workflow switched off.",
	}, true
}
