package benchmarks

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStandingsRankByRoleThenRateThenCost(t *testing.T) {
	attempts := func(solved, failed int, cost float64) []TaskResult {
		var tasks []TaskResult
		for i := range solved + failed {
			tasks = append(tasks, TaskResult{TaskID: "job", Role: "implementer", Solved: i < solved, CostUSD: cost})
		}
		return tasks
	}
	broken := TaskResult{TaskID: "job", Role: "implementer", Error: "rate limited", CostUSD: 1}
	got := Standings([]*Results{
		{Model: "never", Tasks: attempts(0, 2, 0.1)},
		{Model: "dear", Tasks: attempts(2, 1, 3)},
		{Model: "cheap", Tasks: append(attempts(1, 0, 1), broken)},
		{Model: "cheap", Tasks: attempts(1, 1, 1)}, // a second run of the same combination
		{Model: "cheap", Effort: "low", Tasks: []TaskResult{{TaskID: "review", Role: "a reviewer", Solved: true}}},
	})
	var order []string
	for _, s := range got {
		order = append(order, strings.TrimSpace(s.Model+" "+s.Effort))
	}
	if want := []string{"cheap low", "cheap", "dear", "never"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	cheap := got[1]
	if cheap.Solved != 2 || cheap.Graded != 3 || cheap.Errored != 1 || cheap.Tasks != 1 {
		t.Errorf("cheap = %+v, want 2 of 3 graded attempts solved and 1 error", cheap)
	}
	if cheap.CostPerSolve == nil || *cheap.CostPerSolve != 2 {
		t.Errorf("cost per solve = %v, want 2: a broken attempt is paid for too", cheap.CostPerSolve)
	}
	if got[3].CostPerSolve != nil {
		t.Errorf("cost per solve = %v with nothing solved, want none", *got[3].CostPerSolve)
	}
}

func TestSamplesGoRoundTheListAndSurviveAnInterruption(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempts := 0
	executor := FuncExecutor(func(context.Context, TaskSpec, Mode, string) (TaskResult, error) {
		if attempts++; attempts == 3 {
			cancel()
			return TaskResult{}, errors.New("stopped by hand")
		}
		return TaskResult{Solved: true}, nil
	})
	cfg := RunConfig{Mode: ModeRaw, Model: "a/b", Harness: "tool", Effort: "low", Samples: 2, ResultsDir: t.TempDir()}
	results, err := NewOwnJobs(fakeLoader{tasks: []TaskSpec{{ID: "one", Role: "r"}, {ID: "two"}}}, executor).Run(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(cfg.ResultsDir, "*.json"))
	if err != nil || len(files) != 1 || !strings.HasSuffix(files[0], "-tool-a_b-low.json") {
		t.Fatalf("files = %v, %v; want one named after the combination", files, err)
	}
	kept, err := ReadResults(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Results{results, kept} {
		var order []string
		for _, task := range r.Tasks {
			order = append(order, task.TaskID)
		}
		if !slices.Equal(order, []string{"one", "two", "one"}) || r.Tasks[2].Sample != 2 || r.Tasks[0].Role != "r" {
			t.Errorf("tasks = %+v, want one, two and then one again as sample 2", r.Tasks)
		}
	}
}

func TestRunsNeverOverwriteEachOther(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		suite := NewOwnJobs(fakeLoader{tasks: []TaskSpec{{ID: "job"}}}, StubExecutor{})
		if _, err := suite.Run(t.Context(), RunConfig{Mode: ModeRaw, Model: "m", Harness: "tool", ResultsDir: dir}); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Errorf("two runs left %v, %v; want two files", files, err)
	}
}

func TestResultsAreReplacedWhole(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteResults(&Results{RunID: "run", Model: "first"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	earlier := filepath.Join(t.TempDir(), "earlier.json") // a second name for the file written first
	if err := os.Link(path, earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteResults(&Results{RunID: "run", Model: "second"}, dir); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{earlier: "first", path: "second"} {
		if got, err := ReadResults(file); err != nil || got.Model != want {
			t.Errorf("%s holds %+v, %v; want the %s results untouched", filepath.Base(file), got, err, want)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("left %v, %v; want only the results", files, err)
	}
}

// A comparison takes a majority over every attempt. A ranking rates the model,
// so it leaves out attempts that broke down before they got a verdict.
func TestBrokenAttemptsInComparisonsAndRankings(t *testing.T) {
	broken := TaskResult{TaskID: "job", Solved: true, Error: "the grader stopped"}
	run := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "job", Solved: true}, broken, broken}}
	if summary := ComputeSummary(run.Tasks); summary.Solved != 1 || summary.Errored != 2 {
		t.Errorf("summary = %+v, want 1 solved and 2 errored", summary)
	}
	solved := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "job", Solved: true}}}
	if delta, err := ComputeDelta(solved, run); err != nil || len(delta.Regressions) != 1 {
		t.Errorf("delta = %+v, %v; want a regression, since 1 of 3 attempts solved the task", delta, err)
	}
	if standing := Standings([]*Results{run})[0]; standing.SolveRate != 1 || standing.Graded != 1 || standing.Errored != 2 {
		t.Errorf("standing = %+v, want every graded attempt solved and 2 errors apart", standing)
	}
}

// An attempt that spent an unknown amount can't be held against a budget, and
// must not make its model look cheap.
func TestUnknownCostStopsTheRunAndIsNoBargain(t *testing.T) {
	attempts := 0
	executor := FuncExecutor(func(context.Context, TaskSpec, Mode, string) (TaskResult, error) {
		attempts++
		return TaskResult{Solved: true, CostUnknown: true}, nil
	})
	suite := NewOwnJobs(fakeLoader{tasks: []TaskSpec{{ID: "one"}, {ID: "two"}}}, executor)
	run := func(budget float64) *Results {
		t.Helper()
		results, err := suite.Run(t.Context(), RunConfig{Mode: ModeRaw, Model: "unknown", BudgetUSD: budget})
		if err != nil {
			t.Fatal(err)
		}
		return results
	}
	if run(0); attempts != 2 {
		t.Errorf("%d attempts without a budget, want both tasks tried", attempts)
	}
	attempts = 0
	results := run(100)
	if attempts != 1 || results.Tasks[1].Error == "" || results.Tasks[1].CostUnknown {
		t.Errorf("%d attempts and %+v; want one, and the second task not started", attempts, results.Tasks)
	}
	path, err := WriteResults(results, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kept, err := ReadResults(path)
	if err != nil || kept.Summary != results.Summary || kept.Summary.CostUnknown != 1 || !math.IsInf(kept.Summary.CostPerSolved, 1) {
		t.Errorf("summary = %+v, %v; want one unknown cost and none per solved task", kept.Summary, err)
	}
	stale := *results
	stale.RunID, stale.Summary = "stale", Summary{Total: 1, Solved: 1, TotalCostUSD: 0.25, CostPerSolved: 0.25}
	alone := Results{Suite: SuiteOwnJobs, RunID: "alone", Summary: stale.Summary}
	for want, written := range map[Summary]*Results{results.Summary: &stale, alone.Summary: &alone} {
		path, err := WriteResults(written, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if read, err := ReadResults(path); err != nil || read.Summary != want {
			t.Errorf("%s: summary = %+v, %v; want %+v", written.RunID, read.Summary, err, want)
		}
	}
	dear := &Results{Suite: SuiteOwnJobs, Mode: ModeRaw, Model: "dear", Tasks: []TaskResult{{TaskID: "one", Solved: true, CostUSD: 50}}}
	dear.Summary = ComputeSummary(dear.Tasks)
	standings := Standings([]*Results{results, dear})
	if standings[0].Model != "dear" || standings[1].CostPerSolve != nil || standings[1].CostUnknown != 1 {
		t.Errorf("standings = %+v; want the known cost ahead of the unknown one", standings)
	}
	unsummed := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "one", Solved: true, CostUSD: 0.25, CostUnknown: true}}}
	if delta, err := ComputeDelta(dear, unsummed); err != nil || !delta.CostUnknown || delta.CostUSDDelta != 0 || delta.IsRegression || delta.SolveRateDelta != 0 {
		t.Errorf("delta without a summary = %+v, %v; want it worked out from the tasks", delta, err)
	}
	if delta, err := ComputeDelta(&alone, dear); err != nil || delta.CostUSDDelta != 49.75 {
		t.Errorf("delta against a summary alone = %+v, %v; want $49.75", delta, err)
	}
	if delta, err := ComputeDelta(dear, results); err != nil || !delta.CostUnknown || delta.CostUSDDelta != 0 || delta.CostPerSolvedDelta != 0 {
		t.Errorf("delta = %+v, %v; want no savings claimed", delta, err)
	}
}

func TestDeltaCountsATaskAsSolvedByMajority(t *testing.T) {
	run := func(solved ...bool) *Results {
		r := &Results{Suite: SuiteOwnJobs}
		for _, s := range solved {
			r.Tasks = append(r.Tasks, TaskResult{TaskID: "job", Solved: s})
		}
		return r
	}
	for name, tt := range map[string]struct {
		test      *Results
		regressed bool
	}{
		"two of three": {run(true, false, true), false},
		"one of two":   {run(true, false), true},
	} {
		delta, err := ComputeDelta(run(true), tt.test)
		if err != nil {
			t.Fatal(err)
		}
		if (len(delta.Regressions) == 1) != tt.regressed {
			t.Errorf("%s: regressions = %v, want one: %v", name, delta.Regressions, tt.regressed)
		}
	}
}
