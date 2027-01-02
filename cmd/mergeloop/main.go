// Command mergeloop is the Ralph Wiggum persistent PR-merge loop (ADR-029): it
// drives every open PR toward MERGED with zero human mechanics — rebasing
// behind branches, spawning agents to fix CI failures and resolve conflicts,
// and delegating the squash-merge to the vetted safe-merge wrapper. The human
// is escalated to only for genuine policy blocks (docs/policies/autonomous-merge.ai.md).
//
// Modes:
//
//	mergeloop tick   one idempotent pass over all open PRs (run by launchd/cron)
//	mergeloop run    persistent daemon: tick, sleep --interval, repeat (Ctrl-C to stop)
//
// Usage:
//
//	mergeloop tick [--repo owner/name] [--cap N] [--max-attempts N] [--dry-run] [--enable-agents]
//	               [--rebase-cooldown D] [--rebase-failure-backoff D]
//	               [--max-updates-in-flight N]
//	               [--max-merges-per-tick N]
//	               [--pause-file PATH] [--pause-label NAME] [--pause-variable NAME]
//
// Kill switch: the loop does nothing while the pause file exists (default
// $DEAR_AGENT_STATE_DIR/mergeloop.paused), while the label mergeloop-paused is
// on any open issue or pull request, or while the repo Actions variable
// MERGELOOP_PAUSED is true. If a switch cannot be read, the tick fails closed.
// A cloud session cannot read the variable: docs/cloud-sessions.md.
//
// The loop also does nothing while a check of the default branch fails, until
// that check passes there again. Merge the fix with safe-merge.
//
//	mergeloop run  [--interval 10m] [...same flags]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/telemetry"
	"github.com/vbonnet/dear-agent/pkg/otelsetup"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "\nmergeloop: %v\n", err)
		os.Exit(1)
	}
}

type options struct {
	mode               string
	repo               string
	interval           time.Duration
	cap                int
	rebaseCooldown     time.Duration
	rebaseFailBack     time.Duration
	ciPendingThreshold time.Duration
	maxAttempts        int
	stallThreshold     time.Duration
	dryRun             bool
	enableAgents       bool
	agentHarness       string
	agentModel         string

	maxUpdates       int
	maxMergesPerTick int
	pauseFile        string
	pauseLabel       string
	pauseVariable    string
	requireReviews   bool
}

func run(argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("usage: mergeloop <tick|run> [flags] (run `mergeloop tick -h` for flags)")
	}
	mode := argv[0]
	if mode == "-h" || mode == "--help" {
		fmt.Println("mergeloop <tick|run|threads> [flags] — persistent PR-merge loop (ADR-029)")
		fmt.Println("  tick     one idempotent pass over all open PRs")
		fmt.Println("  run      daemon: tick, sleep --interval, repeat")
		fmt.Println("  threads  read-only: show how one PR's review threads classify")
		return nil
	}
	if mode == "threads" {
		return runThreadsReport(argv[1:])
	}
	if mode != "tick" && mode != "run" {
		return fmt.Errorf("unknown mode %q (want tick, run, or threads)", mode)
	}

	opts := options{mode: mode}
	fs := newMergeLoopFlagSet(mode, &opts)
	if err := fs.Parse(argv[1:]); err != nil {
		return err
	}

	repo := opts.repo
	if repo == "" {
		var err error
		repo, err = detectRepo()
		if err != nil {
			return fmt.Errorf("cannot detect repo: %w (pass --repo owner/name)", err)
		}
	}

	defer initTelemetry()()

	driver, err := newDriver(repo, opts)
	if err != nil {
		return err
	}

	switch opts.mode {
	case "tick":
		return doTick(context.Background(), driver, repo)
	case "run":
		return doRun(driver, repo, opts.interval)
	}
	return nil
}

// initTelemetry starts the tracer (spans) and meter (metrics) and returns the
// function that flushes them. Both degrade to no-ops when no OTLP endpoint is
// configured, so this is always safe to call.
func initTelemetry() (shutdown func()) {
	shutdownTracer := otelsetup.InitTracer("mergeloop")
	_, meterErr := telemetry.InitMeter("mergeloop")
	return func() {
		// Meter first, then tracer: the order the deferred calls ran in before.
		if meterErr == nil {
			if err := telemetry.Shutdown(context.Background()); err != nil {
				fmt.Fprintf(os.Stderr, "mergeloop: meter shutdown: %v\n", err)
			}
		}
		if err := shutdownTracer(context.Background()); err != nil {
			fmt.Fprintf(os.Stderr, "mergeloop: tracer shutdown: %v\n", err)
		}
	}
}

// newDriver loads the repo-scoped tracker and assembles the driver with its real
// gh/safe-* adapters and kill switches.
func newDriver(repo string, opts options) (*mergeloop.Driver, error) {
	tracker, err := mergeloop.LoadTracker(repo, "")
	if err != nil {
		return nil, fmt.Errorf("loading tracker: %w", err)
	}

	policy := mergeloop.NewPolicy()
	policy.MaxAgentAttempts = opts.maxAttempts

	deps := mergeloop.Deps{
		Lister:  &ghLister{},
		Rebaser: &safeRebaser{dryRun: opts.dryRun},
		Merger:  &safeMerger{dryRun: opts.dryRun},
		Spawner: &agmSpawner{
			dryRun: opts.dryRun, enabled: opts.enableAgents,
			harness: opts.agentHarness, model: opts.agentModel,
		},
		// Threads clears the GREEN→MERGE blocker: bot review threads (Gemini)
		// left unresolved trip required_conversation_resolution even when CI is
		// green. The driver resolves them just before the merge attempt.
		Threads: &ghThreadResolver{dryRun: opts.dryRun},
		Metrics: mergeloop.NewMetrics(),
	}

	if opts.requireReviews {
		deps.Reviews = ghReviewGate{}
	}

	variablePause := newRepoVariablePause(repo, opts.pauseVariable)
	if opts.pauseLabel != "" {
		variablePause.others = append(variablePause.others, fmt.Sprintf("the label %q", opts.pauseLabel))
	}
	if opts.pauseFile != "" {
		variablePause.others = append(variablePause.others, "the pause file "+opts.pauseFile)
	}

	return &mergeloop.Driver{
		Repo:                 repo,
		Policy:               policy,
		Tracker:              tracker,
		Deps:                 deps,
		Cap:                  opts.cap,
		DryRun:               opts.dryRun,
		StallThreshold:       opts.stallThreshold,
		RebaseCooldown:       opts.rebaseCooldown,
		RebaseFailureBackoff: opts.rebaseFailBack,
		CIPendingThreshold:   opts.ciPendingThreshold,
		MaxUpdatesInFlight:   opts.maxUpdates,

		Pause: mergeloop.AnyPause{
			mergeloop.FilePause{Path: opts.pauseFile},
			newRepoLabelPause(repo, opts.pauseLabel),
			variablePause,
			newBrokenMainPause(repo),
		},
		MaxMergesPerTick: opts.maxMergesPerTick,
	}, nil
}

func newMergeLoopFlagSet(mode string, opts *options) *flag.FlagSet {
	fs := flag.NewFlagSet("mergeloop "+mode, flag.ContinueOnError)
	fs.StringVar(&opts.repo, "repo", "", "GitHub repo owner/name (auto-detected if empty)")
	fs.DurationVar(&opts.interval, "interval", 10*time.Minute, "run mode: delay between ticks")
	fs.IntVar(&opts.cap, "cap", mergeloop.DefaultCap, "backpressure: skip the tick above this many open PRs")
	fs.IntVar(&opts.maxAttempts, "max-attempts", mergeloop.DefaultMaxAgentAttempts, "max agent fix attempts per PR before escalation")
	fs.DurationVar(&opts.stallThreshold, "stall-threshold", time.Hour, "a PR actionable but untouched longer than this is counted as stalled")
	fs.DurationVar(&opts.rebaseFailBack, "rebase-failure-backoff", mergeloop.DefaultRebaseFailureBackoff, "wait before retrying a failed rebase; doubles per consecutive failure, capped at 8x (0 disables)")
	fs.DurationVar(&opts.rebaseCooldown, "rebase-cooldown", mergeloop.DefaultRebaseCooldown, "minimum rebase delay per PR (0 disables timer). Pending CI can hold a slot up to 2h from update or this delay if longer")
	fs.DurationVar(&opts.ciPendingThreshold, "ci-pending-threshold", mergeloop.DefaultCIPendingThreshold, "escalate a PR whose required CI has been pending longer than this in one wait (0 disables)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "classify and report; perform no rebases/merges/spawns")
	fs.BoolVar(&opts.enableAgents, "enable-agents", false, "spawn AGM agents to fix CI/conflicts; off → defer those PRs")
	fs.StringVar(&opts.agentHarness, "agent-harness", "claude-code", "AGM harness for repair agents")
	fs.StringVar(&opts.agentModel, "agent-model", "", "optional AGM model or model-family alias for repair agents")
	fs.IntVar(&opts.maxUpdates, "max-updates-in-flight", mergeloop.DefaultMaxUpdatesInFlight, "behind PRs kept up to date at a time, least recently updated first; the rest wait their turn (0 = no cap)")
	fs.IntVar(&opts.maxMergesPerTick, "max-merges-per-tick", mergeloop.DefaultMaxMergesPerTick, "merges started per tick; further green PRs wait for the next tick (0 = no cap)")
	fs.BoolVar(&opts.requireReviews, "require-reviews", false, "merge only when a clean Codex and a clean Gemini review cover the pull request's current code")
	fs.StringVar(&opts.pauseFile, "pause-file", mergeloop.DefaultPauseFile(), "kill switch: while this file exists the loop does nothing (empty disables)")
	fs.StringVar(&opts.pauseLabel, "pause-label", DefaultPauseLabel, "kill switch: label that pauses the loop while it is on any open issue or pull request (empty disables)")
	fs.StringVar(&opts.pauseVariable, "pause-variable", DefaultPauseVariable, "kill switch: repo Actions variable that pauses the loop when true (empty disables)")
	return fs
}

func doTick(ctx context.Context, d *mergeloop.Driver, repo string) error {
	start := time.Now()
	res, err := d.Tick(ctx)
	if err != nil {
		return err
	}
	printSummary(repo, res, time.Since(start))
	return nil
}

func doRun(d *mergeloop.Driver, repo string, interval time.Duration) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Printf("mergeloop run: %s every %s (Ctrl-C to stop)\n", repo, interval)
	for {
		res, err := d.Tick(ctx)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Println("\nmergeloop: shutting down")
				return nil
			}
			fmt.Fprintf(os.Stderr, "mergeloop tick error: %v\n", err)
		} else {
			printSummary(repo, res, 0)
		}
		select {
		case <-ctx.Done():
			fmt.Println("\nmergeloop: shutting down")
			return nil
		case <-time.After(interval):
		}
	}
}

func printSummary(repo string, res mergeloop.TickResult, dur time.Duration) {
	fmt.Println(summary(repo, res, dur))
}

func summary(repo string, res mergeloop.TickResult, dur time.Duration) string {
	// Paused before it listed anything, the pass did nothing. Paused right
	// before a merge, it may have acted, so its counts are still reported.
	if res.Paused && res.OpenPRs == 0 {
		return fmt.Sprintf("mergeloop %s: PAUSED (%s), no action taken", repo, res.PauseReason)
	}
	line := fmt.Sprintf("mergeloop %s: %d open | merged=%d rebased=%d agents=%d escalated=%d stalled=%d skipped=%d",
		repo, res.OpenPRs, res.Merged, res.Rebased, res.AgentsSpawn, res.Escalated, res.Stalled, res.Skipped)
	if res.Paused {
		line += fmt.Sprintf(" | PAUSED before the next merge (%s)", res.PauseReason)
	}
	if dur > 0 {
		line += fmt.Sprintf(" (%s)", dur.Round(time.Millisecond))
	}
	return line
}
