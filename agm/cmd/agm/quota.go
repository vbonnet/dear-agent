package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/lock"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// Keep publication independent of the repository and session store.
func init() { rootCmd.AddCommand(newQuotaMeterCommand()) }

func newQuotaMeterCommand() *cobra.Command {
	var refresh, check, asJSON bool
	var path, command, family string
	cmd := skipRootInit(&cobra.Command{
		Use: "quota-meter", Short: "Read the latest quota state or refresh it from CodexBar", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			state, err := loadQuotaReading(cmd, path, command, refresh)
			if err != nil {
				return err
			}
			if err := validateReading(state, time.Now()); err != nil {
				return err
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
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the published quota state as JSON")
	cmd.Flags().StringVar(&family, "family", "", "report one provider family")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "read CodexBar and publish the reading")
	cmd.Flags().BoolVar(&check, "check", false, "also exit 4 if a plan is exhausted")
	cmd.Flags().StringVar(&path, "state-file", "", "override the published quota file")
	cmd.Flags().StringVar(&command, "command", quota.DefaultCodexBarCommand, "CodexBar executable")
	return cmd
}

func loadQuotaReading(cmd *cobra.Command, path, command string, refresh bool) (*quota.State, error) {
	if path == "" {
		var err error
		if path, err = quota.DefaultStateFilePath(); err != nil {
			return nil, err
		}
	}
	if refresh {
		return refreshQuotaMeter(cmd, path, command)
	}
	state, err := quota.ReadStateFile(path)
	if errors.Is(err, quota.ErrNoStateFile) {
		return nil, fmt.Errorf("missing quota reading at %s, run agm quota-meter --refresh", path)
	}
	return state, err
}

func printQuotaReading(out io.Writer, state *quota.State, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(state)
	}
	for _, p := range state.Providers {
		switch {
		case p.Readable:
			fmt.Fprintf(out, "%s: %.1f%% left (%s)\n", p.Family, p.RemainingPercent, p.BreakerState)
		case p.Availability != string(quota.AvailabilityDisabled):
			fmt.Fprintf(out, "%s: no reading (%s)\n", p.Family, p.Reason)
		}
	}
	return nil
}

func exhaustedPlan(state *quota.State) error {
	for _, p := range state.Providers {
		if p.BreakerState == string(quota.BreakerOpen) {
			return &exitError{code: ExitStateConflict, msg: fmt.Sprintf("%s quota exhausted: %s", p.Family, p.Reason)}
		}
	}
	return nil
}

func refreshQuotaMeter(cmd *cobra.Command, path, command string) (*quota.State, error) {
	// A single private snapshot feeds both policy and breaker. Do not start
	// background refreshes or hold the publication lock during network I/O.
	meter := quota.New(quota.Options{Reader: quota.CodexBarReader{Command: command}, RefreshInterval: -1})
	snapshot, err := meter.Refresh(cmd.Context())
	if err != nil {
		return nil, fmt.Errorf("missing quota reading: %w", err)
	}
	if !quota.MeetsMinCodexBarVersion(snapshot.SourceVersion) {
		return nil, fmt.Errorf("CodexBar version %q missing or below %s", snapshot.SourceVersion, quota.MinAuditedCodexBarVersion)
	}
	state := quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), time.Now())
	if err := publishQuotaReading(path, state); err != nil {
		return nil, err
	}
	return state, nil
}

// validateReading accepts a reading as soon as one plan in it is usable. The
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
		if p.Availability == string(quota.AvailabilityDisabled) {
			continue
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

// Lock a stable sibling, since rename changes the state file's inode.
// Source time, never process start or write time, decides which sample wins.
func publishQuotaReading(path string, next *quota.State) error {
	fl, err := lock.New(path + ".lock")
	if err != nil {
		return err
	}
	defer fl.Unlock()
	if err := fl.Lock(); err != nil {
		return err
	}
	if err := validateReading(next, time.Now()); err != nil {
		return err
	}
	// A file this build can't parse holds nothing worth protecting. Refusing to
	// replace it would leave the guardrail off until someone deleted it by hand.
	if prev, err := quota.ReadStateFile(path); err == nil {
		if err := checkSuccession(prev, next, time.Now()); err != nil {
			return err
		}
	}
	return quota.WriteStateFile(path, next)
}

// checkSuccession reports why next may not replace prev, or nil when it may.
func checkSuccession(prev, next *quota.State, now time.Time) error {
	if next.GeneratedAt.Before(prev.GeneratedAt) {
		return errors.New("refusing to publish an older quota reading")
	}
	for _, old := range prev.Providers {
		exhausted := old.BreakerState == string(quota.BreakerOpen)
		p, ok := next.Provider(old.Family)
		if !ok || !p.Readable {
			// A failed read must not lift a fresh exhaustion. A plan that
			// had room only turns unknown, which admits work either way.
			if exhausted && prev.Age(now) <= quota.DefaultMaxSnapshotAge {
				return fmt.Errorf("missing quota reading for %s", old.Family)
			}
			continue
		}
		if p.UpdatedAt.Before(old.UpdatedAt) {
			return fmt.Errorf("older quota reading for %s", p.Family)
		}
		sameSample := next.GeneratedAt.Equal(prev.GeneratedAt) || (!old.UpdatedAt.IsZero() && p.UpdatedAt.Equal(old.UpdatedAt))
		if sameSample && exhausted && p.BreakerState != old.BreakerState {
			return fmt.Errorf("cannot clear %s exhaustion without a newer reading", old.Family)
		}
	}
	return nil
}
