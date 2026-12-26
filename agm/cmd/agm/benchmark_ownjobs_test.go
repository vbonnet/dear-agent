package main

import (
	"path/filepath"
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
		"no model":       {[]string{"--budget=5"}, "--model"},
		"no budget":      {[]string{"--model=m"}, "--budget"},
		"zero budget":    {[]string{"--model=m", "--budget=0"}, "--budget"},
		"dear-agent":     {[]string{"--model=m", "--budget=5", "--mode=dear-agent"}, "no dear-agent mode"},
		"half a rate":    {[]string{"--model=m", "--budget=5", "--rate=1,2"}, "--rate"},
		"unknown job":    {[]string{"--harness=nothing", "--only=nope", "--repo=../../.."}, "nope"},
		"no jobs folder": {[]string{"--harness=nothing", "--repo=" + t.TempDir()}, "own-jobs"},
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
