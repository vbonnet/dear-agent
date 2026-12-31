package citrend

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// outcomes finds workflows that stopped working, whatever their speed.
func (w workflow) outcomes() []Finding {
	month := w.runs[:w.within(w.runs, w.cfg.BaseAge)]
	if f, ok := w.broken(month); ok {
		return []Finding{f}
	}
	return nil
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

// onDefault tells a run of the default branch from a pull request's. A fork can
// open a pull request from its own branch of that name.
func (w workflow) onDefault(r Run) bool {
	return w.in.Default != "" && r.Branch == w.in.Default && !strings.HasPrefix(r.Event, "pull_request")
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
