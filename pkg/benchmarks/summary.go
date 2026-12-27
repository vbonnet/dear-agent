package benchmarks

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// ComputeSummary aggregates a slice of TaskResult into a Summary. It is
// deterministic: callers can call it multiple times on the same input and
// get the same Summary.
func ComputeSummary(tasks []TaskResult) Summary {
	s := Summary{Total: len(tasks)}
	var totalDur time.Duration
	for _, t := range tasks {
		switch {
		case t.Error != "":
			s.Errored++
		case t.Solved:
			s.Solved++
		default:
			s.Failed++
		}
		s.TotalCostUSD += t.CostUSD
		if t.CostUnknown {
			s.CostUnknown++
		}
		s.TotalTokensIn += t.TokensIn
		s.TotalTokensOut += t.TokensOut
		totalDur += t.Duration
	}
	if s.Total > 0 {
		s.SolveRate = float64(s.Solved) / float64(s.Total)
		s.AvgDuration = totalDur / time.Duration(s.Total)
	}
	if s.Solved > 0 && s.CostUnknown == 0 {
		s.CostPerSolved = s.TotalCostUSD / float64(s.Solved)
	} else {
		s.CostPerSolved = math.Inf(1)
	}
	return s
}

// summed is the summary of the tasks. The stored one can be missing or out of
// date, and counts only for results that hold no tasks.
func (r *Results) summed() Summary {
	if len(r.Tasks) == 0 {
		return r.Summary
	}
	return ComputeSummary(r.Tasks)
}

// ComputeDelta diffs two Results and returns the per-task and aggregate
// changes. baseline and test must be runs of the same Suite.
func ComputeDelta(baseline, test *Results) (*Delta, error) {
	if baseline == nil || test == nil {
		return nil, fmt.Errorf("benchmarks: ComputeDelta requires non-nil baseline and test")
	}
	if baseline.Suite != test.Suite {
		return nil, fmt.Errorf("benchmarks: cannot compare runs of different suites: %q vs %q",
			baseline.Suite, test.Suite)
	}

	baselineSolved := indexSolved(baseline.Tasks)
	testSolved := indexSolved(test.Tasks)

	var regressions, improvements []string
	for id := range baselineSolved {
		if !testSolved[id] {
			regressions = append(regressions, id)
		}
	}
	for id := range testSolved {
		if !baselineSolved[id] {
			improvements = append(improvements, id)
		}
	}
	sort.Strings(regressions)
	sort.Strings(improvements)

	before, after := baseline.summed(), test.summed()
	d := &Delta{
		Suite:              baseline.Suite,
		BaselineRunID:      baseline.RunID,
		TestRunID:          test.RunID,
		SolveRateDelta:     after.SolveRate - before.SolveRate,
		CostUSDDelta:       after.TotalCostUSD - before.TotalCostUSD,
		CostPerSolvedDelta: subFinite(after.CostPerSolved, before.CostPerSolved),
		Regressions:        regressions,
		Improvements:       improvements,
		IsRegression:       after.SolveRate < before.SolveRate,
	}
	if before.CostUnknown+after.CostUnknown > 0 {
		d.CostUnknown, d.CostUSDDelta, d.CostPerSolvedDelta = true, 0, 0
	}
	return d, nil
}

// indexSolved holds the tasks solved in more than half of their attempts. An
// attempt that broke down is one of those, and no solve. Standings leaves such
// attempts out instead, since it rates the model and not the run.
func indexSolved(tasks []TaskResult) map[string]bool {
	solved, tried := make(map[string]int, len(tasks)), make(map[string]int, len(tasks))
	for _, t := range tasks {
		tried[t.TaskID]++
		if t.solved() {
			solved[t.TaskID]++
		}
	}
	out := make(map[string]bool, len(solved))
	for id, n := range solved {
		if 2*n > tried[id] {
			out[id] = true
		}
	}
	return out
}

// subFinite returns a-b, treating non-finite operands as 0 so that a delta of
// "neither run solved anything" reads as zero rather than NaN.
func subFinite(a, b float64) float64 {
	if math.IsInf(a, 0) || math.IsNaN(a) {
		a = 0
	}
	if math.IsInf(b, 0) || math.IsNaN(b) {
		b = 0
	}
	return a - b
}
