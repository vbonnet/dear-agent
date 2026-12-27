package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

	// Guardrail is the policy behind the verdicts, left out when it is the
	// default. A verdict whose evidence runs out is judged by it again.
	Guardrail BreakerPolicy `json:"guardrail,omitzero"`

	// Providers is one entry per budget. Several sources can feed a family; the
	// one that binds it is written first, for readers that take the first match.
	Providers []ProviderState `json:"providers"`

	// Scheduled is true while a refresh job is installed for this file. Only
	// then does an old reading mean that something has stopped.
	Scheduled bool `json:"-"`
}

// ProviderState is the published reading of one source's budget for a provider
// family.
type ProviderState struct {
	// UpdatedAt is when this plan was last sampled. It can be earlier than the
	// dashboard, and each plan expires on its own clock.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`

	// Family is the dear-agent provider family, the key callers join on.
	Family string `json:"family"`

	// SourceID is the meter's own provider name. Only a newer reading from the
	// same source can take back what this one says.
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

	// OtherPaces are the burn rates that count once PaceWindow has ended.
	OtherPaces []PaceState `json:"otherPaces,omitempty"`

	// RefusedUntil is when a refusal read from the compact format ends, whatever
	// the percentages say. That format has none of the evidence.
	RefusedUntil *time.Time `json:"refusedUntil,omitempty"`

	// Reason is the one-line explanation behind BreakerState.
	Reason string `json:"reason"`

	// Windows is every sub-budget, so a consumer can render detail
	// without a second read.
	Windows []WindowState `json:"windows"`
}

// PaceState is one published burn rate that will not reach its reset.
type PaceState struct {
	Window  string `json:"window,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// WindowState is one published sub-budget.
type WindowState struct {
	ID               string     `json:"id,omitempty"`
	Label            string     `json:"label,omitempty"`
	RemainingPercent float64    `json:"remainingPercent"`
	UsedPercent      float64    `json:"usedPercent"`
	ResetAt          *time.Time `json:"resetAt,omitempty"`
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

// Provider returns the published reading that binds one family.
func (s *State) Provider(family string) (ProviderState, bool) {
	if s == nil {
		return ProviderState{}, false
	}
	var binding ProviderState
	found := false
	for _, p := range s.Providers {
		if p.Family == family && (!found || p.binds(binding)) {
			binding, found = p, true
		}
	}
	return binding, found
}

// binds reports whether p, rather than other, is what their family goes by: the
// one that holds back the most work, then the one with the least left.
func (p ProviderState) binds(other ProviderState) bool {
	if p.Readable != other.Readable {
		return p.Readable
	}
	if !p.Readable {
		return p.Availability == string(AvailabilityAuthRequired) && other.Availability != p.Availability
	}
	if a, b := BreakerState(p.BreakerState).severity(), BreakerState(other.BreakerState).severity(); a != b {
		return a > b
	}
	return p.RemainingPercent < other.RemainingPercent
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
		current.Providers = append(current.Providers, p.at(now, s.GeneratedAt, maxAge, s.Guardrail))
	}
	current.sort()
	return &current
}

// sort groups the entries by family, the binding one first.
func (s *State) sort() {
	slices.SortStableFunc(s.Providers, func(a, b ProviderState) int {
		switch {
		case a.Family != b.Family:
			return strings.Compare(a.Family, b.Family)
		case a.binds(b):
			return -1
		case b.binds(a):
			return 1
		}
		return 0
	})
}

func (p ProviderState) at(now, generatedAt time.Time, maxAge time.Duration, guardrail BreakerPolicy) ProviderState {
	if !p.Readable {
		return p
	}
	if sampled := firstTime(p.UpdatedAt, generatedAt); maxAge > 0 && !sampled.IsZero() {
		switch age := now.Sub(sampled); {
		case age > maxAge:
			return p.unreadable(fmt.Sprintf("%s reading is %s old, past the %s limit", p.Family, age.Round(time.Second), maxAge))
		case age < 0:
			return p.unreadable(p.Family + " reading is dated in the future")
		}
	}
	reset := p.ResetsAt != nil && !now.Before(*p.ResetsAt)
	q := p.quota()
	lifted := p.RefusedUntil != nil && !now.Before(*p.RefusedUntil)
	if !reset && !lifted && !q.paceEnded(now) {
		return p
	}
	if current, ok := p.rejudge(q, now, guardrail); ok {
		return current
	}
	if reset {
		return p.unreadable(fmt.Sprintf("%s has no reading since its window reset at %s", p.Family, p.ResetsAt.Format(time.RFC3339)))
	}
	return p.unreadable(p.Family + " has no window still running")
}

// quota turns a published entry back into the reading it came from.
func (p ProviderState) quota() ProviderQuota {
	q := ProviderQuota{Family: p.Family, Availability: AvailabilityOK}
	for _, w := range p.Windows {
		window := Window{ID: w.ID, Label: w.Label, RemainingPercent: w.RemainingPercent, UsedPercent: w.UsedPercent}
		if w.ResetAt != nil {
			window.ResetAt = *w.ResetAt
		}
		q.Windows = append(q.Windows, window)
	}
	if p.Overspending {
		q.Pace = &Pace{Summary: p.PaceSummary, Window: p.PaceWindow}
		for _, other := range p.OtherPaces {
			q.Pace.Others = append(q.Pace.Others, &Pace{Summary: other.Summary, Window: other.Window})
		}
	}
	return q
}

// rejudge replaces a verdict whose own evidence has run out, going by the
// windows that are still running. It reports false when none are.
func (p ProviderState) rejudge(q ProviderQuota, now time.Time, guardrail BreakerPolicy) (ProviderState, bool) {
	// A burn rate that names no window belonged to the verdict that just ended,
	// as far as anyone knows.
	pace := q.livePace(now).only(func(rung *Pace) bool {
		_, named := q.window(rung.Window)
		return named
	})
	decision := evaluateSource(q, now, Policy{MaxSnapshotAge: -1})
	if !decision.Known() {
		return p, false
	}
	p.setPace(pace)
	verdict := (&Breaker{policy: guardrail}).verdictFor(decision, pace)
	p.RoutingClass, p.BreakerState, p.Reason = string(decision.Class), string(verdict.State), verdict.Reason
	p.RemainingPercent, p.ConstrainedWindow = decision.RemainingPercent, decision.ConstrainedWindow
	p.ResetsAt = nil
	if !decision.ResetsAt.IsZero() {
		p.ResetsAt = &decision.ResetsAt
	}
	p.refuseUntil(p.RefusedUntil, now)
	return p, true
}

// refuseUntil keeps refusing work until then, though the percentages allow it.
func (p *ProviderState) refuseUntil(until *time.Time, now time.Time) {
	p.RefusedUntil = nil
	if until == nil || !now.Before(*until) {
		return
	}
	p.RefusedUntil = until
	if p.BreakerState != string(BreakerOpen) {
		p.BreakerState = string(BreakerOpen)
		p.Reason = fmt.Sprintf("%s has %.1f%% left, and an earlier refusal stands until %s", p.Family, p.RemainingPercent, until.Format(time.RFC3339))
	}
}

func (p *ProviderState) setPace(pace *Pace) {
	p.Overspending, p.PaceSummary, p.PaceWindow, p.OtherPaces = pace.Overspending(), "", "", nil
	if pace == nil {
		return
	}
	p.PaceSummary, p.PaceWindow = pace.Summary, pace.Window
	for _, other := range pace.Others {
		p.OtherPaces = append(p.OtherPaces, PaceState{Window: other.Window, Summary: other.Summary})
	}
}

func (p ProviderState) unreadable(reason string) ProviderState {
	p.Readable, p.Availability = false, string(AvailabilityUnavailable)
	p.RoutingClass, p.BreakerState, p.Reason = string(ClassUnknown), string(BreakerClosed), reason
	p.ResetsAt, p.RefusedUntil = nil, nil
	p.setPace(nil)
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
	if breaker != nil {
		state.Guardrail = breaker.policy
	}

	for _, p := range snapshot.Providers {
		decision := meter.DecisionForSource(p, snapshot.GeneratedAt)
		verdict := breaker.verdictOn(p, decision)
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
		if p.Availability.Known() && !decision.Known() {
			// Windows arrived, but they are stale or already reset. That is
			// no usable reading, and a consumer must not see it as one.
			entry.Availability = string(AvailabilityUnavailable)
		}
		// A plan nobody could read keeps its windows for diagnosis, but a
		// burn-rate warning or a reset time beside them would look current.
		if entry.Readable {
			entry.setPace(p.livePace(now))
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
	state.sort()
	return writeStateJSON(path, state)
}

func writeStateJSON(path string, state any) error {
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
	state, err := ParseState(data)
	if err != nil {
		return nil, fmt.Errorf("quota: state file %s: %w", path, err)
	}
	_, state.Scheduled = ScheduledSince(path)
	return state, nil
}

// ParseState decodes a published reading in either format, for a caller that
// already holds the file's bytes.
func ParseState(data []byte) (*State, error) {
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	switch state.Version {
	case StateFileVersion:
		return &state, nil
	case ScheduledStateVersion:
		return readScheduledState(data)
	}
	return nil, fmt.Errorf("has version %d, this build reads %d and %d", state.Version, StateFileVersion, ScheduledStateVersion)
}
