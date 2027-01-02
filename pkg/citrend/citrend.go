// Package citrend finds the workflows of a repository that stopped working
// without turning main red.
//
// The other monitors ask whether main is red (tools/ci-escape-analysis) or
// whether one check blocks the open queue (pkg/gatehealth). A workflow that
// GitHub refuses to start, or a schedule that no longer fires, does neither.
//
// Everything here is a pure function of an Input, so any past day can be
// replayed from saved runs.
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
	RecentAge, BaseAge  time.Duration // how far back a run still counts
	FailingBranches     int           // branches a check must fail on
	FailingShare        float64       // share of finished runs that failed
	ScheduledFailStreak int           // scheduled failures in a row
}

// DefaultConfig returns the shipped limits.
func DefaultConfig() Config {
	const day = 24 * time.Hour
	return Config{
		RecentAge: 7 * day, BaseAge: 30 * day,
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
	KindIdle      Kind = "never-runs" // starts and always skips
	KindAllowance Kind = "allowance"  // the account's included time runs out
)

var kindOrder = []Kind{KindAllowance, KindBroken, KindFailing, KindSwitchOff, KindOverdue, KindIdle}

// Finding is one problem with what it rests on.
type Finding struct {
	Kind     Kind    `json:"kind"`
	Workflow string  `json:"workflow"`
	Summary  string  `json:"summary"`
	Now      float64 `json:"now,omitempty"`
	Before   float64 `json:"before,omitempty"`
	Example  int64   `json:"example_run,omitempty"` // a run that shows the problem
	Next     string  `json:"next"`
}

// Report is the result of one evaluation.
type Report struct {
	Findings []Finding `json:"findings"`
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

// Evaluate reports what stopped working as of in.Now.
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
	}
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)),
			cmp.Compare(a.Workflow, b.Workflow))
	})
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

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	if strings.HasSuffix(one, "ch") {
		return fmt.Sprintf("%d %ses", n, one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}
