package citrend

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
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
	} else if share := rep.Metrics[0].CancelledShare; share == nil || *share != 0 {
		t.Error("a workflow without cancellations should report a known zero share")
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

func TestSlowerNamesASlowRunBehindFastOnes(t *testing.T) {
	runs := history(60, func(i int) float64 {
		if i >= 10 && i < 20 {
			return 20
		}
		return 10
	})
	rep := evaluate(runs...)
	wantKinds(t, rep, "slower")
	if f := rep.Findings[0]; f.Example != runs[19].ID || f.Now != 15 || f.Before != 10 {
		t.Errorf("finding = %+v, want the run %d, 15 against 10", f, runs[19].ID)
	}
}

func TestRerunsDoNotCountForSpeed(t *testing.T) {
	runs := history(80, steady(14))
	for i := range 15 { // enough to move the median of the newest twenty
		runs[i] = build(runs[i].ID, time.Duration(i+1)*time.Hour, 30)
	}
	wantKinds(t, evaluate(runs...), "slower")
	for i := range 15 {
		runs[i].Attempt = 2
	}
	wantKinds(t, evaluate(runs...), "")
}

func TestAJumpIsNotAlsoCreep(t *testing.T) {
	runs := history(60, func(i int) float64 {
		if i < 20 {
			return 18
		}
		return 12
	})
	for i := range 20 {
		runs = append(runs, build(int64(i), time.Duration(95+i)*24*time.Hour, 10))
	}
	wantKinds(t, evaluate(runs...), "slower")
	// Without the jump, the same growth since then is creep.
	for i := 20; i < 60; i++ {
		runs[i] = build(runs[i].ID, time.Duration(i+1)*time.Hour, 18)
	}
	wantKinds(t, evaluate(runs...), "creep")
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
	runs := history(8, steady(18))
	for i := range 15 {
		runs = append(runs, build(int64(i), 8*24*time.Hour+time.Duration(i)*time.Hour, 12))
	}
	wantKinds(t, evaluate(runs[1:]...), "")           // seven recent runs
	wantKinds(t, evaluate(runs[:len(runs)-1]...), "") // fourteen baseline runs
	wantKinds(t, evaluate(runs...), "slower")
}

func TestTimesNeedSampleLimits(t *testing.T) {
	cfg := Config{BaseAge: 24 * time.Hour, FailingBranches: 8, ScheduledFailStreak: 3}
	rep := Evaluate(Input{Now: now, Runs: history(3, steady(10))}, cfg)
	wantKinds(t, rep, "")
	if len(rep.Metrics) != 0 {
		t.Errorf("unexpected metrics without timing samples: %+v", rep.Metrics)
	}
}

func TestCreepIncludesTheNinetiethDay(t *testing.T) {
	runs := history(20, steady(18))
	const day90 = 90 * 24 * time.Hour
	for i := range 15 {
		runs = append(runs, build(int64(i), day90+time.Duration(i)*time.Hour, 12))
	}
	wantKinds(t, evaluate(runs...), "creep")
	runs[20] = build(0, day90-time.Second, 12)
	wantKinds(t, evaluate(runs...), "")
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

func TestDearerNamesTheJobThatMoved(t *testing.T) {
	runs := history(60, steady(10))
	for i := range 20 {
		runs[i].Jobs[0].OS = Mac // just as fast there
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "dearer")
	if !strings.Contains(rep.Findings[0].Summary, "most of it is job 0") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestBranchFarSlowerThanTheRest(t *testing.T) {
	runs := history(40, steady(12))
	slow := []Run{build(2001, 40*time.Minute, 25), build(2000, 50*time.Minute, 24)}
	slow[0].Branch, slow[1].Branch = "feat/x", "feat/x"

	wantKinds(t, evaluate(append(runs, slow[0])...), "") // once can be a slow machine
	rep := evaluate(append(runs, slow...)...)
	wantKinds(t, rep, "branch")
	if f := rep.Findings[0]; f.Branch != "feat/x" || f.Now != 24 {
		t.Errorf("finding = %+v", f)
	}
	slow[0].Branch, slow[1].Branch = "main", "main" // of a fork
	wantKinds(t, evaluate(append(runs, slow...)...), "branch")
	slow[0].Event, slow[1].Event = "push", "push"
	wantKinds(t, evaluate(append(runs, slow...)...), "")
}

func TestBranchIsSeenOnABusyWorkflow(t *testing.T) {
	runs := []Run{build(5001, 40*time.Minute, 25)}
	for i := range 80 {
		runs = append(runs, build(int64(4000-i), time.Hour+time.Duration(i)*time.Minute, 10))
	}
	runs = append(runs, build(3000, 3*time.Hour, 25))
	runs[0].Branch, runs[81].Branch = "feat/x", "feat/x"
	wantKinds(t, evaluate(runs...), "branch")
}

func TestBranchNamesTheJobThatAddedMachineTime(t *testing.T) {
	runs := history(40, steady(12))
	for i := range 2 {
		// The longest job stays at 12 minutes. Together the jobs take 33.
		r := build(int64(2000+i), time.Duration(35+10*i)*time.Minute, 12, 11, 10)
		r.Branch, r.Jobs[1].Name = "feat/x", "integration"
		runs = append(runs, r)
	}
	rep := evaluate(runs...)
	if kinds(rep) != "branch" {
		t.Fatalf("expected one branch finding, got %+v", rep.Findings)
	}
	if f := rep.Findings[0]; f.Branch != "feat/x" || f.Now != 33 || f.Before != 12 || !strings.Contains(f.Summary, "integration") {
		t.Errorf("branch should attribute the extra work to integration, got %+v", f)
	}
}

func TestBranchNeedsItsTwoNewestSuccesses(t *testing.T) {
	runs := history(40, steady(10))
	for i := range 3 {
		runs[i] = build(int64(1000-i), time.Duration(i+1)*time.Hour, 20)
		runs[i].Branch = "feat/x"
	}
	wantKinds(t, evaluate(runs...), "branch")
	for _, i := range []int{0, 1} {
		jobs := runs[i].Jobs
		runs[i].Jobs = nil
		wantKinds(t, evaluate(runs...), "")
		runs[i].Jobs = jobs
	}
	for i := range 3 {
		runs[i].Branch = ""
	}
	wantKinds(t, evaluate(runs...), "") // no evidence they share one branch
}

func TestBranchNeedsMeasuredRunsOnOtherBranches(t *testing.T) {
	runs := history(17, steady(10))
	for i := range 2 {
		runs[i].Branch = "feat/x"
		runs[i].Jobs[0].Ended = runs[i].Jobs[0].Started.Add(20 * time.Minute)
	}
	wantKinds(t, evaluate(runs...), "branch")
	runs[2].Jobs = nil
	wantKinds(t, evaluate(runs...), "")
}

func TestBranchIsSeenInAQuietWeek(t *testing.T) {
	runs := []Run{build(5002, time.Hour, 25), build(5001, 2*time.Hour, 25)}
	runs[0].Branch, runs[1].Branch = "feat/x", "feat/x"
	for i := range 40 {
		runs = append(runs, build(int64(4000-i), 8*24*time.Hour+time.Duration(i)*time.Minute, 10))
	}
	wantKinds(t, evaluate(runs...), "branch")
}

// A nightly run does more than a pull request's. More of them is no slowdown.
func TestTriggersAreNotCompared(t *testing.T) {
	runs := history(60, func(i int) float64 {
		if i < 20 {
			return 20
		}
		return 2
	})
	for i := range 20 {
		runs[i].Event = "schedule"
	}
	wantKinds(t, evaluate(runs...), "")
}

func TestMissingJobsDoNotChangeTheUsualTrigger(t *testing.T) {
	runs := history(100, steady(10))
	for i := range runs {
		switch {
		case i < 20:
			runs[i].Jobs[0].Ended = runs[i].Jobs[0].Started.Add(20 * time.Minute)
		case i >= 40:
			runs[i].Event, runs[i].Jobs = "push", nil
		}
	}
	wantKinds(t, evaluate(runs[:40]...), "slower")
	wantKinds(t, evaluate(runs...), "")
}

func TestQueueRequiresObservedWait(t *testing.T) {
	runs := history(20, steady(10))
	for i := range runs {
		r := &runs[i]
		partial := job("no creation time", Linux, r.Created, 15, 1)
		partial.Created = time.Time{}
		r.Jobs = append(r.Jobs, partial)
	}
	wantKinds(t, evaluate(runs...), "")
	for i := range runs {
		r := &runs[i]
		r.Jobs = append(r.Jobs, job("measured", Mac, r.Created, 10, 1))
		if got := r.Queue(); got != 10 {
			t.Fatalf("longest measured wait = %v, want 10", got)
		}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "queue")
	if len(rep.Findings) == 1 && !strings.Contains(rep.Findings[0].Summary, "for measured") {
		t.Errorf("wrong job in queue finding: %v", rep.Findings[0])
	}
}

func TestQueue(t *testing.T) {
	runs := history(60, steady(10))
	for i := range runs {
		wait := 0.0
		if i < 20 {
			wait = 13
		}
		runs[i].Jobs = append(runs[i].Jobs, job("mac", Mac, runs[i].Created, wait, 1))
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "queue") // the jobs take as long as before, so nothing is slower
	if !strings.Contains(rep.Findings[0].Summary, "for mac") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

// The caller may read every success but only a sample of the cancelled runs.
func TestCancelledTimeFromASample(t *testing.T) {
	runs := history(100, steady(10))
	for i := range runs {
		if i%5 < 2 {
			runs[i].Conclusion = "cancelled"
			if i%4 != 0 {
				runs[i].Jobs = nil
			}
		}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "cancelled")
	if got := rep.Findings[0].Now; got < 0.399 || got > 0.401 {
		t.Errorf("share = %v, want 0.4", got)
	}
}

// The caller may also read every failure, and failures can take long.
func TestCancelledTimeCountsEachOutcomeByItself(t *testing.T) {
	runs := history(100, steady(1))
	for i := range runs {
		took := 1.0
		switch i % 10 {
		case 0, 1, 2, 3:
			runs[i].Conclusion, took = "cancelled", 10
		case 4:
			runs[i].Conclusion, took = "failure", 30
		}
		if runs[i].Jobs = nil; i%3 == 0 || runs[i].Conclusion == "failure" {
			runs[i].Jobs = []Job{job("build", Linux, runs[i].Created, 0, took)}
		}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "cancelled")
	if got := rep.Findings[0].Now; got < 0.53 || got > 0.54 { // 400 of 750 minutes
		t.Errorf("share = %v, want 0.533", got)
	}
}

func TestCancelledTimeNeedsBothSides(t *testing.T) {
	// Older successes keep the workflow's other metrics available even
	// when every success among the newest hundred lacks job data.
	for _, tt := range []struct{ missing, want string }{
		{"success", "null"}, {"cancelled", "null"}, {"neither", "0.2"},
	} {
		runs := history(120, steady(10))
		for i := range 100 {
			if i < 20 {
				runs[i].Conclusion = "cancelled"
			}
			if runs[i].Conclusion == tt.missing {
				runs[i].Jobs = nil
			}
		}
		rep := evaluate(runs...)
		wantKinds(t, rep, "")
		if len(rep.Metrics) != 1 {
			t.Fatalf("missing %s timings, expected one workflow metric, got %+v", tt.missing, rep.Metrics)
		}
		if got, err := json.Marshal(rep.Metrics[0].CancelledShare); err != nil || string(got) != tt.want {
			t.Errorf("missing %s timings, cancellation share = %s, want %s (error %v)", tt.missing, got, tt.want, err)
		}
	}
}

func TestCancelledTimeNeedsTwentyMeasuredRuns(t *testing.T) {
	runs := history(20, steady(10))
	for i := range runs {
		if i%2 == 0 {
			runs[i].Conclusion = "cancelled"
		}
	}
	wantKinds(t, evaluate(runs[:19]...), "")
	wantKinds(t, evaluate(runs...), "cancelled")
}

func TestCancelledTime(t *testing.T) {
	runs := history(40, steady(10))
	for i := range runs {
		if i%2 == 0 {
			runs[i].Conclusion = "cancelled"
		}
	}
	wantKinds(t, evaluate(runs...), "cancelled")
	for i := range runs {
		runs[i].Conclusion = "cancelled"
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
		{"a schedule without branch metadata", outcome(3, "failure", "schedule", on("")), "broken"},
		{"a schedule twice", outcome(2, "failure", "schedule", on("main")), ""},
		{"one pull request many times", outcome(30, "failure", "pull_request", on("feat/x")), ""},
		{"many pull requests", outcome(8, "failure", "pull_request", many), "broken"},
		{"a fork's pull request from its main", outcome(30, "failure", "pull_request", on("main")), ""},
		{"many skipped runs since", append(outcome(150, "skipped", "issue_comment", many), outcome(153, "failure", "push", on("main"))[150:]...), "broken"},
		{"a success since", append(outcome(1, "success", "schedule", on("main")), outcome(9, "failure", "schedule", on("main"))[1:]...), ""},
		{"many failures of one pull request since", append(outcome(150, "failure", "pull_request", on("feat/x")), outcome(157, "failure", "pull_request", many)[150:]...), "broken"},
		{"cancelled runs in between", append(outcome(2, "cancelled", "schedule", on("main")), outcome(6, "failure", "schedule", on("main"))[2:]...), "broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantKinds(t, evaluate(tt.runs...), tt.want) })
	}
}

func TestBrokenNeedsEvidenceWithPartialLimits(t *testing.T) {
	for _, verdict := range []string{"success", "neutral", "cancelled", "skipped", "failure"} {
		runs := outcome(1, verdict, "pull_request", on("feature"))
		runs[0].Created = now
		wantKinds(t, Evaluate(Input{Now: now, Runs: runs}, Config{}), "")
	}
	in := Input{Now: now, Runs: outcome(2, "failure", "schedule", on("main"))}
	cfg := Config{BaseAge: 24 * time.Hour, FailingBranches: -1}
	wantKinds(t, Evaluate(in, cfg), "")
	wantKinds(t, Evaluate(Input{Now: now, Runs: outcome(3, "failure", "schedule", on("main"))}, cfg), "broken")
	cfg.ScheduledFailStreak = 2
	wantKinds(t, Evaluate(in, cfg), "broken")

	in.Runs = outcome(2, "failure", "pull_request", many)
	cfg = Config{BaseAge: 24 * time.Hour, ScheduledFailStreak: -1}
	wantKinds(t, Evaluate(in, cfg), "")
	wantKinds(t, Evaluate(Input{Now: now, Runs: outcome(8, "failure", "pull_request", many)}, cfg), "broken")
	cfg.FailingBranches = 2
	wantKinds(t, Evaluate(in, cfg), "broken")
}

func TestBrokenIncludesOnlyFailuresWithinBaseAge(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BaseAge = 4 * time.Hour
	in := Input{Now: now, Runs: outcome(3, "failure", "schedule", on("main"))}
	in.Runs[2].Created = now.Add(-cfg.BaseAge)
	wantKinds(t, Evaluate(in, cfg), "broken")
	in.Runs[2].Created = in.Runs[2].Created.Add(-time.Nanosecond)
	wantKinds(t, Evaluate(in, cfg), "")
}

func TestBrokenRequiresKnownBranches(t *testing.T) {
	pushes := outcome(3, "failure", "push", on(""))
	wantKinds(t, Evaluate(Input{Now: now, Runs: pushes}, DefaultConfig()), "")

	runs := outcome(8, "failure", "push", many)
	runs[0].Branch = ""
	wantKinds(t, evaluate(runs...), "")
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

func TestFailingChoosesTheSameCauseInEitherJobOrder(t *testing.T) {
	timeout := Job{Name: "scan", Conclusion: "timed_out", Ended: now}
	failure := Job{Name: "gate", Conclusion: "failure", Ended: now}
	missingTimeout, missingFailure := timeout, failure
	missingTimeout.Ended, missingFailure.Ended = time.Time{}, time.Time{}
	for _, tc := range []struct {
		name string
		a, b Job
		want string
	}{
		{"known timeout", timeout, missingFailure, "scan"},
		{"known failure", missingTimeout, failure, "gate"},
		{"same end", timeout, failure, "gate"},
		{"both ends unknown", missingTimeout, missingFailure, "gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, jobs := range [][]Job{{tc.a, tc.b}, {tc.b, tc.a}} {
				runs := history(9, steady(1)) // a success after eight affected branches
				for i := 1; i < len(runs); i++ {
					runs[i].Conclusion, runs[i].Jobs = "failure", jobs
				}
				got := evaluate(runs...).Findings
				if len(got) != 1 || got[0].Kind != KindFailing || !strings.HasPrefix(got[0].Summary, tc.want+" ") {
					t.Errorf("with %s listed first, got %+v, want cause %s", jobs[0].Name, got, tc.want)
				}
			}
		})
	}
}

func TestFailingShareIncludesFifteenPercent(t *testing.T) {
	runs := history(60, steady(1))
	for i := 1; i <= 8; i++ {
		runs[i].Conclusion, runs[i].Jobs[0].Conclusion = "failure", "failure"
	}
	wantKinds(t, evaluate(runs...), "") // 8/60, already on eight branches
	runs[9].Branch = runs[1].Branch
	runs[9].Conclusion, runs[9].Jobs[0].Conclusion = "failure", "failure"
	wantKinds(t, evaluate(runs...), "failing") // 9/60, same eight branches
}

func TestFailingNeedsEightNamedBranches(t *testing.T) {
	runs := history(40, steady(1))
	for i := 1; i <= 8; i++ {
		runs[i].Conclusion, runs[i].Jobs[0].Conclusion = "failure", "failure"
	}
	runs[8].Branch = ""
	wantKinds(t, evaluate(runs...), "")
	runs[8].Branch = "eighth"
	wantKinds(t, evaluate(runs...), "failing")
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

func TestFailingSkipsAJobThatFailsOnOneBranch(t *testing.T) {
	runs := history(50, steady(1))
	for i := range runs {
		name := "shared"
		if i%4 == 2 {
			name, runs[i].Branch = "mine", "feat/x"
		}
		if i%4 == 1 || i%4 == 2 {
			runs[i].Conclusion, runs[i].Jobs[0].Name, runs[i].Jobs[0].Conclusion = "failure", name, "failure"
		}
	}
	rep := evaluate(runs...)
	wantKinds(t, rep, "failing")
	if !strings.HasPrefix(rep.Findings[0].Summary, "shared failed first") {
		t.Errorf("summary = %q", rep.Findings[0].Summary)
	}
}

func TestFailingIsNotCrowdedOut(t *testing.T) {
	var runs []Run // a hundred reviews on top of forty pull request runs
	for i := range 140 {
		r := build(int64(1000-i), time.Duration(i+1)*time.Hour, 1)
		if i < 100 {
			r.Event = "pull_request_review"
		} else if i%4 == 0 {
			r.Conclusion, r.Jobs[0].Conclusion = "failure", "failure"
		}
		runs = append(runs, r)
	}
	wantKinds(t, evaluate(runs...), "failing")
}

func TestFailingIncludesTheSeventhDay(t *testing.T) {
	runs := history(20, steady(1))
	for i := 1; i <= 8; i++ {
		runs[i].Conclusion, runs[i].Jobs[0].Conclusion = "failure", "failure"
	}
	// The eighth branch decides. Its failure is the oldest run.
	runs[8].Created = now.Add(-DefaultConfig().RecentAge)
	wantKinds(t, evaluate(runs...), "failing")
	runs[8].Created = runs[8].Created.Add(-time.Nanosecond)
	wantKinds(t, evaluate(runs...), "")
}

// failFirst makes the named job fail in every second run, from the given one on.
func failFirst(runs []Run, from int, name string) {
	for i := from; i < len(runs); i += 2 {
		runs[i].Conclusion = "failure"
		runs[i].Jobs[0].Name, runs[i].Jobs[0].Conclusion = name, "failure"
	}
}

func TestFailingReportsEachJobOnce(t *testing.T) {
	for _, tc := range []struct {
		name       string
		push, pull [2]string // the jobs that take turns failing
		want       []string
	}{
		{"one on each trigger", [2]string{"test", "test"}, [2]string{"lint", "lint"}, []string{"lint failed first in 20", "test failed first in 20"}},
		{"the same on both", [2]string{"test", "test"}, [2]string{"test", "test"}, []string{"test failed first in 20"}},
		{"two on one trigger", [2]string{"b", "a"}, [2]string{"", ""}, []string{"a failed first in 10", "b failed first in 10"}},
		{"one of two on both", [2]string{"b", "a"}, [2]string{"a", "a"}, []string{"a failed first in 20", "b failed first in 10"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs []Run
			for event, jobs := range map[string][2]string{"push": tc.push, "pull_request": tc.pull} {
				list := history(40, steady(1))
				for i := range list {
					list[i].Event = event
					if name := jobs[i/2%2]; i%2 == 1 && name != "" {
						list[i].Conclusion = "failure"
						list[i].Jobs[0].Name, list[i].Jobs[0].Conclusion = name, "failure"
					}
				}
				runs = append(runs, list...)
			}
			var got []string
			for _, f := range evaluate(runs...).Findings {
				summary, _, _ := strings.Cut(f.Summary, " of its last 40")
				got = append(got, summary)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("findings = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFailingLooksAtTheNewestHundredOfATrigger(t *testing.T) {
	runs := history(160, steady(1))
	failFirst(runs, 100, "test") // 30 of 160, but none of the newest hundred
	wantKinds(t, evaluate(runs...), "")
	failFirst(runs[:100], 70, "test") // 15 of the newest hundred
	wantKinds(t, evaluate(runs...), "failing")
}

func TestBrokenHidesFailing(t *testing.T) {
	runs := history(20, steady(1))
	failFirst(runs, 0, "test")
	failFirst(runs, 1, "test")
	wantKinds(t, evaluate(runs...), "broken")
	runs[0].Conclusion, runs[0].Jobs[0].Conclusion = "success", "success"
	wantKinds(t, evaluate(runs...), "failing")
}

func TestFailingCountsAJobInAPassingRun(t *testing.T) {
	runs := history(20, steady(1))
	for i := range 8 {
		runs[i].Jobs[0].Conclusion = "failure" // the workflow lets it fail
	}
	wantKinds(t, evaluate(runs...), "failing")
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

func TestScheduleDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hours [3]int
		want  string
	}{
		{"exactly at deadline", [3]int{72, 96, 120}, ""},
		{"past deadline", [3]int{73, 97, 121}, "overdue"},
		{"12 and 36 hour gaps at deadline", [3]int{72, 84, 120}, ""},
		{"12 and 36 hour gaps past deadline", [3]int{73, 85, 121}, "overdue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := outcome(3, "success", "schedule", on("main"))
			for i, hours := range tc.hours {
				runs[i].Created = now.Add(-time.Duration(hours) * time.Hour)
			}
			wantKinds(t, evaluate(runs...), tc.want)
		})
	}
}

func TestOverdue(t *testing.T) {
	var runs []Run
	for i := range 5 {
		r := build(int64(i), time.Duration(80+24*i)*time.Hour, 1)
		r.Event = "schedule"
		runs = append(runs, r)
	}
	wantKinds(t, evaluate(runs...), "overdue")
	running := runs[0]
	running.ID, running.Created, running.Conclusion = 9, now.Add(-time.Minute), ""
	wantKinds(t, evaluate(append(runs, running)...), "")
	runs[0].Created = now.Add(-40 * time.Hour) // GitHub starts schedules late
	wantKinds(t, evaluate(runs...), "")
}

func TestOverdueNeedsThreeStarts(t *testing.T) {
	runs := outcome(3, "success", "schedule", on("main"))
	for i := range runs {
		runs[i].Created = now.Add(-time.Duration(200+24*i) * time.Hour)
	}
	wantKinds(t, evaluate(runs[:2]...), "") // one gap shows no usual gap
	wantKinds(t, evaluate(runs...), "overdue")
}

// GitHub gives the outcome that a run reached later, and only its jobs show
// that it was still going at the moment being judged.
func TestARunThatEndedLaterHadStarted(t *testing.T) {
	later := build(9999, time.Minute, 30)
	later.Event = "schedule"

	fired := outcome(5, "success", "schedule", on("main"))
	for i := range fired {
		fired[i].Created = now.Add(-time.Duration(80+24*i) * time.Hour)
	}
	wantKinds(t, evaluate(fired...), "overdue")
	wantKinds(t, evaluate(append(fired, later)...), "")

	skips := outcome(100, "skipped", "issue_comment", many)
	wantKinds(t, evaluate(skips...), "never-runs")
	wantKinds(t, evaluate(append(skips, later)...), "")
}

func TestOverdueUsesTheNewestTenStarts(t *testing.T) {
	runs := outcome(30, "success", "schedule", on("main"))
	for i := range runs {
		hours := 80 + 24*i
		if i >= 10 { // it used to run weekly, when 80 hours was no silence
			hours += 144 * (i - 9)
		}
		runs[i].Created = now.Add(-time.Duration(hours) * time.Hour)
	}
	wantKinds(t, evaluate(runs...), "overdue")
	wantKinds(t, evaluate(runs[9:]...), "")
}

func TestNeverRuns(t *testing.T) {
	skips := outcome(100, "skipped", "issue_comment", many)
	wantKinds(t, evaluate(skips...), "never-runs")
	ran := build(1, 20*24*time.Hour, 1)
	wantKinds(t, evaluate(append(skips, ran)...), "")
	ran.Created, ran.Conclusion = now.Add(-time.Minute), ""
	wantKinds(t, evaluate(append(skips, ran)...), "")
}

func TestSkipsDoNotHideAnOverdueSchedule(t *testing.T) {
	runs := outcome(50, "skipped", "issue_comment", many)
	for i := range 3 {
		r := build(int64(i), time.Duration(31+i)*24*time.Hour, 1)
		r.Event, r.Branch = "schedule", "main"
		runs = append(runs, r)
	}
	wantKinds(t, evaluate(runs...), "overdue,never-runs")
}

func TestNeverRunsNeedsFiftySkipsWithinBaseAge(t *testing.T) {
	skips := outcome(50, "skipped", "issue_comment", many)
	wantKinds(t, evaluate(skips[:49]...), "")
	skips[49].Created = now.Add(-DefaultConfig().BaseAge)
	wantKinds(t, evaluate(skips...), "never-runs")
	skips[49].Created = skips[49].Created.Add(-time.Nanosecond)
	wantKinds(t, evaluate(skips...), "")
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

func TestARunStillGoingAtThatMomentHasNoOutcome(t *testing.T) {
	runs := outcome(3, "failure", "schedule", on("main"))
	runs[0].Jobs = []Job{job("test", Linux, runs[0].Created, 0, 90)}
	wantKinds(t, evaluate(runs...), "")
	runs[0].Jobs = []Job{job("test", Linux, runs[0].Created, 0, 30)}
	wantKinds(t, evaluate(runs...), "broken")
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
		{"equal usage", []Usage{{Repo: "b", Minutes: 1500}, {Repo: "a", Minutes: 1500}}, 28, "a 50%, b 50%"},
		{"equal usage reversed", []Usage{{Repo: "a", Minutes: 1500}, {Repo: "b", Minutes: 1500}}, 28, "a 50%, b 50%"},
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

func TestAllowanceProjectsTheMonthlyPaceAfterAQuietDay(t *testing.T) {
	// Ten days into a thirty-day month, 120 minutes a day outpaces the last 24 hours.
	at := time.Date(2026, time.June, 11, 0, 0, 0, 0, time.UTC)
	f, ok := Allowance([]Usage{{Repo: "a", Minutes: 1200, LastDay: 24}}, at, 3000)
	if !ok || f.Kind != KindAllowance || f.Now != 3600 || f.Before != 3000 {
		t.Errorf("Allowance() = %+v, %t, want a 3600-minute forecast against 3000 included", f, ok)
	}
}

func TestAllowanceLimits(t *testing.T) {
	const included = 3000
	for _, tc := range []struct {
		name     string
		at       time.Time
		used     float64
		forecast float64 // zero for no finding
	}{
		// Half an hour counts as a whole one, or the pace would be twice as high.
		{"first hour", time.Date(2026, time.June, 1, 0, 30, 0, 0, time.UTC), 1000, 1000 + 1000*719.5},
		{"exactly a third", time.Date(2026, time.June, 6, 0, 0, 0, 0, time.UTC), 1000, 6000},
		{"less than a third", time.Date(2026, time.June, 6, 0, 0, 0, 0, time.UTC), 999, 0},
		{"exactly enough", time.Date(2026, time.June, 16, 0, 0, 0, 0, time.UTC), 1500, 0},
		{"just too much", time.Date(2026, time.June, 16, 0, 0, 0, 0, time.UTC), 1501, 3002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := Allowance([]Usage{{Repo: "a", Minutes: tc.used}}, tc.at, included)
			if ok != (tc.forecast > 0) || math.Abs(f.Now-tc.forecast) > 0.01 {
				t.Errorf("forecast %v, %t, want %v", f.Now, ok, tc.forecast)
			}
		})
	}
}

func TestBilledRequiresBothJobTimes(t *testing.T) {
	r := build(1, time.Hour, 1.2)
	r.Jobs = append(r.Jobs,
		Job{OS: Linux, Conclusion: "cancelled", Ended: now},
		Job{OS: Mac, Started: r.Created},
	)
	if got := r.Billed(); got != 2 {
		t.Errorf("Billed() = %v, want 2 for the completed job alone", got)
	}
}

func TestBilledRoundsEachJobUp(t *testing.T) {
	r := build(1, time.Hour, 0.1, 1.2)
	r.Jobs = append(r.Jobs, job("mac", Mac, r.Created, 0, 0.5))
	r.Jobs = append(r.Jobs, job("windows", Windows, r.Created, 0, 0.5))
	r.Jobs = append(r.Jobs, job("own", SelfHosted, r.Created, 0, 60)) // free
	if got := r.Billed(); got != 1+2+10.3+1.7 {
		t.Errorf("Billed() = %v, want 15", got)
	}
}
