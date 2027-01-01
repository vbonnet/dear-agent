package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/vbonnet/dear-agent/agm/internal/ownjobs"
	"github.com/vbonnet/dear-agent/pkg/benchmarks"
	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

var (
	ownJobsRepoFlag     string
	ownJobsOnlyFlag     []string
	ownJobsHarnessFlag  string
	ownJobsEffortFlag   string
	ownJobsSamplesFlag  int
	ownJobsTimeoutFlag  time.Duration
	ownJobsAllowAPIFlag bool
	ownJobsRateFlag     []float64
)

func registerOwnJobsFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&ownJobsRepoFlag, "repo", ".", "own-jobs: a clone of this repository with its full history")
	flags.StringSliceVar(&ownJobsOnlyFlag, "only", nil, "own-jobs: comma-separated job ids (default: all)")
	flags.StringVar(&ownJobsHarnessFlag, "harness", ownjobs.HarnessClaude,
		"own-jobs: coding tool to run ("+strings.Join(ownjobs.Harnesses(), ", ")+")")
	flags.StringVar(&ownJobsEffortFlag, "effort", "", "own-jobs: reasoning effort passed to the tool (default: the tool's own)")
	flags.IntVar(&ownJobsSamplesFlag, "samples", 1, "own-jobs: attempts per job")
	flags.DurationVar(&ownJobsTimeoutFlag, "timeout", 30*time.Minute, "own-jobs: time limit for one attempt")
	flags.BoolVar(&ownJobsAllowAPIFlag, "allow-api", false, "own-jobs: allow a key that is billed per use, not only a subscription")
	flags.Float64SliceVar(&ownJobsRateFlag, "rate", nil,
		"own-jobs: dollars per million tokens as input,cached,output, for a codex-cli model that pkg/costtrack has no price for")
}

// ownJobsBenchmark builds the suite around a real runner and completes cfg.
func ownJobsBenchmark(cmd *cobra.Command, cfg *benchmarks.RunConfig) (benchmarks.Benchmark, error) {
	if err := checkOwnJobsLimits(cfg.BudgetUSD); err != nil {
		return nil, err
	}
	flags := cmd.Flags()
	if err := checkOwnJobsScope(flags, cfg); err != nil {
		return nil, err
	}
	cfg.Mode = benchmarks.ModeRaw
	cfg.Harness, cfg.Effort, cfg.Samples = ownJobsHarnessFlag, ownJobsEffortFlag, ownJobsSamplesFlag
	if ownJobsHarnessFlag == ownjobs.HarnessReference || ownJobsHarnessFlag == ownjobs.HarnessNothing {
		cfg.Model = "none"
	} else if !flags.Changed("model") || strings.TrimSpace(cfg.Model) == "" || cfg.BudgetUSD <= 0 {
		return nil, errors.New("own-jobs asks a real model: name it with --model and cap the spend with --budget")
	}
	rate, err := ownJobsRate(ownJobsRateFlag)
	if err != nil {
		return nil, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	runner, err := ownjobs.New(cmd.Context(), ownjobs.Config{
		Dir:      filepath.Join(ownJobsRepoFlag, "evals", "own-jobs"),
		Repo:     ownJobsRepoFlag,
		Only:     ownJobsOnlyFlag,
		StateDir: filepath.Join(cache, "dear-agent", "own-jobs"),
		Harness:  ownJobsHarnessFlag,
		Model:    cfg.Model,
		Effort:   ownJobsEffortFlag,
		AllowAPI: ownJobsAllowAPIFlag,
		Rate:     rate,
		Timeout:  ownJobsTimeoutFlag,
		Bridge:   []string{self, benchmarkCmd.Name(), benchmarkBridgeCmd.Name()},
	})
	if err != nil {
		return nil, err
	}
	return benchmarks.NewOwnJobs(runner, runner), nil
}

// checkOwnJobsScope rejects a request for work that the runner doesn't do.
func checkOwnJobsScope(flags *pflag.FlagSet, cfg *benchmarks.RunConfig) error {
	switch {
	case cfg.Loader != nil:
		return errors.New("own-jobs takes no --tasks-file: its jobs come with their tests from --repo, and --only picks among them")
	case flags.Changed("mode") && cfg.Mode != benchmarks.ModeRaw:
		return fmt.Errorf("own-jobs scores a model with its coding tool alone; it has no %s mode yet", cfg.Mode)
	case flags.Changed("only") && len(ownJobsOnlyFlag) == 0:
		return errors.New("--only names no job; leave it out to run them all")
	}
	return nil
}

// checkOwnJobsLimits rejects limits that would never stop a run. NaN compares
// false with everything, so a budget of NaN is no budget.
func checkOwnJobsLimits(budget float64) error {
	switch {
	case !isAmount(budget):
		return fmt.Errorf("--budget = %v, want an amount in dollars", budget)
	case ownJobsSamplesFlag < 1:
		return fmt.Errorf("--samples = %d, want at least 1", ownJobsSamplesFlag)
	case ownJobsTimeoutFlag <= 0:
		return fmt.Errorf("--timeout = %v, want more than 0", ownJobsTimeoutFlag)
	}
	return nil
}

func isAmount(dollars float64) bool { return dollars >= 0 && !math.IsInf(dollars, 0) }

func ownJobsRate(values []float64) (*costtrack.Pricing, error) {
	switch {
	case len(values) == 0:
		return nil, nil //nolint:nilnil // no --rate is a valid choice, and nil is how Config spells it
	case len(values) != 3:
		return nil, fmt.Errorf("--rate wants input,cached,output; got %d values", len(values))
	case slices.ContainsFunc(values, func(v float64) bool { return !isAmount(v) }), values[0] == 0, values[2] == 0:
		return nil, fmt.Errorf("--rate = %v, want dollars, and more than 0 for input and output: at no price a budget stops nothing", values)
	}
	return &costtrack.Pricing{Input: values[0], CacheRead: values[1], Output: values[2]}, nil
}

// benchmarkBridgeCmd is what the runner starts inside its Linux sandbox.
var benchmarkBridgeCmd = &cobra.Command{
	Use:                "own-jobs-bridge",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := ownjobs.RunBridge(cmd.Context(), args)
		if err == nil && code != 0 {
			os.Exit(code)
		}
		return err
	},
}

var benchmarkReportCmd = &cobra.Command{
	Use:   "report <results.json>...",
	Short: "Rank models, effort levels and coding tools over any number of runs",
	Long: `Rank every combination of coding tool, model and effort level found in the
given results files, role by role: the highest solve rate first and, between
equals, the cheapest per solved attempt. A cost that is unknown, because a
tool ended without saying what it used, comes after those.

Attempts that broke down before they could be graded are counted apart and
don't lower the solve rate.

Example:
  agm benchmark report .dear-agent/benchmarks/own-jobs-*.json`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		runs := make([]*benchmarks.Results, 0, len(args))
		for _, path := range args {
			run, err := benchmarks.ReadResults(path)
			if err != nil {
				return err
			}
			runs = append(runs, run)
			if run.Suite != runs[0].Suite {
				return fmt.Errorf("%s is a %s run and %s a %s run; a report covers one suite", args[0], runs[0].Suite, path, run.Suite)
			}
		}
		standings := benchmarks.Standings(runs)
		return printResult(standings, func() { printStandings(os.Stdout, standings) })
	},
}

func init() {
	benchmarkCmd.AddCommand(benchmarkBridgeCmd, benchmarkReportCmd)
}

func printStandings(to io.Writer, standings []benchmarks.Standing) {
	table := tabwriter.NewWriter(to, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "role\ttool\tmodel\teffort\tmode\tsolved\trate\tcost/solved\tavg time\terrors")
	for _, s := range standings {
		perSolve := "-"
		switch {
		case s.CostPerSolve != nil:
			perSolve = fmt.Sprintf("$%.2f", *s.CostPerSolve)
		case s.CostUnknown > 0:
			perSolve = "unknown"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%.0f%%\t%s\t%s\t%d\n", s.Role, s.Harness, s.Model, s.Effort, s.Mode,
			s.Solved, s.Graded, s.SolveRate*100, perSolve, s.AvgDuration.Round(time.Second), s.Errored)
	}
	_ = table.Flush()
}
