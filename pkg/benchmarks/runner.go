package benchmarks

import (
	"context"
	"crypto/rand"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// pickLoader picks the per-run override loader if set, otherwise the suite's
// default. Centralized so every suite's Run() honors RunConfig.Loader the same
// way.
func pickLoader(override, defaultLoader TaskLoader) TaskLoader {
	if override != nil {
		return override
	}
	return defaultLoader
}

// runTasks loads tasks, runs them serially through the executor, and stops
// early when the budget is exhausted or the context is cancelled. With
// cfg.Samples it goes through the whole list that many times, so a run cut
// short still has every task tried about equally often. An error from the run
// itself comes with the results so far, or nil when it never began. Concurrency
// is intentionally serial in this scaffold — adding concurrency means adding
// per-task locking around the cost accumulator and a worker pool, which we
// defer until a suite needs it.
func runTasks(ctx context.Context, suite Suite, loader TaskLoader, executor TaskExecutor, cfg RunConfig) (*Results, error) {
	if executor == nil {
		return nil, fmt.Errorf("benchmarks: TaskExecutor is required")
	}
	if loader == nil {
		return nil, fmt.Errorf("benchmarks: TaskLoader is required")
	}
	if cfg.Mode == "" {
		return nil, fmt.Errorf("benchmarks: Mode is required")
	}

	tasks, err := loader.Load(ctx, suite, cfg.Limit)
	if err != nil {
		return nil, fmt.Errorf("load tasks: %w", err)
	}

	now := time.Now().UTC()
	results := &Results{
		Suite:     suite,
		Mode:      cfg.Mode,
		Model:     cfg.Model,
		Harness:   cfg.Harness,
		Effort:    cfg.Effort,
		RunID:     runID(suite, cfg, now),
		StartedAt: now,
		Tasks:     make([]TaskResult, 0, len(tasks)*max(1, cfg.Samples)),
	}

	// Attempts cost money. A place that can't be written to shows before the
	// first one, and a run that can no longer keep its results ends there.
	if err := keepResults(results, cfg.ResultsDir); err != nil {
		return results, err
	}
	for sample := range max(1, cfg.Samples) {
		for _, task := range tasks {
			tr := runTask(ctx, executor, task, cfg, results.Summary)
			tr.TaskID, tr.Suite, tr.Mode, tr.Role = task.ID, suite, cfg.Mode, task.Role
			if cfg.Samples > 1 {
				tr.Sample = sample + 1
			}
			results.Tasks = append(results.Tasks, tr)
			results.FinishedAt = time.Now().UTC()
			results.Summary = ComputeSummary(results.Tasks)
			if err := keepResults(results, cfg.ResultsDir); err != nil {
				return results, err
			}
			if ctx.Err() != nil {
				return results, nil //nolint:nilerr // a cancelled run still reports what it finished
			}
		}
	}
	results.FinishedAt = time.Now().UTC()
	results.Summary = ComputeSummary(results.Tasks)
	return results, nil
}

func keepResults(results *Results, dir string) error {
	if dir == "" {
		return nil
	}
	_, err := WriteResults(results, dir)
	return err
}

func runTask(ctx context.Context, executor TaskExecutor, task TaskSpec, cfg RunConfig, soFar Summary) TaskResult {
	if err := ctx.Err(); err != nil {
		return notStarted(err.Error())
	}
	if cfg.BudgetUSD > 0 && soFar.TotalCostUSD >= cfg.BudgetUSD {
		return notStarted(fmt.Sprintf("budget exhausted: spent $%.4f >= cap $%.4f", soFar.TotalCostUSD, cfg.BudgetUSD))
	}
	if cfg.BudgetUSD > 0 && soFar.CostUnknown > 0 {
		return notStarted(fmt.Sprintf("an earlier attempt's cost is unknown, so the cap of $%.4f can't be checked", cfg.BudgetUSD))
	}
	tr, err := executor.Execute(ctx, task, cfg.Mode, cfg.Model)
	if err != nil && tr.Error == "" {
		tr.Error = err.Error()
	}
	return tr
}

func notStarted(reason string) TaskResult { return TaskResult{NotStarted: true, Error: reason} }

// runID names a run, and with it the file its results go to. Runs are often
// started side by side, so the name ends the clock's part with a random one.
// For a run that drives a coding tool it also says which, for the reader.
func runID(suite Suite, cfg RunConfig, now time.Time) string {
	parts := []string{fmt.Sprintf("%s-%s-%d-%s", suite, cfg.Mode, now.Unix(), strings.ToLower(rand.Text()[:8]))}
	if cfg.Harness != "" {
		for _, part := range []string{cfg.Harness, cfg.Model, cfg.Effort} {
			if part != "" {
				parts = append(parts, notInFileName.ReplaceAllString(part, "_"))
			}
		}
	}
	return strings.Join(parts, "-")
}

var notInFileName = regexp.MustCompile(`[^A-Za-z0-9.-]+`)
