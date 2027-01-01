package benchmarks

import (
	"context"
	"fmt"
)

// OwnJobs replays jobs this repository has already done, so that a model,
// its effort level and its coding tool are scored on the work they would be
// chosen for. It has no fixture and no stub to fall back to: the caller brings
// the jobs and the executor, and a run without them is an error.
type OwnJobs struct {
	Loader   TaskLoader
	Executor TaskExecutor
}

// NewOwnJobs constructs an OwnJobs suite.
func NewOwnJobs(loader TaskLoader, executor TaskExecutor) *OwnJobs {
	return &OwnJobs{Loader: loader, Executor: executor}
}

// Suite reports the benchmark suite identifier.
func (s *OwnJobs) Suite() Suite { return SuiteOwnJobs }

// Run executes the suite end-to-end.
func (s *OwnJobs) Run(ctx context.Context, cfg RunConfig) (*Results, error) {
	return runTasks(ctx, SuiteOwnJobs, pickLoader(cfg.Loader, s.Loader), s.Executor, cfg)
}

// Analyze surfaces failure patterns. An own job has the shape of an
// issue → patch task, so it shares that taxonomy.
func (s *OwnJobs) Analyze(results *Results) (*Insights, error) {
	if results == nil {
		return nil, fmt.Errorf("benchmarks: Analyze requires non-nil results")
	}
	return analyzeIssuePatch(results), nil
}

// Compare diffs two own-jobs runs and returns the Delta.
func (s *OwnJobs) Compare(baseline, test *Results) (*Delta, error) {
	return ComputeDelta(baseline, test)
}
