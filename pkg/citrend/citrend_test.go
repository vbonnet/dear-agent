package citrend

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

// build is one successful run, started ago, whose jobs take the given minutes.
func build(id int64, ago time.Duration, minutes ...float64) Run {
	r := Run{
		ID: id, Workflow: "ci.yml", Event: "pull_request", Branch: fmt.Sprintf("b%d", id),
		Created: now.Add(-ago), Conclusion: "success", Attempt: 1,
	}
	for i, m := range minutes {
		r.Jobs = append(r.Jobs, job(fmt.Sprintf("job %d", i), Linux, r.Created, 0, m))
	}
	return r
}

func job(name, os string, created time.Time, wait, minutes float64) Job {
	started := created.Add(time.Duration(wait * float64(time.Minute)))
	return Job{Name: name, OS: os, Created: created, Started: started, Conclusion: "success",
		Ended: started.Add(time.Duration(minutes * float64(time.Minute)))}
}

// history is n runs an hour apart, newest first, each taking minutes(i).
func history(n int, minutes func(i int) float64) []Run {
	runs := make([]Run, 0, n)
	for i := range n {
		runs = append(runs, build(int64(1000-i), time.Duration(i+1)*time.Hour, minutes(i)))
	}
	return runs
}

func steady(m float64) func(int) float64 { return func(int) float64 { return m } }

func evaluate(runs ...Run) Report {
	return Evaluate(Input{Repo: "o/r", Default: "main", Now: now, Runs: runs}, DefaultConfig())
}

func kinds(r Report) string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, string(f.Kind))
	}
	return strings.Join(out, ",")
}

func wantKinds(t *testing.T, r Report, want string) {
	t.Helper()
	if got := kinds(r); got != want {
		t.Errorf("findings = %q, want %q\n%+v", got, want, r.Findings)
	}
}

func TestSteadyRunsAreHealthy(t *testing.T) {
	rep := evaluate(history(60, func(i int) float64 { return 20 + float64(i%5) })...)
	wantKinds(t, rep, "")
	if len(rep.Metrics) != 1 || rep.Metrics[0].LongestJob != 22 {
		t.Errorf("metrics = %+v", rep.Metrics)
	}
}

func TestSlowerNamesTheFirstSlowRun(t *testing.T) {
	runs := history(60, func(i int) float64 {
		if i < 20 {
			return 18
		}
		return 14
	})
	rep := evaluate(runs...)
	wantKinds(t, rep, "slower")
	if f := rep.Findings[0]; f.Example != runs[19].ID || f.Now != 18 || f.Before != 14 {
		t.Errorf("finding = %+v, want the run %d, 18 against 14", f, runs[19].ID)
	}
}

func TestSmallJumpsAreIgnored(t *testing.T) {
	// Twice as slow, but only two minutes more.
	wantKinds(t, evaluate(history(60, func(i int) float64 {
		if i < 20 {
			return 4
		}
		return 2
	})...), "")
}

func TestTooFewRunsAreNotEvidence(t *testing.T) {
	wantKinds(t, evaluate(history(7, steady(90))...), "")
}

func TestCreep(t *testing.T) {
	runs := history(60, steady(22))
	for i := range 20 {
		runs = append(runs, build(int64(i), time.Duration(95+i)*24*time.Hour, 13))
	}
	wantKinds(t, evaluate(runs...), "creep")
}

func TestDearerCountsMacTime(t *testing.T) {
	runs := history(60, steady(10))
	for i := range 20 {
		runs[i].Jobs = append(runs[i].Jobs, job("mac", Mac, runs[i].Created, 0, 5))
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "dearer")
	if !strings.Contains(rep.Findings[0].Summary, "most of it is mac") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestBranchFarSlowerThanTheRest(t *testing.T) {
	runs := history(40, steady(12))
	slow := []Run{build(2001, 10*time.Minute, 25), build(2000, 20*time.Minute, 24)}
	slow[0].Branch, slow[1].Branch = "feat/x", "feat/x"

	wantKinds(t, evaluate(append(runs, slow[0])...), "") // once can be a slow machine
	rep := evaluate(append(runs, slow...)...)
	wantKinds(t, rep, "branch")
	if f := rep.Findings[0]; f.Branch != "feat/x" || f.Now != 24 {
		t.Errorf("finding = %+v", f)
	}
}

func TestQueue(t *testing.T) {
	runs := history(20, steady(10))
	for i := range runs {
		runs[i].Jobs = append(runs[i].Jobs, job("mac", Mac, runs[i].Created, 13, 1))
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "queue")
	if !strings.Contains(rep.Findings[0].Summary, "for mac") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestCancelledTime(t *testing.T) {
	runs := history(40, steady(10))
	for i := range runs {
		if i%2 == 0 {
			runs[i].Conclusion = "cancelled"
		}
	}
	wantKinds(t, evaluate(runs...), "cancelled")
}

// outcome is n finished runs an hour apart with the given event and branches.
func outcome(n int, conclusion, event string, branch func(i int) string) []Run {
	runs := history(n, steady(1))
	for i := range runs {
		runs[i].Conclusion, runs[i].Event, runs[i].Branch, runs[i].Jobs = conclusion, event, branch(i), nil
	}
	return runs
}

func on(name string) func(int) string { return func(int) string { return name } }
func many(i int) string               { return fmt.Sprintf("b%d", i) }

func TestBroken(t *testing.T) {
	tests := []struct {
		name string
		runs []Run
		want string
	}{
		{"a schedule three times", outcome(3, "failure", "schedule", on("main")), "broken"},
		{"a schedule twice", outcome(2, "failure", "schedule", on("main")), ""},
		{"one pull request many times", outcome(30, "failure", "pull_request", on("feat/x")), ""},
		{"many pull requests", outcome(8, "failure", "pull_request", many), "broken"},
		{"a success since", append(outcome(1, "success", "schedule", on("main")), outcome(9, "failure", "schedule", on("main"))[1:]...), ""},
		{"cancelled runs in between", append(outcome(2, "cancelled", "schedule", on("main")), outcome(6, "failure", "schedule", on("main"))[2:]...), "broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantKinds(t, evaluate(tt.runs...), tt.want) })
	}
}

func TestBrokenSaysWhyNoJobRan(t *testing.T) {
	refused := evaluate(outcome(8, "startup_failure", "pull_request_target", many)...)
	wantKinds(t, refused, "broken")
	if !strings.Contains(refused.Findings[0].Summary, "refused to start") {
		t.Errorf("summary = %q", refused.Findings[0].Summary)
	}
	runs := outcome(8, "failure", "pull_request", many)
	runs[0].Jobs = []Job{}
	noMachine := evaluate(runs...)
	wantKinds(t, noMachine, "broken")
	if !strings.Contains(noMachine.Findings[0].Summary, "never got a machine") {
		t.Errorf("summary = %q", noMachine.Findings[0].Summary)
	}
}

func TestFailingCountsTheJobThatFailedFirst(t *testing.T) {
	runs := history(40, steady(1))
	for i := range runs {
		if i%4 != 1 {
			continue
		}
		at := runs[i].Created
		runs[i].Conclusion = "failure"
		scan, gate := job("scan", Linux, at, 0, 1), job("gate", Linux, at, 5, 1)
		scan.Conclusion, gate.Conclusion = "failure", "failure"
		runs[i].Jobs = []Job{gate, scan}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "failing")
	if !strings.HasPrefix(rep.Findings[0].Summary, "scan failed first in 10 of its last 40") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestFailingIsNotHiddenByAnotherTrigger(t *testing.T) {
	runs := history(100, steady(1)) // most runs are reviews, which only pass
	for i := range runs {
		runs[i].Event = "pull_request_review"
		if i%5 == 0 {
			runs[i].Event = "pull_request"
		}
		if i%10 == 0 {
			runs[i].Conclusion = "failure"
			runs[i].Jobs[0].Conclusion = "failure"
		}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "failing")
	if !strings.Contains(rep.Findings[0].Summary, "in 10 of its last 20") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestManySeparateFailuresAreNormal(t *testing.T) {
	runs := history(40, steady(1))
	for i := range runs {
		if i%4 == 1 {
			runs[i].Conclusion = "failure"
			j := job(fmt.Sprintf("test %d", i%3), Linux, runs[i].Created, 0, 1)
			j.Conclusion = "failure"
			runs[i].Jobs = []Job{j}
		}
	}
	wantKinds(t, evaluate(runs...), "")
}

func TestOverdue(t *testing.T) {
	var runs []Run
	for i := range 5 {
		r := build(int64(i), time.Duration(80+24*i)*time.Hour, 1)
		r.Event = "schedule"
		runs = append(runs, r)
	}
	wantKinds(t, evaluate(runs...), "overdue")
	runs[0].Created = now.Add(-40 * time.Hour) // GitHub starts schedules late
	wantKinds(t, evaluate(runs...), "")
}

func TestNeverRuns(t *testing.T) {
	skips := outcome(100, "skipped", "issue_comment", many)
	wantKinds(t, evaluate(skips...), "never-runs")
	ran := build(1, 20*24*time.Hour, 1)
	wantKinds(t, evaluate(append(skips, ran)...), "")
}

func TestDisabled(t *testing.T) {
	rep := Evaluate(Input{Now: now, Disabled: []string{"nightly.yml"}}, DefaultConfig())
	wantKinds(t, rep, "off")
}

func TestRunsAfterNowAreIgnored(t *testing.T) {
	runs := history(60, steady(14))
	for i := range 20 {
		runs = append(runs, build(int64(5000+i), -time.Duration(i+1)*time.Hour, 60))
	}
	wantKinds(t, evaluate(runs...), "")
}

func TestAllowance(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 12, day, 23, 0, 0, 0, time.UTC) }
	tests := []struct {
		name string
		used []Usage
		day  int
		want string // part of the summary; empty for no finding
	}{
		{"on pace", []Usage{{Repo: "a", Minutes: 1500, LastDay: 60}}, 20, ""},
		{"too early to say", []Usage{{Repo: "a", Minutes: 600, LastDay: 600}}, 2, ""},
		{"a burst after a quiet month", []Usage{{Repo: "a", Minutes: 400, LastDay: 250}, {Repo: "b", Minutes: 800, LastDay: 350}}, 26, "around December 29"},
		{"used up", []Usage{{Repo: "a", Minutes: 2950}}, 28, "is used up"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, ok := Allowance(tt.used, at(tt.day), 3000)
			if ok != (tt.want != "") || !strings.Contains(f.Summary, tt.want) {
				t.Errorf("got %v %q, want %q", ok, f.Summary, tt.want)
			}
		})
	}
	if _, ok := Allowance([]Usage{{Minutes: 9000}}, at(9), 0); ok {
		t.Error("no allowance given, want no finding")
	}
}

func TestBilledRoundsEachJobUp(t *testing.T) {
	r := build(1, time.Hour, 0.1, 1.2)
	r.Jobs = append(r.Jobs, job("mac", Mac, r.Created, 0, 0.5))
	if got := r.Billed(); got != 1+2+10.3 {
		t.Errorf("Billed() = %v, want 13.3", got)
	}
}
