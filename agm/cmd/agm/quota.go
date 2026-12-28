package main

import (
	"encoding/json"
	"errors"
	"fmt"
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
			target := path
			if target == "" {
				var err error
				target, err = quota.DefaultStateFilePath()
				if err != nil {
					return err
				}
			}
			var state *quota.State
			var err error
			if refresh {
				state, err = refreshQuotaMeter(cmd, target, command)
			} else {
				state, err = quota.ReadStateFile(target)
			}
			if errors.Is(err, quota.ErrNoStateFile) {
				return fmt.Errorf("missing quota reading at %s, run agm quota-meter --refresh", target)
			}
			if err != nil {
				return err
			}
			if err := validateReading(state, time.Now()); err != nil {
				return err
			}
			if family != "" {
				p, ok := state.Provider(family)
				if !ok || !p.Readable {
					return fmt.Errorf("missing quota reading for %s", family)
				}
				state.Providers = []quota.ProviderState{p}
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err := json.NewEncoder(out).Encode(state); err != nil {
					return err
				}
			} else {
				for _, p := range state.Providers {
					if p.Readable {
						fmt.Fprintf(out, "%s: %.1f%% left (%s)\n", p.Family, p.RemainingPercent, p.BreakerState)
					}
				}
			}
			if check {
				for _, p := range state.Providers {
					if p.BreakerState == string(quota.BreakerOpen) {
						return &exitError{code: ExitStateConflict, msg: fmt.Sprintf("%s quota exhausted: %s", p.Family, p.Reason)}
					}
				}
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
	usable := false
	for _, p := range s.Providers {
		if p.Availability == string(quota.AvailabilityDisabled) {
			continue
		}
		if !p.UpdatedAt.IsZero() && now.Sub(p.UpdatedAt) > quota.DefaultMaxSnapshotAge {
			return fmt.Errorf("stale quota reading for %s", p.Family)
		}
		if p.UpdatedAt.After(now) {
			return fmt.Errorf("quota reading for %s is dated in the future", p.Family)
		}
		if !p.Readable || p.RoutingClass == "" || p.RoutingClass == string(quota.ClassUnknown) {
			return fmt.Errorf("missing usable quota reading for %s: %s", p.Family, p.Reason)
		}
		usable = true
	}
	if !usable {
		return errors.New("missing usable quota readings")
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
	prev, err := quota.ReadStateFile(path)
	if err != nil && !errors.Is(err, quota.ErrNoStateFile) {
		return err
	}
	if prev != nil {
		if next.GeneratedAt.Before(prev.GeneratedAt) {
			return errors.New("refusing to publish an older quota reading")
		}
		for _, old := range prev.Providers {
			p, ok := next.Provider(old.Family)
			if !ok || !p.Readable {
				if old.Readable && prev.Age(time.Now()) <= quota.DefaultMaxSnapshotAge {
					return fmt.Errorf("missing quota reading for %s", old.Family)
				}
				continue
			}
			if p.UpdatedAt.Before(old.UpdatedAt) {
				return fmt.Errorf("older quota reading for %s", p.Family)
			}
			sameSample := next.GeneratedAt.Equal(prev.GeneratedAt) || (!old.UpdatedAt.IsZero() && p.UpdatedAt.Equal(old.UpdatedAt))
			if sameSample && old.BreakerState == string(quota.BreakerOpen) && p.BreakerState != old.BreakerState {
				return fmt.Errorf("cannot clear %s exhaustion without a newer reading", old.Family)
			}
		}
	}
	return quota.WriteStateFile(path, next)
}
