package benchmarks

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"time"
)

// ComputeSummary aggregates a slice of TaskResult into a Summary. It is
// deterministic: callers can call it multiple times on the same input and
// get the same Summary.
func ComputeSummary(tasks []TaskResult) Summary {
	tried := attempts(tasks)
	s := Summary{Total: len(tried), NotStarted: len(tasks) - len(tried)}
	var totalDur time.Duration
	for _, t := range tried {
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

// summaryOnly reports whether the results name no tasks but say that there were
// some. An empty list of tasks is something else: a run that tried nothing.
func (r *Results) summaryOnly() bool { return r.Tasks == nil && r.Summary.Total > 0 }

// summed is the summary of the tasks. The stored one can be missing or out of
// date, and counts only for results that hold nothing else.
func (r *Results) summed() Summary {
	if r.summaryOnly() {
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
	d := &Delta{Suite: baseline.Suite, BaselineRunID: baseline.RunID, TestRunID: test.RunID}
	before, after := baseline.summed(), test.summed()
	d.SolveRateDelta = after.SolveRate - before.SolveRate
	d.CostUnknown = before.CostUnknown+after.CostUnknown > 0
	if !baseline.summaryOnly() && !test.summaryOnly() {
		before, after = d.compareTasks(attempts(baseline.Tasks), attempts(test.Tasks))
	}
	d.IsRegression = d.SolveRateDelta < 0
	if !d.CostUnknown {
		d.CostUSDDelta = after.TotalCostUSD - before.TotalCostUSD
		d.CostPerSolvedDelta = subFinite(after.CostPerSolved, before.CostPerSolved)
	}
	return d, nil
}

// compareTasks compares the attempts at the tasks that both runs tried, and
// returns the sums over these alone. A run that stopped early must not look
// better or worse for a task it never got to, nor for having tried some tasks
// once more than others, so every task weighs the same in the solve rate.
func (d *Delta) compareTasks(baseline, test []TaskResult) (before, after Summary) {
	was, is := tallies(baseline), tallies(test)
	change, both := new(big.Rat), new(big.Rat) // exact, since the sign of the change matters
	for _, id := range slices.Sorted(maps.Keys(was)) {
		if is[id].tried == 0 {
			d.OnlyBaseline = append(d.OnlyBaseline, id)
			continue
		}
		both.Add(both, big.NewRat(1, 1))
		change.Add(change, is[id].rate()).Sub(change, was[id].rate())
		switch {
		case was[id].solvedByMost() && !is[id].solvedByMost():
			d.Regressions = append(d.Regressions, id)
		case !was[id].solvedByMost() && is[id].solvedByMost():
			d.Improvements = append(d.Improvements, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(is)) {
		if was[id].tried == 0 {
			d.OnlyTest = append(d.OnlyTest, id)
		}
	}
	d.SolveRateDelta = 0
	if both.Sign() > 0 {
		d.SolveRateDelta, _ = change.Quo(change, both).Float64()
	}
	sum := func(tasks []TaskResult, other map[string]tally) Summary {
		return ComputeSummary(slices.DeleteFunc(tasks, func(t TaskResult) bool { return other[t.TaskID].tried == 0 }))
	}
	return sum(baseline, is), sum(test, was)
}

// attempts leaves out the tasks that a run never got to.
func attempts(tasks []TaskResult) []TaskResult {
	return slices.DeleteFunc(slices.Clone(tasks), func(t TaskResult) bool { return t.NotStarted })
}

// tally counts the attempts at one task. One that broke down is an attempt
// and no solve. Standings leaves such attempts out instead, since it rates the
// model and not the run.
type tally struct{ tried, solved int64 }

func tallies(tasks []TaskResult) map[string]tally {
	counts := make(map[string]tally, len(tasks))
	for _, t := range tasks {
		c := counts[t.TaskID]
		c.tried++
		if t.solved() {
			c.solved++
		}
		counts[t.TaskID] = c
	}
	return counts
}

func (c tally) rate() *big.Rat     { return big.NewRat(c.solved, c.tried) }
func (c tally) solvedByMost() bool { return 2*c.solved > c.tried }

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
