// Command ci-trend reports whether a repository's CI is getting slower, dearer,
// or badly timed.
//
// It is a sibling of cmd/gate-health and shares its contract: read only, exit
// 0 healthy / 1 degraded / 2 down / 3 usage, and --json. gate-health and the
// main-health watchdog see checks that fail. ci-trend sees the ones that pass
// more slowly than they used to, never start, or throw their work away.
//
// Usage:
//
//	ci-trend --data runs.json [--as-of 2026-07-25T00:00:00Z] [--json]
//
// --as-of judges a past moment, which is how the limits were tested.
//
// Exit codes:
//
//	0  healthy  - nothing got worse
//	1  degraded - at least one finding
//	2  down     - the saved runs could not be read
//	3  usage    - bad flags
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/citrend"
)

const (
	exitHealthy  = 0
	exitDegraded = 1
	exitDown     = 2
	exitUsage    = 3
)

// repoReport is one repository's part of the --json output.
type repoReport struct {
	Repo string `json:"repo"`
	citrend.Report
}

type report struct {
	CheckedAt time.Time    `json:"checked_at"`
	Status    string       `json:"status"`
	Repos     []repoReport `json:"repos"`
	Error     string       `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ci-trend", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "read saved runs from this file")
	asOf := fs.String("as-of", "", "judge this moment (RFC 3339) instead of the one saved with the runs")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitHealthy
		}
		return exitUsage
	}
	now, err := checkFlags(*data, *asOf, fs.NArg())
	if err != nil {
		fmt.Fprintln(stderr, "ci-trend:", err)
		return exitUsage
	}

	in, err := load(*data)
	out := report{CheckedAt: now, Status: "healthy"}
	if err != nil {
		out.Status, out.Error = "down", err.Error()
		return emit(out, *asJSON, stdout, stderr, exitDown)
	}
	if *asOf != "" {
		in.Disabled = nil // only the list of the saved moment is known
	}
	if *asOf != "" || in.Now.IsZero() {
		in.Now = now
	}
	out.CheckedAt = in.Now
	rep := citrend.Evaluate(in, citrend.DefaultConfig())
	out.Repos = append(out.Repos, repoReport{Repo: in.Repo, Report: rep})
	code := exitHealthy
	if len(rep.Findings) > 0 {
		out.Status, code = "degraded", exitDegraded
	}
	return emit(out, *asJSON, stdout, stderr, code)
}

func checkFlags(data, asOf string, extra int) (time.Time, error) {
	now := time.Now().UTC()
	if extra > 0 {
		return now, errors.New("unexpected arguments")
	}
	if data == "" {
		return now, errors.New("give --data")
	}
	if asOf != "" {
		t, err := time.Parse(time.RFC3339, asOf)
		if err != nil {
			return now, fmt.Errorf("--as-of: %w", err)
		}
		now = t.UTC()
	}
	return now, nil
}

func load(data string) (citrend.Input, error) {
	body, err := os.ReadFile(data) // #nosec G304 -- the operator names the file
	if err != nil {
		return citrend.Input{}, err
	}
	var in citrend.Input
	if err := json.Unmarshal(body, &in); err != nil {
		return citrend.Input{}, fmt.Errorf("%s: %w", data, err)
	}
	return in, nil
}

func emit(r report, asJSON bool, stdout, stderr io.Writer, code int) int {
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			fmt.Fprintln(stderr, "ci-trend:", err)
			return exitDown
		}
		return code
	}
	fmt.Fprint(stdout, text(r))
	return code
}

func text(r report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ci-trend: %s\n", strings.ToUpper(r.Status))
	if r.Error != "" {
		fmt.Fprintf(&b, "  %s\n", r.Error)
	}
	for _, repo := range r.Repos {
		fmt.Fprintf(&b, "%s: %d findings\n", repo.Repo, len(repo.Findings))
		for _, f := range repo.Findings {
			fmt.Fprintf(&b, "  [%s] %s: %s", f.Kind, strings.TrimPrefix(f.Workflow, ".github/workflows/"), f.Summary)
			if f.Example != 0 {
				fmt.Fprintf(&b, " (run %d)", f.Example)
			}
			fmt.Fprintf(&b, "\n      next: %s\n", f.Next)
		}
	}
	return b.String()
}
