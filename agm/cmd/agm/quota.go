package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/lock"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// Keep publication independent of the repository and session store.
func init() { rootCmd.AddCommand(newQuotaMeterCommand()) }

func newQuotaMeterCommand() *cobra.Command {
	var refresh, check, asJSON, scheduled bool
	var path, command, family string
	cmd := skipRootInit(&cobra.Command{
		Use: "quota-meter", Short: "Read the latest quota state or refresh it from CodexBar", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if scheduled {
				if !refresh || check || asJSON || family != "" {
					return errors.New("--scheduled requires --refresh without output options")
				}
				return runScheduledRefresh(cmd, path, command)
			}
			state, err := loadQuotaReading(cmd, path, command, refresh)
			if err != nil {
				return err
			}
			// At drops the samples that have run out, and they are what the
			// warning is about.
			overdue := state.RefreshWarning(time.Now())
			state = state.At(time.Now(), quota.DefaultMaxSnapshotAge)
			if err := validateReading(state, time.Now()); err != nil {
				return err
			}
			if overdue != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), overdue)
			}
			if family != "" {
				p, ok := state.Provider(family)
				if !ok {
					return fmt.Errorf("missing quota reading for %s", family)
				}
				if !p.Readable {
					return fmt.Errorf("missing quota reading for %s: %s", family, p.Reason)
				}
				state.Providers = []quota.ProviderState{p}
			}
			if err := printQuotaReading(cmd.OutOrStdout(), state, asJSON); err != nil {
				return err
			}
			if check {
				return exhaustedPlan(state)
			}
			return nil
		},
	})
	cmd.Flags().BoolVar(&scheduled, "scheduled", false, "publish only tool names, opt-outs, percentages and times with --refresh")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the published quota state as JSON")
	cmd.Flags().StringVar(&family, "family", "", "report one provider family")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "read CodexBar and publish the reading")
	cmd.Flags().BoolVar(&check, "check", false, "also exit 4 if a plan is exhausted")
	cmd.Flags().StringVar(&path, "state-file", "", "override the published quota file")
	cmd.Flags().StringVar(&command, "command", quota.DefaultCodexBarCommand, "CodexBar executable")
	return cmd
}

func quotaStatePath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	return quota.DefaultStateFilePath()
}

func loadQuotaReading(cmd *cobra.Command, path, command string, refresh bool) (*quota.State, error) {
	path, err := quotaStatePath(path)
	if err != nil {
		return nil, err
	}
	if refresh {
		state, err := refreshQuotaMeter(cmd, path, command, false)
		if err != nil {
			return nil, err
		}
		_, state.Scheduled = quota.ScheduledSince(path)
		return state, nil
	}
	state, err := quota.ReadStateFile(path)
	if errors.Is(err, quota.ErrNoStateFile) {
		return nil, fmt.Errorf("missing quota reading at %s, run agm quota-meter --refresh", path)
	}
	return state, err
}

func runScheduledRefresh(cmd *cobra.Command, path, command string) error {
	path, err := quotaStatePath(path)
	if err != nil {
		return err
	}
	// Never send arbitrary source strings to the scheduler or journal.
	if _, err := refreshQuotaMeter(cmd, path, command, true); err != nil {
		return errors.New("scheduled quota refresh failed (missing, stale, older or unusable reading, or publication error). Check agm quota-meter")
	}
	// Warn about what was stored. The dashboard can also hold plans that the
	// compact file leaves out.
	state, err := quota.ReadStateFile(path)
	if err != nil {
		return errors.New("scheduled quota refresh failed (its reading can't be read back). Check agm quota-meter")
	}
	state.Scheduled = true
	if msg := state.RefreshWarning(time.Now()); msg != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), msg)
	}
	return nil
}

func printQuotaReading(out io.Writer, state *quota.State, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(state)
	}
	for _, p := range state.Providers {
		switch {
		case p.Readable:
			fmt.Fprintf(out, "%s: %.1f%% left (%s)\n", planName(p), p.RemainingPercent, p.BreakerState)
		case p.Availability != string(quota.AvailabilityDisabled):
			fmt.Fprintf(out, "%s: no reading (%s)\n", planName(p), p.Reason)
		}
	}
	return nil
}

// planName adds the source, which tells apart the plans that feed one family.
func planName(p quota.ProviderState) string {
	if p.SourceID == "" || p.SourceID == p.Family {
		return p.Family
	}
	return fmt.Sprintf("%s (%s)", p.Family, p.SourceID)
}

func exhaustedPlan(state *quota.State) error {
	for _, p := range state.Providers {
		if p.BreakerState == string(quota.BreakerOpen) {
			return &exitError{code: ExitStateConflict, msg: fmt.Sprintf("%s quota exhausted: %s", planName(p), p.Reason)}
		}
	}
	return nil
}

func refreshQuotaMeter(cmd *cobra.Command, path, command string, scheduled bool) (*quota.State, error) {
	// A single private snapshot feeds both policy and breaker. Do not start
	// background refreshes or hold the publication lock during network I/O.
	meter := quota.New(quota.Options{Reader: quota.CodexBarReader{Command: command, SkipPace: scheduled}, RefreshInterval: -1})
	snapshot, err := meter.Refresh(cmd.Context())
	if err != nil {
		return nil, fmt.Errorf("missing quota reading: %w", err)
	}
	if !quota.MeetsMinCodexBarVersion(snapshot.SourceVersion) {
		return nil, fmt.Errorf("CodexBar version %q missing or below %s", snapshot.SourceVersion, quota.MinAuditedCodexBarVersion)
	}
	state := quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), time.Now())
	if scheduled {
		err = publishQuotaWith(path, state, quota.WriteScheduledState)
	} else {
		err = publishQuotaReading(path, state)
	}
	if err != nil {
		return nil, err
	}
	return state, nil
}

// validateReading accepts a usable plan or an explicit source opt-out. The
// others stay in the file marked unreadable, which every consumer treats as
// unknown. Refusing the whole reading instead would let one signed-out plan
// switch the guardrail off for the plans that do have a number.
func validateReading(s *quota.State, now time.Time) error {
	if s.GeneratedAt.IsZero() || len(s.Providers) == 0 {
		return errors.New("missing quota reading or generation time")
	}
	if s.GeneratedAt.After(now) {
		return errors.New("quota reading is dated in the future")
	}
	if s.Age(now) > quota.DefaultMaxSnapshotAge {
		return fmt.Errorf("stale quota reading from %s", s.GeneratedAt)
	}
	first := errors.New("missing usable quota readings")
	found := false
	for _, p := range s.Providers {
		if p.Availability == string(quota.AvailabilityDisabled) && p.SourceID != "" {
			// The last enabled source can be turned off, too.
			return nil
		}
		err := validateProvider(p, now)
		if err == nil {
			return nil
		}
		if !found {
			first, found = err, true
		}
	}
	return first
}

func validateProvider(p quota.ProviderState, now time.Time) error {
	switch {
	case !p.UpdatedAt.IsZero() && now.Sub(p.UpdatedAt) > quota.DefaultMaxSnapshotAge:
		return fmt.Errorf("stale quota reading for %s", p.Family)
	case p.UpdatedAt.After(now):
		return fmt.Errorf("quota reading for %s is dated in the future", p.Family)
	case !p.Readable || p.RoutingClass == "" || p.RoutingClass == string(quota.ClassUnknown):
		return fmt.Errorf("missing usable quota reading for %s: %s", p.Family, p.Reason)
	}
	return nil
}

func publishQuotaReading(path string, next *quota.State) error {
	return publishQuotaWith(path, next, quota.WriteStateFile)
}

// Manual and scheduled writers share one stable sibling lock across renames.
// Source time, never process start or write time, decides which sample wins.
func publishQuotaWith(path string, next *quota.State, write func(string, *quota.State) error) error {
	fl, err := lock.New(path + ".lock")
	if err != nil {
		return err
	}
	defer fl.Unlock()
	if err := fl.Lock(); err != nil {
		return err
	}
	now := time.Now()
	// Settle what still counts before asking whether anything does. A plan that
	// ran out on the way here, or has an impossible date, is no reading, and
	// with nothing else in it next must not replace what is there.
	*next = *next.At(now, quota.DefaultMaxSnapshotAge)
	if err := validateReading(next, now); err != nil {
		return err
	}
	// A file this build can't parse holds nothing worth protecting. Refusing to
	// replace it would leave the guardrail off until someone deleted it by hand.
	// The same goes for one dated in the future, left by a clock that was wrong.
	if prev, err := quota.ReadStateFile(path); err == nil && !prev.GeneratedAt.After(now) {
		if next.GeneratedAt.Before(prev.GeneratedAt) {
			return errors.New("refusing to publish an older quota reading")
		}
		keepEarlierPlans(prev, next, now)
	}
	return write(path, next)
}

// keepEarlierPlans carries a published entry over into next when the new one
// from the same source says less about its plan. Each entry is settled on its
// own, so one that can't be read never holds back a newer reading of the others,
// and only the source that ran out can say that it has room again. A carried
// entry keeps its sample time and runs out when that sample would have.
func keepEarlierPlans(prev, next *quota.State, now time.Time) {
	for _, old := range prev.At(now, quota.DefaultMaxSnapshotAge).Providers {
		// A disabled source may omit its partner windows altogether. Its
		// opt-out applies to both budgets, even when only one row remains.
		if old.SourceID != "" && slices.ContainsFunc(next.Providers, func(p quota.ProviderState) bool {
			return p.SourceID == old.SourceID && p.Availability == string(quota.AvailabilityDisabled)
		}) {
			continue
		}
		if old.UpdatedAt.IsZero() {
			old.UpdatedAt = prev.GeneratedAt
		}
		i := slices.IndexFunc(next.Providers, func(p quota.ProviderState) bool {
			return p.Family == old.Family && p.SourceID == old.SourceID
		})
		switch {
		case !old.Readable:
		case i >= 0:
			if earlierStands(old, next.Providers[i]) {
				next.Providers[i] = old
			}
		case old.BreakerState == string(quota.BreakerOpen):
			next.Providers = append(next.Providers, old)
		}
	}
}

// Local reads only, including when tmux polls between session launches.
func localQuotaState() *quota.State {
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		return nil
	}
	state, err := quota.ReadStateFile(path)
	if since, scheduled := quota.ScheduledSince(path); err != nil && scheduled {
		// The job is installed and has published nothing readable, so what is
		// overdue counts from the install.
		return &quota.State{Scheduled: true, GeneratedAt: since}
	}
	return state
}

func warnQuotaRefresh(cmd *cobra.Command) {
	if state := localQuotaState(); state != nil {
		if msg := state.RefreshWarning(time.Now()); msg != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), msg)
		}
	}
}

// earlierStands reports whether a readable published entry outranks a new one
// from the same source.
func earlierStands(old, p quota.ProviderState) bool {
	exhausted := old.BreakerState == string(quota.BreakerOpen)
	if !p.Readable {
		// A failed read must not lift a fresh exhaustion. A plan that had room
		// only turns unknown, which admits work either way.
		return exhausted
	}
	if p.UpdatedAt.Before(old.UpdatedAt) {
		return true
	}
	return p.UpdatedAt.Equal(old.UpdatedAt) && exhausted && p.BreakerState != old.BreakerState
}
