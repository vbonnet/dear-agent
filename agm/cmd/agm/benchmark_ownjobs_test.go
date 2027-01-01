package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/vbonnet/dear-agent/pkg/benchmarks"
)

// A run asks a real model, so it must not start on a default model, without a
// cap, or in a mode that nothing here can score.
func TestOwnJobsRefusesAnOpenEndedRun(t *testing.T) {
	for name, tt := range map[string]struct {
		args []string
		want string
	}{
		"no model":        {[]string{"--budget=5"}, "--model"},
		"empty model":     {[]string{"--model=", "--budget=5"}, "--model"},
		"blank model":     {[]string{"--model=  ", "--budget=5"}, "--model"},
		"no budget":       {[]string{"--model=m"}, "--budget"},
		"zero budget":     {[]string{"--model=m", "--budget=0"}, "--budget"},
		"dear-agent":      {[]string{"--model=m", "--budget=5", "--mode=dear-agent"}, "no dear-agent mode"},
		"budget of NaN":   {[]string{"--model=m", "--budget=NaN"}, "--budget"},
		"endless budget":  {[]string{"--model=m", "--budget=+Inf"}, "--budget"},
		"budget owed":     {[]string{"--model=m", "--budget=-1"}, "--budget"},
		"half a rate":     {[]string{"--model=m", "--budget=5", "--rate=1,2"}, "--rate"},
		"rate of NaN":     {[]string{"--model=m", "--budget=5", "--rate=1,NaN,2"}, "--rate"},
		"negative rate":   {[]string{"--model=m", "--budget=5", "--rate=1,0,-2"}, "--rate"},
		"free tokens":     {[]string{"--model=m", "--budget=5", "--rate=0,0,0"}, "--rate"},
		"no samples":      {[]string{"--model=m", "--budget=5", "--samples=0"}, "--samples"},
		"fewer than none": {[]string{"--model=m", "--budget=5", "--samples=-3"}, "--samples"},
		"no time":         {[]string{"--model=m", "--budget=5", "--timeout=0s"}, "--timeout"},
		"time gone":       {[]string{"--model=m", "--budget=5", "--timeout=-1m"}, "--timeout"},
		"no job named":    {[]string{"--model=m", "--budget=5", "--only="}, "--only"},
		"unknown job":     {[]string{"--harness=nothing", "--only=nope", "--repo=../../.."}, "nope"},
		"no jobs folder":  {[]string{"--harness=nothing", "--repo=" + t.TempDir()}, "own-jobs"},
	} {
		t.Run(name, func(t *testing.T) {
			var cfg benchmarks.RunConfig
			cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true}
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				_, err := ownJobsBenchmark(cmd, &cfg)
				return err
			}
			registerOwnJobsFlags(cmd)
			cmd.Flags().StringVar(&cfg.Model, "model", "a default", "")
			cmd.Flags().StringVar((*string)(&cfg.Mode), "mode", "", "")
			cmd.Flags().Float64Var(&cfg.BudgetUSD, "budget", 0, "")
			cmd.SetArgs(tt.args)
			if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one that names %q", err, tt.want)
			}
		})
	}
}

// The runner has only its own jobs to run, whatever a file of tasks says.
func TestOwnJobsTakesNoTasksFile(t *testing.T) {
	registerOwnJobsFlags(&cobra.Command{}) // puts the flags that another test set back to their defaults
	suite, file := benchRunSuiteFlag, benchRunTasksFileFlag
	t.Cleanup(func() { benchRunSuiteFlag, benchRunTasksFileFlag = suite, file })
	benchRunSuiteFlag, benchRunTasksFileFlag = string(benchmarks.SuiteOwnJobs), "tasks.json"
	if err := benchmarkRunCmd.RunE(benchmarkRunCmd, nil); err == nil || !strings.Contains(err.Error(), "--tasks-file") {
		t.Errorf("error = %v, want one that names --tasks-file", err)
	}
}

func TestReportTellsModesApart(t *testing.T) {
	var out strings.Builder
	printStandings(&out, []benchmarks.Standing{{Model: "m", Mode: benchmarks.ModeRaw}, {Model: "m", Mode: benchmarks.ModeDearAgent}})
	rows := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rows) != 3 || !strings.Contains(rows[1], " raw ") || !strings.Contains(rows[2], " dear-agent ") {
		t.Errorf("report =\n%s\nwant one row for each mode", out.String())
	}
}

func TestReportSaysWhenACostIsUnknown(t *testing.T) {
	var out strings.Builder
	printStandings(&out, []benchmarks.Standing{{Model: "m", Solved: 1, CostUnknown: 1}, {Model: "m"}})
	rows := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rows) != 3 || !strings.Contains(rows[1], " unknown ") || strings.Contains(rows[2], "unknown") {
		t.Errorf("report =\n%s\nwant the first cost unknown", out.String())
	}
}

func TestCostIsNamedOnlyWhereItIsKnown(t *testing.T) {
	solved := benchmarks.TaskResult{Solved: true, CostUSD: 0.25}
	partly := solved
	partly.CostUnknown = true
	for want, tasks := range map[string][]benchmarks.TaskResult{
		"$0.2500 total, $0.2500 per solved":                              {solved},
		"$0.5000 recorded, and more that is unknown for 1 of 2 attempts": {solved, partly},
		"$0.0000 total": {{}},
	} {
		if got := describeCost(benchmarks.ComputeSummary(tasks)); got != want {
			t.Errorf("cost = %q, want %q", got, want)
		}
	}
}

// billedSuite stands in for a suite whose attempts cost money.
type billedSuite struct{ benchmarks.Benchmark }

func (billedSuite) Suite() benchmarks.Suite { return "billed" }

type billedTasks []benchmarks.TaskSpec

func (b billedTasks) Load(context.Context, benchmarks.Suite, int) ([]benchmarks.TaskSpec, error) {
	return b, nil
}

func TestRunAndComparePrintWhatIsKnownOfACost(t *testing.T) {
	bills := benchmarks.FuncExecutor(func(_ context.Context, task benchmarks.TaskSpec, _ benchmarks.Mode, _ string) (benchmarks.TaskResult, error) {
		if task.ID == "known" {
			return benchmarks.TaskResult{Solved: true, CostUSD: 0.5}, nil
		}
		return benchmarks.TaskResult{Solved: true, CostUSD: 0.25, CostUnknown: true}, nil
	})
	billed := benchmarks.NewOwnJobs(billedTasks{{ID: "known"}, {ID: "partial"}, {ID: "skipped"}}, bills)
	registry, command, budget := benchmarks.DefaultRegistry, benchmarkRunCmd.Context(), benchRunBudgetFlag
	t.Cleanup(func() {
		benchmarks.DefaultRegistry, benchRunBudgetFlag = registry, budget
		benchmarkRunCmd.SetContext(command)
	})
	benchmarks.DefaultRegistry = benchmarks.NewRegistry()
	for _, suite := range []benchmarks.Benchmark{billedSuite{billed}, billed} {
		if err := benchmarks.DefaultRegistry.Register(suite); err != nil {
			t.Fatal(err)
		}
	}
	benchRunBudgetFlag = 10
	benchmarkRunCmd.SetContext(t.Context())
	dir := t.TempDir()
	t.Chdir(dir)
	run := func(cmd *cobra.Command, flags map[*string]string) string {
		t.Helper()
		for flag, value := range flags {
			before := *flag
			*flag = value
			defer func() { *flag = before }()
		}
		return captureStdout(t, func() {
			if err := cmd.RunE(cmd, nil); err != nil {
				t.Error(err)
			}
		})
	}
	text := map[*string]string{&outputFormat: "text", &benchRunSuiteFlag: "billed", &benchRunModeFlag: "raw", &benchRunResultsDirFlag: dir}
	printed := run(benchmarkRunCmd, text)
	for _, row := range []string{
		`known +PASS +\$0\.5000 `, `partial +PASS +\$0\.2500\+ `, `skipped +SKIP +\$0\.0000 .*cost is unknown`,
		`Summary: 2/2 solved \(100\.0%\) .* skipped=1`,
		`Cost: \$0\.7500 recorded, and more that is unknown for 1 of 2 attempts`,
	} {
		if !regexp.MustCompile(row).MatchString(printed) {
			t.Errorf("run printed\n%s\nwant a line like %s", printed, row)
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("results = %v, %v", files, err)
	}
	namesNoDifference := func(printed string) {
		t.Helper()
		if !strings.Contains(printed, "unknown for some attempts, so not compared") || strings.Contains(printed, "cost_usd:") || strings.Contains(printed, "cost_per_solved:") {
			t.Errorf("compare printed\n%s\nwant no difference in cost", printed)
		}
	}
	printed = run(benchmarkCompareCmd, map[*string]string{&outputFormat: "text", &benchCompareBaselineFlag: files[0], &benchCompareTestFlag: files[0]})
	namesNoDifference(printed)
	if strings.Contains(printed, "per solved") {
		t.Errorf("compare printed\n%s\nwant no price per solved task", printed)
	}
	earlier, err := benchmarks.WriteResults(&benchmarks.Results{
		Suite: benchmarks.SuiteOwnJobs, RunID: "earlier", Tasks: []benchmarks.TaskResult{{TaskID: "skipped", Solved: true}, {TaskID: "known", Solved: true}},
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	printed = run(benchmarkCompareCmd, map[*string]string{&outputFormat: "text", &benchCompareBaselineFlag: earlier, &benchCompareTestFlag: files[0]})
	namesNoDifference(printed) // though the task of unknown cost is not compared
	for _, row := range []string{`Delta \(neutral on the tasks that both tried\)`, `not compared: +\[skipped\], which only the baseline tried`, `not compared: +\[partial\], which only the test tried`} {
		if !regexp.MustCompile(row).MatchString(printed) {
			t.Errorf("compare printed\n%s\nwant a line like %s", printed, row)
		}
	}
}

func TestRunPrintsWhatItCouldNotKeep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "results")
	breaks := benchmarks.FuncExecutor(func(context.Context, benchmarks.TaskSpec, benchmarks.Mode, string) (benchmarks.TaskResult, error) {
		err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600))
		return benchmarks.TaskResult{Solved: true, CostUSD: 0.5, Metadata: map[string]any{"patch": "kept.diff"}}, err
	})
	registry, command := benchmarks.DefaultRegistry, benchmarkRunCmd.Context()
	format, suite, mode, results := outputFormat, benchRunSuiteFlag, benchRunModeFlag, benchRunResultsDirFlag
	t.Cleanup(func() {
		benchmarks.DefaultRegistry = registry
		benchmarkRunCmd.SetContext(command)
		outputFormat, benchRunSuiteFlag, benchRunModeFlag, benchRunResultsDirFlag = format, suite, mode, results
	})
	benchmarks.DefaultRegistry = benchmarks.NewRegistry()
	if err := benchmarks.DefaultRegistry.Register(billedSuite{benchmarks.NewOwnJobs(billedTasks{{ID: "one"}, {ID: "two"}}, breaks)}); err != nil {
		t.Fatal(err)
	}
	benchmarkRunCmd.SetContext(t.Context())
	benchRunSuiteFlag, benchRunModeFlag, benchRunResultsDirFlag = "billed", "raw", dir
	for format, want := range map[string]string{"text": `one +PASS +\$0\.5000 `, "json": `"patch": "kept.diff"`} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		outputFormat = format
		var err error
		printed := captureStdout(t, func() { err = benchmarkRunCmd.RunE(benchmarkRunCmd, nil) })
		if err == nil || !strings.Contains(err.Error(), "results") {
			t.Errorf("%s: error = %v, want one about the results", format, err)
		}
		if !regexp.MustCompile(want).MatchString(printed) || strings.Contains(printed, "two") {
			t.Errorf("%s: run printed\n%s\nwant the first attempt alone, like %s", format, printed, want)
		}
	}
}

func TestReportCoversOneSuite(t *testing.T) {
	dir := t.TempDir()
	write := func(suite benchmarks.Suite) string {
		t.Helper()
		path, err := benchmarks.WriteResults(&benchmarks.Results{
			Suite: suite, RunID: string(suite), Model: "m",
			Tasks: []benchmarks.TaskResult{{TaskID: "job", Solved: true}},
		}, dir)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	own, other := write(benchmarks.SuiteOwnJobs), write(benchmarks.SuiteVibeBench)
	if err := benchmarkReportCmd.RunE(benchmarkReportCmd, []string{own, own}); err != nil {
		t.Error(err)
	}
	for _, args := range [][]string{{own, other}, {filepath.Join(dir, "missing.json")}} {
		if err := benchmarkReportCmd.RunE(benchmarkReportCmd, args); err == nil {
			t.Errorf("a report on %v was printed", args)
		}
	}
}
