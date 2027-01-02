package citrend

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

// build is one successful run, started ago.
func build(id int64, ago time.Duration) Run {
	return Run{
		ID: id, Workflow: "ci.yml", Event: "pull_request", Branch: fmt.Sprintf("b%d", id),
		Created: now.Add(-ago), Conclusion: "success", Attempt: 1,
	}
}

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

// outcome is n finished runs an hour apart with the given event and branches.
func outcome(n int, conclusion, event string, branch func(i int) string) []Run {
	runs := make([]Run, 0, n)
	for i := range n {
		r := build(int64(1000-i), time.Duration(i+1)*time.Hour)
		r.Conclusion, r.Event, r.Branch = conclusion, event, branch(i)
		runs = append(runs, r)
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

func TestDisabled(t *testing.T) {
	rep := Evaluate(Input{Now: now, Disabled: []string{"nightly.yml"}}, DefaultConfig())
	wantKinds(t, rep, "off")
}

func TestRunsAfterNowAreIgnored(t *testing.T) {
	runs := outcome(5, "success", "schedule", on("main"))
	for i := range 5 {
		r := build(int64(5000+i), -time.Duration(i+1)*time.Hour)
		r.Conclusion, r.Event, r.Branch = "failure", "schedule", "main"
		runs = append(runs, r)
	}
	wantKinds(t, evaluate(runs...), "")
}

func TestARunStillGoingAtThatMomentHasNoOutcome(t *testing.T) {
	runs := outcome(3, "failure", "schedule", on("main"))
	runs[0].Jobs = []Job{{Ended: now.Add(10 * time.Minute)}}
	wantKinds(t, evaluate(runs...), "")
	runs[0].Jobs = []Job{{Ended: now.Add(-10 * time.Minute)}}
	wantKinds(t, evaluate(runs...), "broken")
}
