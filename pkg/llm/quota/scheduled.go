package quota

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// RefreshPeriod leaves room to notice a missed run before the reading expires.
const RefreshPeriod = DefaultMaxSnapshotAge / 3

// ScheduleMarkerPath is the file that says a refresh job keeps the state file at
// path current. Installing the job writes it and uninstalling removes it, so
// who wrote the last reading doesn't matter.
func ScheduleMarkerPath(path string) string {
	return filepath.Join(filepath.Dir(path), "refresh-schedule")
}

// ScheduledSince reports when that job was installed, if one is.
func ScheduledSince(path string) (time.Time, bool) {
	info, err := os.Stat(ScheduleMarkerPath(path))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// RefreshWarning gives one interval of notice without changing the gate's
// verdict. A new dashboard may carry forward an older provider sample.
func (s *State) RefreshWarning(now time.Time) string {
	label := s.RefreshStatus(now)
	if label == "" {
		return ""
	}
	return fmt.Sprintf("warning: %s (stale after %s). Check the schedule or run agm quota-meter --refresh --scheduled", label, DefaultMaxSnapshotAge)
}

// RefreshStatus is the short operator-facing label for the tmux status line.
// It stays empty with no job installed, when nobody promised to renew a reading.
func (s *State) RefreshStatus(now time.Time) string {
	if !s.Scheduled {
		return ""
	}
	oldest := s.GeneratedAt
	known := scheduledFamilies()
	current := s.At(now, DefaultMaxSnapshotAge)
	for _, p := range s.Providers {
		// Plans the job can't name aren't kept, so their age says nothing about it.
		if !known[p.Family] || !p.Readable {
			continue
		}
		// A launch goes by the source that binds the plan now. While there is
		// one, the others don't matter.
		if binding, _ := current.Provider(p.Family); binding.Readable {
			p = binding
		}
		if !p.UpdatedAt.IsZero() && p.UpdatedAt.Before(oldest) {
			oldest = p.UpdatedAt
		}
	}
	age := now.Sub(oldest)
	if oldest.IsZero() || age > DefaultMaxSnapshotAge {
		return "quota stale"
	}
	if age < 2*RefreshPeriod {
		return ""
	}
	return "quota refresh overdue"
}

// ScheduledStateVersion is a separate, minimal wire format. Keep only fixed family
// and tool keys, opt-outs, freshness clocks, percentages, reset times and the end of a refusal. Never
// marshal a raw State here: even window labels and breaker explanations can contain user data.
const ScheduledStateVersion = 2

type scheduledReading struct {
	Version     int                 `json:"version"`
	GeneratedAt time.Time           `json:"generatedAt"`
	Providers   []scheduledProvider `json:"providers"`
}
type scheduledProvider struct {
	Family       string            `json:"family"`
	Meter        string            `json:"meter,omitempty"` // the tool that answered, by CodexBar's name
	Disabled     bool              `json:"disabled,omitempty"`
	UpdatedAt    time.Time         `json:"updatedAt,omitzero"`
	RefusedUntil *time.Time        `json:"refusedUntil,omitempty"`
	Windows      []scheduledWindow `json:"windows,omitempty"`
}
type scheduledWindow struct {
	Remaining *float64   `json:"remainingPercent"`
	Reset     *time.Time `json:"resetAt,omitempty"`
}

// WriteScheduledState uses the same atomic replacement as manual publication.
func WriteScheduledState(path string, s *State) error {
	if s == nil {
		return errors.New("missing scheduled quota reading")
	}
	r := scheduledReading{Version: ScheduledStateVersion, GeneratedAt: s.GeneratedAt}
	known, now := scheduledFamilies(), s.WrittenAt
	if now.Before(s.GeneratedAt) {
		now = s.GeneratedAt
	}
	for _, p := range s.Providers {
		// CodexBar meters tools this package has no family for. Their names
		// aren't fixed keys, and no launch is gated on them.
		if !known[p.Family] {
			continue
		}
		// Keep an explicit opt-out even when it was the last active source.
		// Its cached diagnostic windows never belong in a scheduled file.
		if p.Availability == string(AvailabilityDisabled) {
			if meter := scheduledMeter(p.SourceID); meter != "" {
				r.Providers = append(r.Providers, scheduledProvider{Family: p.Family, Meter: meter, Disabled: true})
			}
			continue
		}
		if !p.Readable {
			continue
		}
		row := scheduledProvider{Family: p.Family, Meter: scheduledMeter(p.SourceID), UpdatedAt: p.UpdatedAt, RefusedUntil: s.refusalEnd(p)}
		for _, w := range p.Windows {
			// A reset may have passed during collection. Don't reintroduce
			// an expired zero window when replaying the compact sample.
			if w.ResetAt != nil && !now.Before(*w.ResetAt) {
				continue
			}
			row.Windows = append(row.Windows, scheduledWindow{&w.RemainingPercent, w.ResetAt})
		}
		// A plan whose windows have all reset has nothing to say. Its empty row
		// would make the reader reject the plans that do.
		if len(row.Windows) > 0 {
			r.Providers = append(r.Providers, row)
		}
	}
	// What a reader will make of it also says which entry comes first.
	read, err := r.state()
	if err != nil {
		return err
	}
	slices.SortStableFunc(r.Providers, func(a, b scheduledProvider) int { return cmp.Compare(read.position(a), read.position(b)) })
	return writeStateJSON(path, r)
}

// refusalEnd is when p, if it refuses work, stops doing so. A refusal carried
// over from a manual refresh can rest on burn rates, which aren't kept here.
func (s *State) refusalEnd(p ProviderState) *time.Time {
	if p.BreakerState != string(BreakerOpen) {
		return nil
	}
	// A sample still counts at the age limit itself. A reset ends a window at once.
	end := firstTime(p.UpdatedAt, s.GeneratedAt).Add(DefaultMaxSnapshotAge + time.Nanosecond)
	// A newer dashboard cannot renew a refusal from a compact reading.
	if p.RefusedUntil != nil && p.RefusedUntil.Before(end) {
		end = *p.RefusedUntil
	}
	for _, w := range p.Windows {
		if w.ResetAt != nil && w.ResetAt.Before(end) && p.at(*w.ResetAt, s.GeneratedAt, 0, s.Guardrail).BreakerState != string(BreakerOpen) {
			end = *w.ResetAt
		}
	}
	return &end
}

func (s *State) position(row scheduledProvider) int {
	return slices.IndexFunc(s.Providers, func(p ProviderState) bool { return p.Family == row.Family && p.SourceID == row.Meter })
}

func scheduledFamilies() map[string]bool {
	known := map[string]bool{PartnerFamily: true}
	for _, family := range DefaultFamilyAliases() {
		known[family] = true
	}
	return known
}

// scheduledMeter returns a tool's name only if it is one of the fixed ones.
func scheduledMeter(id string) string {
	if _, ok := DefaultFamilyAliases()[id]; ok {
		return id
	}
	return ""
}

func readScheduledState(data []byte) (*State, error) {
	var r scheduledReading
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return r.state()
}

// A source can report measurements or opt out. It cannot do both.
func (p scheduledProvider) validEvidence() bool {
	if p.Disabled {
		return scheduledMeter(p.Meter) != "" && len(p.Windows) == 0 && p.RefusedUntil == nil
	}
	return len(p.Windows) > 0
}

// Rebuild the verdict with the existing percentage policy. Evaluate at the
// source timestamp so an old blocked sample cannot become a newer recovery.
func (r scheduledReading) state() (*State, error) {
	if r.GeneratedAt.IsZero() || len(r.Providers) == 0 {
		return nil, errors.New("missing scheduled quota reading")
	}
	s := &State{Version: StateFileVersion, GeneratedAt: r.GeneratedAt}
	known, seen := scheduledFamilies(), map[[2]string]bool{}
	for _, p := range r.Providers {
		// One plan has one entry for each tool that feeds it.
		key := [2]string{p.Family, scheduledMeter(p.Meter)}
		if !known[p.Family] || seen[key] || !p.validEvidence() {
			return nil, errors.New("invalid or duplicate scheduled quota provider")
		}
		seen[key] = true
		if p.Disabled {
			s.Providers = append(s.Providers, ProviderState{
				Family: p.Family, SourceID: key[1], Availability: string(AvailabilityDisabled),
				RoutingClass: string(ClassUnknown), BreakerState: string(BreakerClosed),
				Reason: fmt.Sprintf("%s is disabled in CodexBar", key[1]),
			})
			continue
		}
		q := ProviderQuota{Family: p.Family, Availability: AvailabilityOK}
		row := ProviderState{Family: p.Family, SourceID: scheduledMeter(p.Meter), UpdatedAt: p.UpdatedAt, Readable: true, Availability: string(AvailabilityOK)}
		for i, w := range p.Windows {
			if w.Remaining == nil || *w.Remaining < 0 || *w.Remaining > 100 {
				return nil, errors.New("invalid scheduled percentage")
			}
			window := Window{Label: fmt.Sprintf("window %d", i+1), RemainingPercent: *w.Remaining}
			if w.Reset != nil {
				window.ResetAt = *w.Reset
			}
			q.Windows = append(q.Windows, window)
			row.Windows = append(row.Windows, WindowState{RemainingPercent: *w.Remaining, UsedPercent: 100 - *w.Remaining, ResetAt: w.Reset})
		}
		// At judges how old a sample is. Some are newer than their dashboard.
		d := evaluateSource(q, r.GeneratedAt, Policy{MaxSnapshotAge: -1})
		if !d.Known() {
			return nil, errors.New("missing active quota window")
		}
		v := (&Breaker{}).verdictFor(d, nil)
		row.RemainingPercent, row.RoutingClass, row.ConstrainedWindow = d.RemainingPercent, string(d.Class), d.ConstrainedWindow
		row.BreakerState, row.Reason = string(v.State), v.Reason
		if !d.ResetsAt.IsZero() {
			row.ResetsAt = &d.ResetsAt
		}
		row.refuseUntil(p.RefusedUntil, r.GeneratedAt)
		s.Providers = append(s.Providers, row)
	}
	s.sort()
	return s, nil
}
