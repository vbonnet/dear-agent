package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vbonnet/dear-agent/pkg/benchmarks"
)

var (
	benchRunSuiteFlag         string
	benchRunModeFlag          string
	benchRunModelFlag         string
	benchRunLimitFlag         int
	benchRunBudgetFlag        float64
	benchRunResultsDirFlag    string
	benchRunTasksFileFlag     string
	benchRunFilterBySuiteFlag bool
)

var benchmarkRunCmd = &cobra.Command{
	Use:   "run",
	Short: "Run a coding benchmark suite (own jobs, SWE-Bench Lite/Verified, SWE Atlas, Vibe Bench)",
	Long: `Run a registered coding benchmark suite end-to-end.

Suites are discovered from pkg/benchmarks.DefaultRegistry. The mode flag
selects "dear-agent" (DEAR protocol enforced) or "raw" (model+harness only)
so the same suite can be A/B compared.

own-jobs replays jobs this repository has already done against a real coding
tool, cut off from the network, and grades the result with tests the model
never sees. See evals/own-jobs/README.md; it asks a real model, so it needs
--model and --budget.

The other suites have no executor yet: they run against built-in fixture tasks
and report them as errored — by design, so dry runs cannot silently report
misleading scores.

Examples:
  agm benchmark run --suite own-jobs --harness reference
  agm benchmark run --suite own-jobs --model claude-opus-5-6 --effort medium --samples 3 --budget 40
  agm benchmark run --suite swe-bench-lite --mode dear-agent
  agm benchmark run --suite swe-bench-lite --mode raw --model claude-opus-4-7
  agm benchmark run --suite vibe-bench --limit 5 --results-dir .dear-agent/benchmarks/
  agm benchmark run --suite swe-bench-lite --tasks-file ./swe-bench-lite-tasks.json`,
	Args: cobra.NoArgs,
	RunE: runBenchmarkRun,
}

func init() {
	benchmarkCmd.AddCommand(benchmarkRunCmd)
	benchmarkRunCmd.Flags().StringVar(&benchRunSuiteFlag, "suite", "", "Benchmark suite to run (required)")
	benchmarkRunCmd.Flags().StringVar(&benchRunModeFlag, "mode", string(benchmarks.ModeDearAgent),
		"Execution mode: dear-agent or raw")
	benchmarkRunCmd.Flags().StringVar(&benchRunModelFlag, "model", "claude-opus-4-7",
		"Model identifier passed to the executor")
	benchmarkRunCmd.Flags().IntVar(&benchRunLimitFlag, "limit", 0, "Maximum number of tasks to run (0 = all)")
	benchmarkRunCmd.Flags().Float64Var(&benchRunBudgetFlag, "budget", 0, "Spending cap in USD (0 = unbounded)")
	benchmarkRunCmd.Flags().StringVar(&benchRunResultsDirFlag, "results-dir", "",
		"Directory to write the JSON results file (e.g. .dear-agent/benchmarks/)")
	benchmarkRunCmd.Flags().StringVar(&benchRunTasksFileFlag, "tasks-file", "",
		"Path to a JSON or NDJSON file of TaskSpecs (overrides the suite's built-in fixture loader; not for own-jobs)")
	benchmarkRunCmd.Flags().BoolVar(&benchRunFilterBySuiteFlag, "filter-by-suite", false,
		"With --tasks-file: only run tasks whose suite field matches --suite")
	registerOwnJobsFlags(benchmarkRunCmd)
	_ = benchmarkRunCmd.MarkFlagRequired("suite")
}

func runBenchmarkRun(cmd *cobra.Command, _ []string) error {
	suite := benchmarks.Suite(benchRunSuiteFlag)
	bench, err := benchmarks.DefaultRegistry.Get(suite)
	if err != nil {
		return fmt.Errorf("%w\nregistered suites: %s", err, suiteList())
	}

	mode := benchmarks.Mode(benchRunModeFlag)
	if mode != benchmarks.ModeDearAgent && mode != benchmarks.ModeRaw {
		return fmt.Errorf("invalid --mode %q (want dear-agent or raw)", benchRunModeFlag)
	}

	cfg := benchmarks.RunConfig{
		Mode:       mode,
		Model:      benchRunModelFlag,
		Limit:      benchRunLimitFlag,
		BudgetUSD:  benchRunBudgetFlag,
		ResultsDir: benchRunResultsDirFlag,
	}
	if benchRunTasksFileFlag != "" {
		cfg.Loader = &benchmarks.JSONFileLoader{
			Path:          benchRunTasksFileFlag,
			FilterBySuite: benchRunFilterBySuiteFlag,
		}
	}

	if suite == benchmarks.SuiteOwnJobs {
		if bench, err = ownJobsBenchmark(cmd, &cfg); err != nil {
			return err
		}
	}

	results, err := bench.Run(cmd.Context(), cfg)
	if err != nil {
		err = fmt.Errorf("run %s: %w", suite, err)
		if results == nil || len(results.Tasks) == 0 {
			return err
		}
		// These attempts were paid for, and this may be the only account of them.
		return errors.Join(err, printResult(results, func() { printBenchmarkResults(results) }))
	}

	if benchRunResultsDirFlag != "" {
		path, werr := benchmarks.WriteResults(results, benchRunResultsDirFlag)
		if werr != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to persist results: %v\n", werr)
		} else {
			fmt.Fprintf(os.Stderr, "Results written to %s\n", path)
		}
	}

	return printResult(results, func() { printBenchmarkResults(results) })
}

func suiteList() string {
	suites := benchmarks.DefaultRegistry.List()
	parts := make([]string, len(suites))
	for i, s := range suites {
		parts[i] = string(s)
	}
	return strings.Join(parts, ", ")
}

func printBenchmarkResults(r *benchmarks.Results) {
	fmt.Printf("Benchmark: %s  (mode=%s model=%s", r.Suite, r.Mode, r.Model)
	if r.Harness != "" {
		fmt.Printf(" harness=%s effort=%s", r.Harness, cmp.Or(r.Effort, "default"))
	}
	fmt.Println(")")
	fmt.Printf("Run ID: %s\n", r.RunID)
	fmt.Printf("Started: %s    Finished: %s\n", r.StartedAt.Format("15:04:05"), r.FinishedAt.Format("15:04:05"))
	fmt.Println()

	for _, t := range r.Tasks {
		status := "FAIL"
		if t.Solved {
			status = "PASS"
		}
		if t.Error != "" {
			status = "ERR "
		}
		if t.NotStarted {
			status = "SKIP"
		}
		errMsg := t.Error
		if errMsg == "" && !t.Solved {
			errMsg, _ = t.Metadata["evaluator_note"].(string)
		}
		errMsg = strings.Join(strings.Fields(errMsg), " ")
		if len(errMsg) > 60 {
			errMsg = errMsg[:60] + "..."
		}
		more := ""
		if t.CostUnknown {
			more = "+"
		}
		fmt.Printf("  %-40s  %s  $%.4f%s  %dt/%dt  %s\n",
			t.TaskID, status, t.CostUSD, more, t.TokensIn, t.TokensOut, errMsg)
	}

	s := r.Summary
	fmt.Printf("\nSummary: %d/%d solved (%.1f%%) | failed=%d errored=%d skipped=%d\n",
		s.Solved, s.Total, s.SolveRate*100, s.Failed, s.Errored, s.NotStarted)
	fmt.Printf("Cost: %s | %d/%d tokens (in/out)\n", describeCost(s), s.TotalTokensIn, s.TotalTokensOut)
	fmt.Printf("Wall: %s avg per task\n", s.AvgDuration)
}

// describeCost names a price per solved task only where there is one.
func describeCost(s benchmarks.Summary) string {
	switch {
	case s.CostUnknown > 0:
		return fmt.Sprintf("$%.4f recorded, and more that is unknown for %d of %d attempts", s.TotalCostUSD, s.CostUnknown, s.Total)
	case s.Solved == 0:
		return fmt.Sprintf("$%.4f total", s.TotalCostUSD)
	}
	return fmt.Sprintf("$%.4f total, $%.4f per solved", s.TotalCostUSD, s.CostPerSolved)
}
