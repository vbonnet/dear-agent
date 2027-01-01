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

// An attempt costs money, so a run stops when it can't keep the results. It
// finds that out before the first attempt where it can, and what it did finish
// it still returns.
func TestRunThatCannotKeepItsResultsStops(t *testing.T) {
	for name, breaksAt := range map[string]int{"from the start": 0, "after one attempt": 1, "after two attempts": 2} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "results")
			breakIt := func() {
				if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if breaksAt == 0 {
				breakIt()
			}
			attempts := 0
			executor := FuncExecutor(func(context.Context, TaskSpec, Mode, string) (TaskResult, error) {
				if attempts++; attempts == breaksAt {
					breakIt()
				}
				return TaskResult{Solved: true, CostUSD: 0.5}, nil
			})
			results, err := NewOwnJobs(fakeLoader{tasks: []TaskSpec{{ID: "one"}, {ID: "two"}, {ID: "three"}}}, executor).
				Run(t.Context(), RunConfig{Mode: ModeRaw, Model: "m", ResultsDir: dir})
			if err == nil || results == nil {
				t.Fatalf("results = %v, error = %v; want both", results, err)
			}
			if attempts != breaksAt || len(results.Tasks) != breaksAt || results.Summary.TotalCostUSD != 0.5*float64(breaksAt) {
				t.Errorf("%d attempts, results %+v; want %d", attempts, results, breaksAt)
			}
		})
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

// A run that stops at its budget has rows for what it never tried. They are no
// attempts, so they must not count against the model or outvote its solves.
func TestTasksNeverStartedAreNoAttempts(t *testing.T) {
	earlier := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "one", Solved: true, CostUSD: 1}, {TaskID: "two", Solved: true, CostUSD: 1}}}
	for name, bill := range map[string]TaskResult{
		"the cap is reached":  {Solved: true, CostUSD: 1},
		"the cost is unknown": {Solved: true, CostUSD: 0.25, CostUnknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			executor := FuncExecutor(func(context.Context, TaskSpec, Mode, string) (TaskResult, error) { return bill, nil })
			suite := NewOwnJobs(fakeLoader{tasks: []TaskSpec{{ID: "one", Role: "implementer"}, {ID: "two", Role: "reviewer"}}}, executor)
			run, err := suite.Run(t.Context(), RunConfig{Mode: ModeRaw, Model: "m", Samples: 3, BudgetUSD: 1})
			if err != nil {
				t.Fatal(err)
			}
			path, err := WriteResults(run, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kept, err := ReadResults(path)
			if err != nil {
				t.Fatal(err)
			}
			if s := kept.Summary; len(kept.Tasks) != 6 || kept.Tasks[5].Error == "" || s.Total != 1 || s.Errored != 0 || s.NotStarted != 5 || s.SolveRate != 1 {
				t.Errorf("results = %+v, want one attempt, and five that say why they were not started", kept)
			}
			if got := Standings([]*Results{kept}); len(got) != 1 || got[0].Role != "implementer" || got[0].Tasks != 1 || got[0].Graded != 1 || got[0].Errored != 0 {
				t.Errorf("standings = %+v, want the one task that was tried", got)
			}
			if insights, err := suite.Analyze(kept); err != nil || len(insights.Patterns) != 0 {
				t.Errorf("insights = %+v, %v; want no failures", insights, err)
			}
			delta, err := ComputeDelta(earlier, kept)
			if err != nil || delta.IsRegression || delta.SolveRateDelta != 0 || delta.CostUSDDelta != 0 || len(delta.Regressions) != 0 ||
				!slices.Equal(delta.OnlyBaseline, []string{"two"}) || delta.CostUnknown != bill.CostUnknown {
				t.Errorf("delta = %+v, %v; want no change in task one, and two not compared", delta, err)
			}
			if delta, err := ComputeDelta(kept, earlier); err != nil || delta.SolveRateDelta != 0 || len(delta.Improvements) != 0 || !slices.Equal(delta.OnlyTest, []string{"two"}) {
				t.Errorf("the other way round: %+v, %v; want no improvement claimed", delta, err)
			}
		})
	}
}

// A run that tried nothing is no summary without its tasks: it is compared, and
// every task it didn't try is named.
func TestDeltaWithARunThatTriedNothing(t *testing.T) {
	failed := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "one", CostUSD: 0.25}, {TaskID: "two", CostUSD: 0.25}}}
	for name, empty := range map[string]*Results{
		"no tasks":       {Suite: SuiteOwnJobs, Tasks: []TaskResult{}},
		"nothing at all": {Suite: SuiteOwnJobs},
		"stale summary":  {Suite: SuiteOwnJobs, Tasks: []TaskResult{}, Summary: Summary{Total: 2, Solved: 2, SolveRate: 1}},
		"never started":  {Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "one", NotStarted: true, Error: "stopped"}}},
	} {
		path, err := WriteResults(empty, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kept, err := ReadResults(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range []*Results{empty, kept} {
			after, err := ComputeDelta(failed, run)
			if err != nil || !slices.Equal(after.OnlyBaseline, []string{"one", "two"}) || after.CostUSDDelta != 0 || after.SolveRateDelta != 0 {
				t.Errorf("%s: %+v, %v; want both tasks named and no saving", name, after, err)
			}
			before, err := ComputeDelta(run, failed)
			if err != nil || !slices.Equal(before.OnlyTest, []string{"one", "two"}) || before.CostUSDDelta != 0 || before.SolveRateDelta != 0 {
				t.Errorf("%s, the other way round: %+v, %v; want both tasks named and no price", name, before, err)
			}
		}
	}
}

// A run with a cost that is unknown has no total to compare, also when the task
// it was spent on is not compared.
func TestDeltaNamesNoPriceForARunOfUnknownCost(t *testing.T) {
	partly := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{
		{TaskID: "shared", Solved: true, CostUSD: 0.5}, {TaskID: "own", CostUSD: 0.25, CostUnknown: true},
	}}
	priced := &Results{Suite: SuiteOwnJobs, Tasks: []TaskResult{{TaskID: "shared", Solved: true, CostUSD: 0.25}}}
	for _, runs := range [][2]*Results{{partly, priced}, {priced, partly}} {
		if delta, err := ComputeDelta(runs[0], runs[1]); err != nil || !delta.CostUnknown || delta.CostUSDDelta != 0 || delta.CostPerSolvedDelta != 0 {
			t.Errorf("delta = %+v, %v; want an unknown cost and no difference", delta, err)
		}
	}
}

// A run cut short has tried some tasks once more than others. That alone must
// not change its solve rate.
func TestDeltaGivesEveryTaskTheSameWeight(t *testing.T) {
	run := func(attempts map[string][]bool) *Results {
		r := &Results{Suite: SuiteOwnJobs}
		for id, solves := range attempts {
			for _, solved := range solves {
				r.Tasks = append(r.Tasks, TaskResult{TaskID: id, Solved: solved})
			}
		}
		return r
	}
	whole := run(map[string][]bool{"easy": {true, true, true}, "hard": {false, false, false}, "even": {true, false, true}})
	for name, tt := range map[string]struct {
		test *Results
		want float64
	}{
		"cut short":         {run(map[string][]bool{"easy": {true, true}, "hard": {false}, "even": {true, false, true}}), 0},
		"one solve fewer":   {run(map[string][]bool{"easy": {true, true, false}, "hard": {false}, "even": {true, false, true}}), -1. / 9},
		"nothing in common": {run(map[string][]bool{"other": {false}}), 0},
	} {
		delta, err := ComputeDelta(whole, tt.test)
		if err != nil || delta.SolveRateDelta != tt.want || delta.IsRegression != (tt.want < 0) {
			t.Errorf("%s: %+v, %v; want a solve rate changed by %v", name, delta, err, tt.want)
		}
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
