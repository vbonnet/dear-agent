// Package citrend decides whether a repository's CI is getting slower, dearer,
// or badly timed.
//
// The other monitors ask whether main is red (tools/ci-escape-analysis) or
// whether one check blocks the open queue (pkg/gatehealth). A build that takes
// twice as long as last month is green, so both stay silent. This package
// compares recent runs with earlier ones and names what changed.
//
// Everything here is a pure function of an Input. Fetching from GitHub lives in
// cmd/ci-trend, so any past day can be replayed from saved runs.
package citrend

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Conclusions this package treats specially, as GitHub spells them.
const (
	conclusionSuccess   = "success"
	conclusionSkipped   = "skipped"
	conclusionCancelled = "cancelled"
	conclusionNeutral   = "neutral"
)

// Runner systems. A job's cost depends on its system, see weight.
const (
	Linux      = "linux"
	Windows    = "windows"
	Mac        = "mac"
	SelfHosted = "self-hosted" // the owner's own machine
)

// Job is one job of a run. Skipped jobs are left out by the caller.
type Job struct {
	Name       string    `json:"name"`
	OS         string    `json:"os"`
	Created    time.Time `json:"created"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	Conclusion string    `json:"conclusion"`
}

func (j Job) minutes() float64 {
	if j.Started.IsZero() || j.Ended.IsZero() {
		return 0
	}
	return max(0, j.Ended.Sub(j.Started).Minutes())
}

func (j Job) queued() float64 {
	if j.Created.IsZero() || j.Started.IsZero() {
		return 0
	}
	return max(0, j.Started.Sub(j.Created).Minutes())
}

// Run is one workflow run. Jobs is nil when they were not fetched, which is
// different from a run that started no job.
type Run struct {
	ID         int64     `json:"id"`
	Workflow   string    `json:"workflow"`
	Event      string    `json:"event"`
	Branch     string    `json:"branch"`
	SHA        string    `json:"sha"`
	PR         int       `json:"pr,omitempty"`
	Created    time.Time `json:"created"`
	Conclusion string    `json:"conclusion"`
	Attempt    int       `json:"attempt"`
	Jobs       []Job     `json:"jobs"`
}

// endedAfter goes by the jobs. GitHub keeps no end time for a run itself, only
// an update time that it also changes later.
func (r Run) endedAfter(t time.Time) bool {
	return slices.ContainsFunc(r.Jobs, func(j Job) bool { return j.Ended.After(t) })
}

// Input is everything one evaluation reads.
type Input struct {
	Repo    string    `json:"repo"`
	Default string    `json:"default_branch"`
	Now     time.Time `json:"now"`
	Runs    []Run     `json:"runs"`
	// Disabled lists workflows that GitHub switched off because the repository
	// was quiet, so their schedules no longer fire.
	Disabled []string `json:"disabled,omitempty"`
}

// Config holds the limits. DefaultConfig's values come from replaying this
// repository's own history; SPEC.md records how they did.
type Config struct {
	Recent, Baseline    int           // successful runs in each group
	MinRecent, MinBase  int           // fewer than this is not evidence
	RecentAge, BaseAge  time.Duration // how far back each group may reach
	LongAgo             time.Duration // age of the comparison for slow growth
	StepRatio           float64       // recent over baseline that counts as a jump
	CreepRatio          float64       // recent over LongAgo that counts as growth
	MinExtra            float64       // minutes added before a ratio matters
	QueueMinutes        float64       // median wait for a machine
	CancelledShare      float64       // share of job time spent on cancelled runs
	BranchRatio         float64       // one branch's slowest job against all others
	BranchWorkRatio     float64       // one branch's machine time against all others
	FailingBranches     int           // branches a check must fail on
	FailingShare        float64       // share of finished runs that failed
	ScheduledFailStreak int           // scheduled failures in a row
}

// DefaultConfig returns the shipped limits.
func DefaultConfig() Config {
	const day = 24 * time.Hour
	return Config{
		Recent: 20, Baseline: 40, MinRecent: 8, MinBase: 15,
		RecentAge: 7 * day, BaseAge: 30 * day, LongAgo: 90 * day,
		StepRatio: 1.25, CreepRatio: 1.5, MinExtra: 3,
		QueueMinutes: 10, CancelledShare: 0.4, BranchRatio: 1.5, BranchWorkRatio: 2,
		FailingBranches: 8, FailingShare: 0.15, ScheduledFailStreak: 3,
	}
}

// Kind names what is wrong.
type Kind string

// The kinds, in the order a reader should meet them.
const (
	KindBroken    Kind = "broken"     // nothing succeeds any more
	KindFailing   Kind = "failing"    // fails on many branches at once
	KindSwitchOff Kind = "off"        // GitHub disabled the schedule
	KindOverdue   Kind = "overdue"    // a schedule stopped firing
	KindSlower    Kind = "slower"     // jumped
	KindBranch    Kind = "branch"     // one branch is far slower than the rest
	KindDearer    Kind = "dearer"     // uses more machine time per run
	KindCreep     Kind = "creep"      // grew slowly
	KindQueue     Kind = "queue"      // waits for a machine
	KindCancelled Kind = "cancelled"  // work thrown away
	KindIdle      Kind = "never-runs" // starts and always skips
	KindAllowance Kind = "allowance"  // the account's included time runs out
)

var kindOrder = []Kind{
	KindAllowance, KindBroken, KindFailing, KindSwitchOff, KindOverdue, KindSlower, KindBranch,
	KindDearer, KindCreep, KindQueue, KindCancelled, KindIdle,
}

// Finding is one problem with what it rests on.
type Finding struct {
	Kind     Kind    `json:"kind"`
	Workflow string  `json:"workflow"`
	Summary  string  `json:"summary"`
	Now      float64 `json:"now,omitempty"`
	Before   float64 `json:"before,omitempty"`
	// Example is a run that shows the problem; for a jump, the first slow one.
	Example int64  `json:"example_run,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Next    string `json:"next"`
}

// Metric is one workflow's current numbers. Saved reports form the history.
type Metric struct {
	Workflow       string   `json:"workflow"`
	Runs           int      `json:"runs"`
	LongestJob     float64  `json:"longest_job_minutes"`
	Work           float64  `json:"linux_minutes_per_run"`
	Queue          float64  `json:"queue_minutes"`
	CancelledShare *float64 `json:"cancelled_share"` // nil when the share cannot be estimated
}

// Report is the result of one evaluation.
type Report struct {
	Findings []Finding `json:"findings"`
	Metrics  []Metric  `json:"metrics"`
}

// weight converts a runner minute to Linux minutes, from GitHub's published
// rates for its standard machines.
func weight(os string) float64 {
	switch os {
	case Mac:
		return 10.3
	case Windows:
		return 1.7
	default:
		return 1
	}
}

// Longest is the time the slowest job took, without waiting for a machine.
func (r Run) Longest() float64 { return r.reduce(Job.minutes) }

// Queue is the longest wait for a machine.
func (r Run) Queue() float64 { return r.reduce(Job.queued) }

func (r Run) reduce(f func(Job) float64) float64 {
	longest := 0.0
	for _, j := range r.Jobs {
		longest = max(longest, f(j))
	}
	return longest
}

// Work is the machine time of every job, in Linux minutes.
func (r Run) Work() float64 {
	total := 0.0
	for _, j := range r.Jobs {
		total += j.minutes() * weight(j.OS)
	}
	return total
}

// Evaluate reports what changed for the worse as of in.Now.
// Nonpositive failure counts use the corresponding default.
// BaseAge includes its boundary.
func Evaluate(in Input, cfg Config) Report {
	if cfg.FailingBranches <= 0 {
		cfg.FailingBranches = DefaultConfig().FailingBranches
	}
	if cfg.ScheduledFailStreak <= 0 {
		cfg.ScheduledFailStreak = DefaultConfig().ScheduledFailStreak
	}
	byWorkflow := map[string][]Run{}
	for _, r := range in.Runs {
		if r.Created.After(in.Now) {
			continue
		}
		if r.endedAfter(in.Now) {
			r.Conclusion = "" // nobody knew it yet
		}
		byWorkflow[r.Workflow] = append(byWorkflow[r.Workflow], r)
	}
	var rep Report
	for _, path := range in.Disabled {
		rep.Findings = append(rep.Findings, Finding{
			Kind: KindSwitchOff, Workflow: path,
			Summary: "GitHub switched this workflow off because the repository was quiet",
			Next:    "Decide whether it is still wanted: switch it on again, or delete it.",
		})
	}
	for path, runs := range byWorkflow {
		// Newest first, so every rule can stop at the first run it can't use.
		slices.SortFunc(runs, func(a, b Run) int {
			return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
		})
		done := slices.DeleteFunc(slices.Clone(runs), func(r Run) bool { return r.Conclusion == "" })
		w := workflow{path: path, started: runs, runs: done, in: in, cfg: cfg}
		rep.Findings = append(rep.Findings, w.outcomes()...)
		found, metric, ok := w.times()
		rep.Findings = append(rep.Findings, found...)
		if ok {
			rep.Metrics = append(rep.Metrics, metric)
		}
	}
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)),
			cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.Branch, b.Branch))
	})
	slices.SortFunc(rep.Metrics, func(a, b Metric) int { return cmp.Compare(a.Workflow, b.Workflow) })
	return rep
}

type workflow struct {
	path    string
	started []Run // newest first, with the runs that haven't ended
	runs    []Run // newest first, ended ones only
	in      Input
	cfg     Config
}

func (w workflow) age(r Run) time.Duration { return w.in.Now.Sub(r.Created) }

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	v = slices.Clone(v)
	slices.Sort(v)
	mid := len(v) / 2
	if len(v)%2 == 0 {
		return (v[mid-1] + v[mid]) / 2
	}
	return v[mid]
}

func pick(runs []Run, f func(Run) float64) []float64 {
	out := make([]float64, 0, len(runs))
	for _, r := range runs {
		out = append(out, f(r))
	}
	return out
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	if strings.HasSuffix(one, "ch") {
		return fmt.Sprintf("%d %ses", n, one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}
