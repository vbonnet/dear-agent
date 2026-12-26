package benchmarks

import (
	"context"
	"errors"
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
