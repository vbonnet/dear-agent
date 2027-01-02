// Command ci-trend reports whether CI is getting slower, dearer, or badly
// timed, in one repository or several.
//
// It is a sibling of cmd/gate-health and shares its contract: read only, exit
// 0 healthy / 1 degraded / 2 down / 3 usage, and --json. gate-health and the
// main-health watchdog see checks that fail. ci-trend sees the ones that pass
// more slowly than they used to, never start, or throw their work away.
//
// Which repositories to watch is private, and so is a private repository's
// report. The list lives in a config file outside this public repository, and
// the command refuses to report on a private repository in a GitHub Actions log.
//
// Usage:
//
//	ci-trend --config ci-trend.json [--as-of ...] [--json]
//	ci-trend --repo owner/name[,owner/name...] [--as-of 2026-07-25T00:00:00Z] [--included-minutes 2000] [--json]
//	ci-trend --data runs.json [--as-of ...] [--json]
//
// --as-of judges a past moment, from GitHub or from saved runs, which is how
// the limits were tested.
//
// Exit codes:
//
//	0  healthy  - nothing got worse
//	1  degraded - at least one finding
//	2  down     - GitHub or the saved runs could not be read
//	3  usage    - bad flags
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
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
	MissedRuns int `json:"missed_runs,omitempty"`
}

// config is the --config file. It never belongs in this repository:
//
//	{"repos": ["owner/name", "owner/other"], "included_minutes": 2000}
type config struct {
	Repos           []string `json:"repos"`
	IncludedMinutes float64  `json:"included_minutes"`
}

type report struct {
	CheckedAt time.Time         `json:"checked_at"`
	Status    string            `json:"status"`
	Repos     []repoReport      `json:"repos"`
	Usage     []citrend.Usage   `json:"private_usage,omitempty"`
	Account   []citrend.Finding `json:"account,omitempty"`
	Error     string            `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, ghGet)) }

func run(args []string, stdout, stderr io.Writer, get getFunc) int {
	fs := flag.NewFlagSet("ci-trend", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repos := fs.String("repo", "", "repositories in owner/name form, separated by commas")
	configPath := fs.String("config", "", "read the repositories and the included minutes from this JSON file")
	data := fs.String("data", "", "read saved runs from this file instead of GitHub")
	asOf := fs.String("as-of", "", "judge this moment (RFC 3339) instead of now")
	var included *float64
	fs.Func("included-minutes", "Linux minutes the account includes a month for private repositories, instead of the config file's; 0 skips that check", func(value string) error {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return errors.New("expected a finite, nonnegative number")
		}
		included = &n
		return nil
	})
	asJSON := fs.Bool("json", false, "print the report as JSON")
	timeout := fs.Duration("timeout", 5*time.Minute, "overall time limit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitHealthy
		}
		return exitUsage
	}
	watch, now, err := checkFlags(*repos, *configPath, *data, *asOf, fs.NArg())
	if err == nil && included != nil {
		watch.IncludedMinutes = *included
	}
	if err != nil {
		fmt.Fprintln(stderr, "ci-trend:", err)
		return exitUsage
	}

	if *timeout <= 0 {
		fmt.Fprintln(stderr, "ci-trend: --timeout must be positive")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	inputs, err := load(ctx, watch.Repos, *data, fetcher{
		get: once(get), now: now, cfg: citrend.DefaultConfig(),
		past: *asOf != "", publicLog: os.Getenv("GITHUB_ACTIONS") == "true",
	})
	if errors.Is(err, errPrivate) {
		fmt.Fprintln(stderr, "ci-trend:", err)
		return exitUsage
	}
	out := report{CheckedAt: now, Status: "healthy"}
	if err != nil {
		out.Status, out.Error = "down", err.Error()
		return emit(out, *asJSON, stdout, stderr, exitDown)
	}
	code := out.judge(inputs, *asOf != "", watch.IncludedMinutes)
	return emit(out, *asJSON, stdout, stderr, code)
}

// judge fills in the report and returns the exit code for it.
func (out *report) judge(inputs []fetched, past bool, included float64) int {
	findings := 0
	for _, in := range inputs {
		if past {
			in.input.Disabled = nil // only today's list is known
		}
		if past || in.input.Now.IsZero() {
			in.input.Now = out.CheckedAt
		}
		out.CheckedAt = in.input.Now // saved runs carry their own moment
		rep := citrend.Evaluate(in.input, citrend.DefaultConfig())
		findings += len(rep.Findings)
		out.Repos = append(out.Repos, repoReport{Repo: in.input.Repo, Report: rep, MissedRuns: in.missed})
		if in.private {
			in.used.Repo = in.input.Repo
			out.Usage = append(out.Usage, in.used)
		}
	}
	if f, ok := citrend.Allowance(out.Usage, out.CheckedAt, included); ok {
		out.Account = append(out.Account, f)
		findings++
	}
	if findings == 0 {
		return exitHealthy
	}
	out.Status = "degraded"
	return exitDegraded
}

func checkFlags(repos, configPath, data, asOf string, extra int) (config, time.Time, error) {
	now := time.Now().UTC()
	if extra > 0 {
		return config{}, now, errors.New("unexpected arguments")
	}
	sources := 0
	for _, s := range []string{repos, configPath, data} {
		if s != "" {
			sources++
		}
	}
	if sources != 1 {
		return config{}, now, errors.New("give one of --repo, --config, or --data")
	}
	if asOf != "" {
		t, err := time.Parse(time.RFC3339, asOf)
		if err != nil {
			return config{}, now, fmt.Errorf("--as-of: %w", err)
		}
		now = t.UTC()
	}
	watch, err := repositories(repos, configPath)
	return watch, now, err
}

func repositories(repos, configPath string) (config, error) {
	var watch config
	switch {
	case repos != "":
		watch.Repos = strings.Split(repos, ",")
	case configPath != "":
		body, err := os.ReadFile(configPath) // #nosec G304 -- the operator names the file
		if err != nil {
			return config{}, fmt.Errorf("--config: %w", err)
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields() // a misspelled key would silently watch less
		if err := dec.Decode(&watch); err != nil {
			return config{}, fmt.Errorf("--config: %w", err)
		}
		if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
			return config{}, errors.New("--config: unexpected data after the configuration")
		}
		if watch.IncludedMinutes < 0 {
			return config{}, errors.New("--config: included_minutes cannot be negative")
		}
		if len(watch.Repos) == 0 {
			return config{}, errors.New("--config: it lists no repos")
		}
	}
	// Repository names are case-insensitive. Keep the first spelling and
	// order, and charge the account only once for each repository.
	seen := make(map[string]bool, len(watch.Repos))
	unique := watch.Repos[:0]
	for _, n := range watch.Repos {
		owner, name, ok := strings.Cut(n, "/")
		if !ok || !literalRepositoryPart(owner) || !literalRepositoryPart(name) {
			return config{}, fmt.Errorf("%q is not owner/name", n)
		}
		key := strings.ToLower(n)
		if !seen[key] {
			seen[key] = true
			unique = append(unique, n)
		}
	}
	watch.Repos = unique
	return watch, nil
}

func literalRepositoryPart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, " /?#%")
}

func load(ctx context.Context, names []string, data string, f fetcher) ([]fetched, error) {
	if data != "" {
		body, err := os.ReadFile(data) // #nosec G304 -- the operator names the file
		if err != nil {
			return nil, err
		}
		var in citrend.Input
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, fmt.Errorf("%s: %w", data, err)
		}
		return []fetched{{input: in}}, nil
	}
	out := make([]fetched, 0, len(names))
	for _, name := range names {
		got, err := f.repo(ctx, name)
		if err != nil {
			return nil, err
		}
		// Runs that the deadline cut off look like runs that could not be read.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("reading GitHub took too long: %w", err)
		}
		// With most runs unread, silence would mean nothing.
		if withJobs(got.input.Runs) < got.missed {
			return nil, fmt.Errorf("%s: could not read the jobs of %s", name, runCount(got.missed))
		}
		out = append(out, got)
	}
	return out, nil
}

func runCount(n int) string {
	if n == 1 {
		return "1 run"
	}
	return fmt.Sprintf("%d runs", n)
}

func withJobs(runs []citrend.Run) int {
	n := 0
	for _, r := range runs {
		if r.Jobs != nil {
			n++
		}
	}
	return n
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
	write := func(f citrend.Finding) {
		fmt.Fprintf(&b, "  [%s] %s: %s", f.Kind, strings.TrimPrefix(f.Workflow, ".github/workflows/"), f.Summary)
		if f.Example != 0 {
			fmt.Fprintf(&b, " (run %d)", f.Example)
		}
		fmt.Fprintf(&b, "\n      next: %s\n", f.Next)
	}
	for _, f := range r.Account {
		f.Workflow = "private repositories"
		write(f)
	}
	for _, repo := range r.Repos {
		fmt.Fprintf(&b, "%s: %d findings\n", repo.Repo, len(repo.Findings))
		for _, f := range repo.Findings {
			write(f)
		}
		if repo.MissedRuns > 0 {
			fmt.Fprintf(&b, "  the jobs of %s could not be read\n", runCount(repo.MissedRuns))
		}
	}
	return b.String()
}
