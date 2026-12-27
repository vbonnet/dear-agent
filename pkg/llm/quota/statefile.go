package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// StateFileVersion is the schema version of the published state file.
// Consumers should refuse a version they do not know rather than guess.
const StateFileVersion = 1

// DefaultStateFileRelPath is the state file's location under the user's
// state directory. It sits beside the other dear-agent state so an
// operator finds it where they already look.
const DefaultStateFileRelPath = "dear-agent/quota/latest.json"

// State is the published quota reading: the stable contract between
// whatever refreshes the meter and everything that consumes it.
//
// It exists because reading CodexBar takes seconds. An orchestrator that
// wants to check headroom before dispatching work cannot pay that on
// every decision, and a spawn gate certainly cannot. One writer refreshes
// this file on a schedule; every reader gets an O(1) local read with an
// explicit age it can judge for itself.
type State struct {
	// Version is StateFileVersion. A reader that does not recognise it
	// must treat the file as unusable rather than misinterpret it.
	Version int `json:"version"`

	// GeneratedAt is when the underlying meter produced the reading.
	GeneratedAt time.Time `json:"generatedAt"`

	// WrittenAt is when this file was written. It differs from
	// GeneratedAt by however long the read took.
	WrittenAt time.Time `json:"writtenAt"`

	// Source and SourceVersion identify the meter behind the reading.
	Source        string `json:"source"`
	SourceVersion string `json:"sourceVersion,omitempty"`

	// Providers is one entry per provider family.
	Providers []ProviderState `json:"providers"`
}

// ProviderState is the published reading for one provider family.
type ProviderState struct {
	// UpdatedAt is when this plan was last sampled. It can be earlier than the
	// dashboard, and each plan expires on its own clock.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`

	// SampledAt is when the window behind the verdict was read, when another
	// source of the same family has a newer sample.
	SampledAt time.Time `json:"sampledAt,omitzero"`

	// Family is the dear-agent provider family, the key callers join on.
	Family string `json:"family"`

	// SourceID is the meter's own provider name, for diagnostics.
	SourceID string `json:"sourceId"`

	// Plan is the subscription tier, when reported.
	Plan string `json:"plan,omitempty"`

	// Readable is false when no usable reading exists. Consumers must
	// check this before trusting RemainingPercent: an unreadable provider
	// is not an exhausted one.
	Readable bool `json:"readable"`

	// Availability explains an unreadable provider: "auth_required",
	// "disabled", or "unavailable".
	Availability string `json:"availability"`

	// RoutingClass is the router's verdict: healthy, deprioritized,
	// avoid, or unknown.
	RoutingClass string `json:"routingClass"`

	// BreakerState is the cost guardrail's position: closed, throttled,
	// or open.
	BreakerState string `json:"breakerState"`

	// RemainingPercent is the most constrained window's headroom.
	// Meaningful only when Readable is true.
	RemainingPercent float64 `json:"remainingPercent"`

	// ConstrainedWindow labels the binding sub-budget.
	ConstrainedWindow string `json:"constrainedWindow,omitempty"`

	// ResetsAt is when the binding window refills.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`

	// Overspending is true when the burn rate will not reach the reset.
	Overspending bool `json:"overspending"`

	// PaceSummary is the meter's own burn-rate sentence, when it has one.
	PaceSummary string `json:"paceSummary,omitempty"`

	// PaceWindow is the ID of the window that burn rate was measured on.
	PaceWindow string `json:"paceWindow,omitempty"`

	// Reason is the one-line explanation behind BreakerState.
	Reason string `json:"reason"`

	// Windows is every sub-budget, so a consumer can render detail
	// without a second read.
	Windows []WindowState `json:"windows"`
}

// WindowState is one published sub-budget.
type WindowState struct {
	ID               string     `json:"id,omitempty"`
	Label            string     `json:"label,omitempty"`
	RemainingPercent float64    `json:"remainingPercent"`
	UsedPercent      float64    `json:"usedPercent"`
	ResetAt          *time.Time `json:"resetAt,omitempty"`

	// UpdatedAt is set when a window's sample differs from the plan's.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

// Age reports how stale the reading is. Consumers decide their own
// tolerance; the file does not expire itself.
func (s *State) Age(now time.Time) time.Duration {
	if s == nil || s.GeneratedAt.IsZero() {
		return 0
	}
	if age := now.Sub(s.GeneratedAt); age > 0 {
		return age
	}
	return 0
}

// Provider returns one family's published reading.
func (s *State) Provider(family string) (ProviderState, bool) {
	if s == nil {
		return ProviderState{}, false
	}
	for _, p := range s.Providers {
		if p.Family == family {
			return p, true
		}
	}
	return ProviderState{}, false
}

// At returns the reading as it stands now. The file fixes each verdict when it
// is written, but the evidence behind a verdict runs out on its own clock: one
// plan's sample can pass maxAge while the others are fresh, and the window that
// bound a plan can reset before the next refresh. A plan with no evidence left
// comes back unreadable. A maxAge of zero or less accepts any age.
func (s *State) At(now time.Time, maxAge time.Duration) *State {
	if s == nil {
		return nil
	}
	current := *s
	current.Providers = make([]ProviderState, 0, len(s.Providers))
	for _, p := range s.Providers {
		current.Providers = append(current.Providers, p.at(now, s.GeneratedAt, maxAge))
	}
	return &current
}

func (p ProviderState) at(now, generatedAt time.Time, maxAge time.Duration) ProviderState {
	if !p.Readable {
		return p
	}
	sampled := firstTime(p.SampledAt, p.UpdatedAt, generatedAt)
	age := now.Sub(sampled)
	dated := maxAge > 0 && !sampled.IsZero()
	tooOld, future := dated && age > maxAge, dated && age < 0
	reset := p.ResetsAt != nil && !now.Before(*p.ResetsAt)
	if !tooOld && !future && !reset && !p.paceExpired(now, firstTime(p.UpdatedAt, generatedAt), maxAge) {
		return p
	}
	if current, ok := p.rejudge(now, firstTime(p.UpdatedAt, generatedAt), maxAge); ok {
		return current
	}
	switch {
	case tooOld:
		return p.unreadable(fmt.Sprintf("%s reading is %s old, past the %s limit", p.Family, age.Round(time.Second), maxAge))
	case future:
		return p.unreadable(p.Family + " reading is dated in the future")
	case reset:
		return p.unreadable(fmt.Sprintf("%s has no reading since its window reset at %s", p.Family, p.ResetsAt.Format(time.RFC3339)))
	}
	return p.unreadable(p.Family + " has no window still running")
}

// paceExpired reports whether the burn rate behind a verdict was measured on a
// window that has reset or whose sample has run out. That window needn't be the
// one with the least left, so it can end while the verdict's own still runs. A
// burn rate that names no published window lasts as long as the verdict.
func (p ProviderState) paceExpired(now, sampled time.Time, maxAge time.Duration) bool {
	if !p.Overspending || p.PaceWindow == "" {
		return false
	}
	i := slices.IndexFunc(p.Windows, func(w WindowState) bool { return w.ID == p.PaceWindow })
	if i < 0 {
		return false
	}
	w := p.Windows[i]
	if w.ResetAt != nil && !now.Before(*w.ResetAt) {
		return true
	}
	sampled = firstTime(w.UpdatedAt, sampled)
	return maxAge > 0 && !sampled.IsZero() && (now.Sub(sampled) > maxAge || sampled.After(now))
}

// rejudge replaces a verdict whose own window has run out, going by the windows
// that are still running and recent enough. It reports false when none are.
func (p ProviderState) rejudge(now, sampled time.Time, maxAge time.Duration) (ProviderState, bool) {
	q := ProviderQuota{Family: p.Family, Availability: AvailabilityOK}
	for _, w := range p.Windows {
		window := Window{ID: w.ID, Label: w.Label, RemainingPercent: w.RemainingPercent, UsedPercent: w.UsedPercent, UpdatedAt: firstTime(w.UpdatedAt, sampled)}
		if w.ResetAt != nil {
			window.ResetAt = *w.ResetAt
		}
		q.Windows = append(q.Windows, window)
	}
	q = q.recent(now, maxAge)
	decision := Evaluate(&Snapshot{Providers: []ProviderQuota{q}}, p.Family, now, Policy{MaxSnapshotAge: -1})
	if !decision.Known() {
		return p, false
	}
	// A burn rate counts for as long as the window it was measured on.
	var pace *Pace
	if p.Overspending && slices.ContainsFunc(q.Windows, func(w Window) bool {
		return p.PaceWindow != "" && w.ID == p.PaceWindow && (w.ResetAt.IsZero() || now.Before(w.ResetAt))
	}) {
		pace = &Pace{Summary: p.PaceSummary}
	} else {
		p.Overspending, p.PaceSummary, p.PaceWindow = false, "", ""
	}
	verdict := (&Breaker{}).verdictFor(decision, pace)
	p.RoutingClass, p.BreakerState, p.Reason = string(decision.Class), string(verdict.State), verdict.Reason
	p.RemainingPercent, p.ConstrainedWindow, p.SampledAt = decision.RemainingPercent, decision.ConstrainedWindow, decision.SampledAt
	p.ResetsAt = nil
	if !decision.ResetsAt.IsZero() {
		p.ResetsAt = &decision.ResetsAt
	}
	return p, true
}

func (p ProviderState) unreadable(reason string) ProviderState {
	p.Readable, p.Availability = false, string(AvailabilityUnavailable)
	p.RoutingClass, p.BreakerState, p.Reason = string(ClassUnknown), string(BreakerClosed), reason
	p.Overspending, p.PaceSummary, p.PaceWindow, p.ResetsAt = false, "", "", nil
	return p
}

// DefaultStateFilePath resolves the published state file's location,
// honouring XDG_STATE_HOME and falling back to ~/.local/state.
func DefaultStateFilePath() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, DefaultStateFileRelPath), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("quota: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", DefaultStateFileRelPath), nil
}

// BuildState renders a snapshot plus the two policies into the published
// shape, so the file records the verdicts rather than making every reader
// re-derive them from raw percentages.
func BuildState(snapshot *Snapshot, meter *Meter, breaker *Breaker, now time.Time) *State {
	state := &State{
		Version:   StateFileVersion,
		WrittenAt: now,
	}
	if snapshot == nil {
		return state
	}
	state.GeneratedAt = snapshot.GeneratedAt
	state.Source = snapshot.Source
	state.SourceVersion = snapshot.SourceVersion

	for _, p := range snapshot.Providers {
		decision := meter.DecisionFor(p.Family)
		verdict := breaker.Evaluate(p.Family)
		entry := ProviderState{
			Family:            p.Family,
			SourceID:          p.SourceID,
			Plan:              p.Plan,
			Readable:          decision.Known(),
			Availability:      string(p.Availability),
			RoutingClass:      string(decision.Class),
			BreakerState:      string(verdict.State),
			RemainingPercent:  decision.RemainingPercent,
			ConstrainedWindow: decision.ConstrainedWindow,
			Reason:            verdict.Reason,
		}
		// An undated plan is as old as the dashboard that carried it.
		entry.UpdatedAt = firstTime(p.UpdatedAt, snapshot.GeneratedAt)
		if !decision.SampledAt.Equal(entry.UpdatedAt) {
			entry.SampledAt = decision.SampledAt
		}
		if p.Availability.Known() && !decision.Known() {
			// Windows arrived, but they are stale or already reset. That is
			// no usable reading, and a consumer must not see it as one.
			entry.Availability = string(AvailabilityUnavailable)
		}
		// A plan nobody could read keeps its windows for diagnosis, but a
		// burn-rate warning or a reset time beside them would look current.
		if entry.Readable && p.Pace != nil {
			entry.Overspending = p.Pace.Overspending()
			entry.PaceSummary, entry.PaceWindow = p.Pace.Summary, p.Pace.Window
		}
		if entry.Readable && !verdict.ResetsAt.IsZero() {
			resets := verdict.ResetsAt
			entry.ResetsAt = &resets
		}
		for _, w := range p.Windows {
			ws := WindowState{
				ID:               w.ID,
				Label:            w.Label,
				RemainingPercent: w.RemainingPercent,
				UsedPercent:      w.UsedPercent,
			}
			if !w.ResetAt.IsZero() {
				reset := w.ResetAt
				ws.ResetAt = &reset
			}
			if !w.UpdatedAt.Equal(entry.UpdatedAt) {
				ws.UpdatedAt = w.UpdatedAt
			}
			entry.Windows = append(entry.Windows, ws)
		}
		state.Providers = append(state.Providers, entry)
	}
	return state
}

// WriteStateFile publishes state to path, creating parent directories.
//
// The write is atomic — a temp file in the same directory followed by a
// rename — because the whole point of this file is that other processes
// read it at arbitrary moments. A reader must never see a half-written
// budget.
func WriteStateFile(path string, state *State) error {
	if state == nil {
		return errors.New("quota: refusing to write a nil state")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("quota: create state directory %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("quota: encode state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".quota-state-*.json")
	if err != nil {
		return fmt.Errorf("quota: create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("quota: write temp state file: %w", err)
	}
	// Owner-only: the reading names the account's subscription plan, and
	// every consumer runs as the same user. Chmod the open file descriptor,
	// not the path, so a symlink swapped in at tmpName between create and
	// chmod cannot redirect the permission change onto another file
	// (CWE-377/CWE-59).
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("quota: set state file mode: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("quota: close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("quota: publish state file %s: %w", path, err)
	}
	return nil
}

// ErrNoStateFile reports that no reading has been published yet. It is
// distinct from a corrupt file: nothing published is a normal condition
// before the first refresh, and callers treat it as "unknown", not
// "broken".
var ErrNoStateFile = errors.New("quota: no published state file")

// ReadStateFile loads a published reading.
//
// It returns ErrNoStateFile when nothing has been published, and a
// wrapped error for a corrupt or unrecognised file. Every one of those
// outcomes means "unknown" to a fail-safe caller.
func ReadStateFile(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoStateFile
	}
	if err != nil {
		return nil, fmt.Errorf("quota: read state file %s: %w", path, err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("quota: parse state file %s: %w", path, err)
	}
	if state.Version != StateFileVersion {
		return nil, fmt.Errorf("quota: state file %s has version %d, this build reads %d",
			path, state.Version, StateFileVersion)
	}
	return &state, nil
}
