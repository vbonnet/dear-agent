package citrend

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
)

// times compares speed, machine time, waiting, and thrown-away work.
func (w workflow) times() ([]Finding, Metric, bool) {
	// A caller may configure only outcome rules. No timing comparison
	// can be made without positive sample sizes and minimum counts.
	if min(w.cfg.Recent, w.cfg.Baseline, w.cfg.MinRecent, w.cfg.MinBase) <= 0 {
		return nil, Metric{}, false
	}
	var out []Finding
	add := func(f Finding, ok bool) {
		if ok {
			f.Workflow = w.path
			out = append(out, f)
		}
	}
	// This comes first: a workflow whose runs are nearly all cancelled has too
	// few successful ones for the other rules.
	share, enough := w.cancelledShare()
	if share != nil {
		add(Finding{
			Kind: KindCancelled, Now: *share,
			Summary: fmt.Sprintf("%.0f%% of its recent machine time went to runs that were cancelled", *share*100),
			Next:    "See what cancels them. Batching pushes or starting slow jobs later is a choice for the owner.",
		}, enough && *share >= w.cfg.CancelledShare)
	}

	var ok []Run // successful first attempts, newest first
	for _, r := range w.runs {
		if r.Conclusion == conclusionSuccess && r.Attempt == 1 {
			ok = append(ok, r)
		}
	}
	ok = w.usualTrigger(ok)
	// So does this one: a branch has its own two runs, whatever the week held.
	for _, f := range w.branches(ok[:w.within(ok, w.cfg.BaseAge)]) {
		add(f, true)
	}
	// Missing timings must not change the usual trigger or which two
	// successful runs are newest on a branch.
	ok = slices.DeleteFunc(ok, func(r Run) bool { return len(r.Jobs) == 0 })
	recent := ok[:min(w.cfg.Recent, w.within(ok, w.cfg.RecentAge))]
	if len(recent) < w.cfg.MinRecent {
		return out, Metric{}, false
	}
	older := ok[len(recent):]
	base := older[:min(w.cfg.Baseline, w.within(older, w.cfg.BaseAge))]
	start := sort.Search(len(older), func(i int) bool { return w.age(older[i]) >= w.cfg.LongAgo })
	old := older[start:]
	old = old[:min(w.cfg.Baseline, len(old))]

	m := Metric{
		Workflow: w.path, Runs: len(recent),
		LongestJob: median(pick(recent, Run.Longest)),
		Work:       median(pick(recent, Run.Work)),
		Queue:      median(pick(recent, Run.Queue)), CancelledShare: share,
	}
	jumped := false
	if len(base) >= w.cfg.MinBase {
		slower, isSlower := w.slower(recent, base)
		jumped = isSlower
		add(slower, isSlower)
		if !isSlower {
			add(w.dearer(recent, base))
		}
	}
	if !jumped && len(old) >= w.cfg.MinBase {
		add(w.creep(recent, old))
	}
	add(w.queue(m.Queue, recent))
	return out, m, true
}

// usualTrigger keeps the runs of the trigger that most recent runs came from. A
// schedule often runs other jobs than a pull request, so a different mix of the
// two would look like a change of speed.
func (w workflow) usualTrigger(runs []Run) []Run {
	var events []string
	for _, r := range runs[:w.within(runs, w.cfg.BaseAge)] {
		events = append(events, r.Event)
	}
	usual := UsualTrigger(events)
	return slices.DeleteFunc(slices.Clone(runs), func(r Run) bool { return r.Event != usual })
}

// UsualTrigger returns the most common of the runs' triggers. A caller that
// reads only some runs uses it to read the ones that get compared.
func UsualTrigger(events []string) string {
	count := map[string]int{}
	usual := ""
	for _, e := range events {
		count[e]++
		if count[e] > count[usual] {
			usual = e
		}
	}
	return usual
}

func (w workflow) grew(now, before, ratio float64) bool {
	return now >= before*ratio && now-before >= w.cfg.MinExtra
}

func (w workflow) slower(recent, base []Run) (Finding, bool) {
	now, before := median(pick(recent, Run.Longest)), median(pick(base, Run.Longest))
	if !w.grew(now, before, w.cfg.StepRatio) {
		return Finding{}, false
	}
	first := firstSlow(slices.Concat(recent, base), (now+before)/2)
	return Finding{
		Kind: KindSlower, Now: now, Before: before, Example: first.ID, Branch: first.Branch,
		Summary: fmt.Sprintf("its slowest job, %s, takes %.0f minutes, up from %.0f",
			slowestJob(recent), now, before),
		Next: "Compare the steps of the first slow run with one before it. A lost cache or a wrong trigger gets a fix; new tests are a choice for the owner.",
	}, true
}

func (w workflow) dearer(recent, base []Run) (Finding, bool) {
	now, before := median(pick(recent, Run.Work)), median(pick(base, Run.Work))
	if !w.grew(now, before, w.cfg.CreepRatio) {
		return Finding{}, false
	}
	return Finding{
		Kind: KindDearer, Now: now, Before: before, Example: recent[0].ID,
		Summary: fmt.Sprintf("a run uses %.1f times the machine time it did; most of it is %s",
			now/max(before, 1), biggestChange(recent, base)),
		Next: "Check whether that job is new, runs twice, or moved to a dearer machine.",
	}, true
}

func (w workflow) creep(recent, old []Run) (Finding, bool) {
	now, before := median(pick(recent, Run.Longest)), median(pick(old, Run.Longest))
	if !w.grew(now, before, w.cfg.CreepRatio) {
		return Finding{}, false
	}
	return Finding{
		Kind: KindCreep, Now: now, Before: before, Example: recent[0].ID,
		Summary: fmt.Sprintf("its slowest job, %s, takes %.0f minutes, against %.0f around %s",
			slowestJob(recent), now, before, old[0].Created.Format("January 2")),
		Next: "No single change did this. Bring the owner the largest jobs and what splitting or caching would save.",
	}, true
}

func (w workflow) queue(wait float64, recent []Run) (Finding, bool) {
	if wait < w.cfg.QueueMinutes {
		return Finding{}, false
	}
	slowest := slices.MaxFunc(recent, func(a, b Run) int { return cmp.Compare(a.Queue(), b.Queue()) })
	job := slices.MaxFunc(slowest.Jobs, func(a, b Job) int { return cmp.Compare(a.queued(), b.queued()) })
	return Finding{
		Kind: KindQueue, Now: wait, Example: slowest.ID,
		Summary: fmt.Sprintf("a job usually waits %.0f minutes for a machine; the longest wait was %.0f, for %s", wait, slowest.Queue(), job.Name),
		Next:    "The plan limits how many machines run at once. Fewer runs or fewer jobs on that system is a choice for the owner.",
	}, true
}

// branches finds a branch whose newest successful run is far slower than the
// other branches' runs, before it reaches the default branch.
func (w workflow) branches(runs []Run) []Finding {
	byBranch := map[string][]Run{}
	var order []string
	for _, r := range runs {
		if r.Branch == "" || w.onDefault(r) {
			continue
		}
		if byBranch[r.Branch] == nil {
			order = append(order, r.Branch)
		}
		byBranch[r.Branch] = append(byBranch[r.Branch], r)
	}
	var out []Finding
	for _, name := range order {
		mine := byBranch[name]
		// One slow run can be a slow machine. Two in a row on one branch is not.
		if len(mine) < 2 || w.age(mine[0]) > w.cfg.RecentAge || len(mine[0].Jobs) == 0 || len(mine[1].Jobs) == 0 {
			continue
		}
		others := w.branchBaseline(runs, name)
		if len(others) < w.cfg.MinBase {
			continue
		}
		f, ok := w.slowBranch(mine[:2], others)
		if ok {
			f.Branch, f.Example = name, mine[0].ID
			out = append(out, f)
		}
	}
	return out
}

func (w workflow) branchBaseline(runs []Run, name string) []Run {
	var others []Run
	for _, r := range runs {
		if len(r.Jobs) > 0 && r.Branch != "" && (w.onDefault(r) || r.Branch != name) {
			others = append(others, r)
		}
	}
	return others
}

func (w workflow) slowBranch(mine, others []Run) (Finding, bool) {
	const next = "Tell the author before it merges. Propose a fix if it is a misconfiguration."
	now, before := min(mine[0].Longest(), mine[1].Longest()), median(pick(others, Run.Longest))
	if w.grew(now, before, w.cfg.BranchRatio) {
		return Finding{
			Kind: KindBranch, Now: now, Before: before, Next: next,
			Summary: fmt.Sprintf("branch %s takes %.0f minutes where others take %.0f, in %s", mine[0].Branch, now, before, slowestJob(mine)),
		}, true
	}
	now, before = min(mine[0].Work(), mine[1].Work()), median(pick(others, Run.Work))
	if w.grew(now, before, w.cfg.BranchWorkRatio) {
		return Finding{
			Kind: KindBranch, Now: now, Before: before, Next: next,
			Summary: fmt.Sprintf("branch %s uses %.1f times the machine time of others; most of it is %s", mine[0].Branch, now/max(before, 1), biggestChange(mine, others)),
		}, true
	}
	return Finding{}, false
}

// cancelledShare is the part of the machine time that went to cancelled runs,
// and whether enough runs are known. The caller may know the jobs of every
// failure and of few other runs, so each outcome counts with its number of runs
// times its own mean.
func (w workflow) cancelledShare() (*float64, bool) {
	type group struct {
		runs, known int
		work        float64
	}
	byOutcome := map[string]group{}
	var others group // every run that was not cancelled
	for i, r := range w.runs {
		if i == newest || w.age(r) > w.cfg.RecentAge {
			break
		}
		if r.Conclusion == conclusionSkipped {
			continue
		}
		g := byOutcome[r.Conclusion]
		g.runs++
		if r.Jobs != nil {
			g.known++
			g.work += r.Work()
		}
		byOutcome[r.Conclusion] = g
	}
	cancelled := byOutcome[conclusionCancelled]
	delete(byOutcome, conclusionCancelled)
	for _, g := range byOutcome {
		others.runs += g.runs
		others.known += g.known
		others.work += g.work
	}
	time := func(g, like group) float64 { return like.work / float64(max(like.known, 1)) * float64(g.runs) }
	lost := time(cancelled, cancelled)
	total := lost
	for _, outcome := range slices.Sorted(maps.Keys(byOutcome)) { // sorted, so the sum never varies
		g := byOutcome[outcome]
		if g.known == 0 { // a rare outcome that no sample caught
			total += time(g, others)
		} else {
			total += time(g, g)
		}
	}
	unknown := (cancelled.runs > 0 && cancelled.known == 0) || (others.runs > 0 && others.known == 0)
	if total == 0 || unknown {
		return nil, false
	}
	share := lost / total
	return &share, cancelled.known+others.known >= w.cfg.Recent
}

// slowestJob names the job that is most often the slowest one.
func slowestJob(runs []Run) string {
	count := map[string]int{}
	best := ""
	for _, r := range runs {
		if len(r.Jobs) == 0 {
			continue
		}
		name := slices.MaxFunc(r.Jobs, func(a, b Job) int { return cmp.Compare(a.minutes(), b.minutes()) }).Name
		count[name]++
		if count[name] > count[best] {
			best = name
		}
	}
	return best
}

// biggestChange names the job that added the most machine time per run.
func biggestChange(recent, base []Run) string {
	perRun := func(runs []Run) map[string]float64 {
		m := map[string]float64{}
		for _, r := range runs {
			for _, j := range r.Jobs {
				m[j.Name] += j.minutes() * weight(j.OS) / float64(len(runs))
			}
		}
		return m
	}
	now, before := perRun(recent), perRun(base)
	best, gain := "no single job", 0.0
	for name, minutes := range now {
		d := minutes - before[name]
		if d > gain || (d == gain && d > 0 && name < best) {
			best, gain = name, d
		}
	}
	return best
}

// firstSlow returns the run after which most runs stay above the middle
// between the old and the new speed. runs is newest first. When
// runs turned fast again after the slow stretch, the score may never pass zero.
func firstSlow(runs []Run, middle float64) Run {
	best, at, score := -1, 0, 0
	for i, r := range runs {
		if r.Longest() > middle {
			score++
		} else {
			score--
		}
		if score > best {
			best, at = score, i
		}
	}
	return runs[at]
}
