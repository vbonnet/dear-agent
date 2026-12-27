package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// Reader produces one Snapshot per call. Implementations must not surface
// credentials, cookies, or full account identifiers in the snapshot or in
// returned errors.
type Reader interface {
	Read(ctx context.Context) (*Snapshot, error)
}

// DefaultCodexBarCommand is the CLI the reader shells out to when no
// command is configured. Resolved through PATH.
const DefaultCodexBarCommand = "codexbar"

// DefaultReadTimeout bounds one CodexBar invocation. The dashboard call
// refreshes providers over the network on a cold cache, so this is sized
// for the slow path; the Meter keeps it off the routing path entirely.
const DefaultReadTimeout = 45 * time.Second

// MinAuditedCodexBarVersion is the minimum version accepted by ADR-038.
// Older builds have a SQLite cost-store defect on large Codex histories.
// Do not use their readings for launch or routing decisions.
const MinAuditedCodexBarVersion = "0.49.0"

// MeetsMinCodexBarVersion reports whether installed is at or above
// MinAuditedCodexBarVersion. An unparseable installed version is treated
// as not meeting the floor — silently trusting an unrecognized version
// string would defeat the point of a floor check.
func MeetsMinCodexBarVersion(installed string) bool {
	v := installed
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !semver.IsValid(v) {
		return false
	}
	floor := "v" + MinAuditedCodexBarVersion
	return semver.Compare(v, floor) >= 0
}

// DefaultFamilyAliases maps CodexBar's provider ids onto dear-agent
// provider families. Several source ids can feed one family: Gemini
// quota is reported under "gemini" when the Gemini CLI is signed in and
// under "antigravity" when the Antigravity CLI holds the Google
// subscription. First reading with usable windows wins; see mergeFamily.
//
// Operators extend this through CodexBarReader.FamilyAliases rather than
// editing the table, so a new CodexBar provider does not need a release.
func DefaultFamilyAliases() map[string]string {
	return map[string]string{
		"claude":      "anthropic",
		"codex":       "openai",
		"openai":      "openai",
		"azureopenai": "openai",
		"gemini":      "gemini",
		"antigravity": "gemini",
		"vertexai":    "gemini",
		"openrouter":  "openrouter",
		"ollama":      "ollama",
	}
}

// CommandRunner is the process-execution seam. Tests substitute a fake
// so the reader's parsing is exercised without a CodexBar install.
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	// #nosec G204 -- name is an operator-configured command path, not
	// request-derived input, and the argument vector is fixed below.
	return exec.CommandContext(ctx, name, args...).Output()
}

// CodexBarReader reads CodexBar's dashboard snapshot.
//
// It always requests redacted identities, so account addresses never
// enter this process in full. It reads no provider credentials itself:
// CodexBar owns the auth, this reader owns only the parse.
type CodexBarReader struct {
	// Command is the codexbar executable. Empty uses DefaultCodexBarCommand.
	Command string

	// Runner executes the command. Empty uses os/exec.
	Runner CommandRunner

	// Timeout bounds one invocation. Zero uses DefaultReadTimeout.
	Timeout time.Duration

	// FamilyAliases overrides the source-id → family mapping. Empty uses
	// DefaultFamilyAliases. A source id absent from the map is reported
	// under its own id as the family, so unmapped providers stay visible
	// instead of vanishing.
	FamilyAliases map[string]string

	// SkipPace omits the second invocation that collects burn-rate
	// readings. Routing needs only remaining percent; a caller that does
	// not run the cost guardrail can halve the read cost by setting this.
	SkipPace bool
}

// Read runs `codexbar dashboard --identity redacted` and parses the result.
func (r CodexBarReader) Read(ctx context.Context) (*Snapshot, error) {
	command := r.Command
	if command == "" {
		command = DefaultCodexBarCommand
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultReadTimeout
	}
	runner := r.Runner
	if runner == nil {
		runner = execCommandRunner{}
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, err := runner.Output(callCtx, command, "dashboard", "--identity", "redacted")
	if err != nil {
		return nil, fmt.Errorf("quota: run %s dashboard: %w", command, redactExecError(err))
	}
	snapshot, err := ParseCodexBarDashboard(out, r.aliases())
	if err != nil {
		return nil, err
	}
	if !r.SkipPace {
		r.readPace(ctx, snapshot, command, runner, timeout)
	}
	return snapshot, nil
}

func (r CodexBarReader) aliases() map[string]string {
	if len(r.FamilyAliases) > 0 {
		return r.FamilyAliases
	}
	return DefaultFamilyAliases()
}

// redactExecError strips a failed command's stderr from the error. CodexBar
// error output can name accounts and cookie stores; the exit status is the
// part a caller can act on.
func redactExecError(err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Errorf("exit status %d (stderr suppressed)", exitErr.ExitCode())
	}
	return err
}

// codexBarDashboard mirrors the fields of CodexBar's dashboard-v1 payload
// that this package consumes. Unknown fields are ignored so a CodexBar
// release that adds keys does not break the parse.
type codexBarDashboard struct {
	SchemaVersion     int    `json:"schemaVersion"`
	GeneratedAt       string `json:"generatedAt"`
	StaleAfterSeconds int    `json:"staleAfterSeconds"`
	Host              struct {
		CodexBarVersion string `json:"codexBarVersion"`
	} `json:"host"`
	Providers []codexBarProvider `json:"providers"`
}

// supportedDashboardSchema is the CodexBar dashboard schema this parser
// was written against. A payload declaring a different version is
// rejected rather than parsed on a guess: the Meter keeps its previous
// reading on a read error, and an unreadable meter routes exactly as an
// absent one, so refusing here degrades safely and stays visible.
const supportedDashboardSchema = 1

type codexBarProvider struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Source    string `json:"source"`
	UpdatedAt string `json:"updatedAt"`
	Identity  *struct {
		AccountEmail string `json:"accountEmail"`
		Plan         string `json:"plan"`
	} `json:"identity"`
	Error *struct {
		Code    int    `json:"code"`
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
	Windows []struct {
		Kind             string   `json:"kind"`
		Label            string   `json:"label"`
		RemainingPercent *float64 `json:"remainingPercent"`
		UsedPercent      float64  `json:"usedPercent"`
		ResetAt          string   `json:"resetAt"`
	} `json:"windows"`
}

// ParseCodexBarDashboard converts CodexBar dashboard-v1 JSON into a
// Snapshot, folding CodexBar's provider ids onto dear-agent families via
// aliases. A nil or empty aliases map falls back to the defaults.
//
// Timestamps that fail to parse are dropped rather than failing the whole
// read: a snapshot with a usable percentage and no reset clock is still
// worth routing on.
func ParseCodexBarDashboard(data []byte, aliases map[string]string) (*Snapshot, error) {
	if len(aliases) == 0 {
		aliases = DefaultFamilyAliases()
	}
	var payload codexBarDashboard
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("quota: parse codexbar dashboard json: %w", err)
	}
	if payload.SchemaVersion != supportedDashboardSchema {
		// A missing schemaVersion unmarshals to the same zero value as an
		// explicit 0, and previously passed here unchecked: an older or
		// malformed dashboard's missing fields (e.g. a window without
		// remainingPercent) then read as zero values — genuine exhaustion
		// rather than the unsupported payload it actually was. Require the
		// declared version to match exactly.
		return nil, fmt.Errorf("quota: codexbar dashboard schema %d is not supported (this build reads %d)",
			payload.SchemaVersion, supportedDashboardSchema)
	}

	snapshot := &Snapshot{
		Source:        "codexbar",
		SourceVersion: payload.Host.CodexBarVersion,
		GeneratedAt:   parseTime(payload.GeneratedAt),
		StaleAfter:    time.Duration(payload.StaleAfterSeconds) * time.Second,
	}

	byFamily := make(map[string]ProviderQuota, len(payload.Providers))
	order := make([]string, 0, len(payload.Providers))
	add := func(quota ProviderQuota) {
		existing, seen := byFamily[quota.Family]
		if !seen {
			order = append(order, quota.Family)
			byFamily[quota.Family] = quota
			return
		}
		byFamily[quota.Family] = mergeFamily(existing, quota, snapshot.GeneratedAt)
	}
	for _, p := range payload.Providers {
		quota := convertProvider(p, aliases)
		add(quota)
		if partner := partnerBudget(p, quota); len(partner.Windows) > 0 {
			add(partner)
		}
	}

	snapshot.Providers = make([]ProviderQuota, 0, len(order))
	for _, family := range order {
		snapshot.Providers = append(snapshot.Providers, nameBySource(byFamily[family]))
	}
	sort.SliceStable(snapshot.Providers, func(i, j int) bool {
		return snapshot.Providers[i].Family < snapshot.Providers[j].Family
	})
	return snapshot, nil
}

// PartnerFamily is the budget Antigravity gives its Claude and GPT models. It
// is part of the Google plan but counted apart from the Gemini one, so either
// can be empty while the other has room.
const PartnerFamily = "gemini-partner"

// partnerBudget reads the windows that convertProvider leaves out of p's own
// family. It has none unless p is a Google source that reports them.
func partnerBudget(p codexBarProvider, own ProviderQuota) ProviderQuota {
	partner := own
	partner.Family, partner.Availability = PartnerFamily, AvailabilityOK
	partner.Windows = p.windows(func(label string) bool { return windowForeignToFamily(label, own.Family) })
	return partner
}

// windows converts the windows whose label is wanted.
func (p codexBarProvider) windows(want func(label string) bool) []Window {
	var windows []Window
	for _, w := range p.Windows {
		// A window without an explicit remainingPercent unmarshals the field as
		// 0, which is indistinguishable from genuine exhaustion. Drop it instead
		// of letting a provider pass as AvailabilityOK on a phantom empty window.
		if w.RemainingPercent == nil || !want(w.Label) {
			continue
		}
		windows = append(windows, Window{
			ID:               w.Kind,
			Label:            w.Label,
			RemainingPercent: *w.RemainingPercent,
			UsedPercent:      w.UsedPercent,
			ResetAt:          parseTime(w.ResetAt),
		})
	}
	return windows
}

// windowForeignToFamily reports whether a CodexBar window's label
// indicates it does not represent the given family's own quota. This
// matters because Antigravity reports "Claude/GPT" sub-budgets for its
// third-party model proxy alongside genuine Gemini windows, both bucketed
// under the "gemini" family by DefaultFamilyAliases (antigravity → gemini).
// Evaluating that family's MostConstrained() without this filter can pick
// a Claude/GPT reading to gate a Gemini candidate, or the reverse — the
// live dashboard capture in testdata reproduces exactly this mix.
func windowForeignToFamily(label, family string) bool {
	if family != "gemini" {
		return false
	}
	lower := strings.ToLower(label)
	return strings.Contains(lower, "claude") || strings.Contains(lower, "gpt")
}

// convertProvider maps one CodexBar provider entry onto a ProviderQuota,
// classifying why a reading is missing when it is.
func convertProvider(p codexBarProvider, aliases map[string]string) ProviderQuota {
	family, ok := aliases[strings.ToLower(p.ID)]
	if !ok {
		family = strings.ToLower(p.ID)
	}
	quota := ProviderQuota{
		Family:    family,
		SourceID:  p.ID,
		UpdatedAt: parseTime(p.UpdatedAt),
	}
	if p.Identity != nil {
		quota.Account = p.Identity.AccountEmail
		quota.Plan = p.Identity.Plan
	}
	quota.Windows = p.windows(func(label string) bool { return !windowForeignToFamily(label, family) })

	var message string
	if p.Error != nil {
		message = p.Error.Message
	}

	// Windows outrank the error field. CodexBar reports partial failures
	// (a cost-refresh timeout, say) alongside good rate-limit windows; a
	// provider that told us its remaining percentage is readable.
	if len(quota.Windows) > 0 {
		quota.Availability = AvailabilityOK
		quota.Note = message
		return quota
	}

	switch {
	case !p.Enabled:
		quota.Availability = AvailabilityDisabled
		quota.Note = "provider disabled in codexbar"
	case classifyAuthFailure(message):
		quota.Availability = AvailabilityAuthRequired
		quota.Note = message
	case message != "":
		quota.Availability = AvailabilityUnavailable
		quota.Note = message
	default:
		quota.Availability = AvailabilityUnavailable
		quota.Note = "provider reported no usage windows"
	}
	return quota
}

// authFailureMarkers are the phrases CodexBar uses when a provider needs
// a credential rather than when it is out of quota. CodexBar tags every
// provider failure with kind "provider", so the message is the only
// signal available; the match is deliberately broad because the cost of a
// false positive (report "auth required" instead of "unavailable") is far
// lower than treating a sign-in problem as exhaustion.
var authFailureMarkers = []string{
	"api key",
	"authenticate",
	"credential",
	"log in",
	"logged in",
	"login",
	"not authorized",
	"oauth",
	"session cookies",
	"session found",
	"session key",
	"sign in",
	"signed in",
	"token missing",
	"unauthorized",
}

func classifyAuthFailure(message string) bool {
	lower := strings.ToLower(message)
	for _, marker := range authFailureMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// mergeFamily folds a second source id into a family that already has a
// reading. A readable entry always beats an unreadable one, so Gemini resolves
// to whichever of gemini/antigravity is actually signed in. When both are
// readable, both budgets bind the family, so the result keeps the windows of
// both. Keeping only the tighter source would forget the other one's limits,
// and they are what counts once the tight window resets.
//
// now excludes each source's expired windows from that comparison — an aliased
// source's stale exhausted window must not beat the other source's active
// reading, or this silently discards the actually-binding source and leaves the
// guardrail closed (codex review on #1218, fourth pass).
func mergeFamily(existing, incoming ProviderQuota, now time.Time) ProviderQuota {
	switch {
	case existing.Availability.Known() && !incoming.Availability.Known():
		return existing
	case !existing.Availability.Known() && incoming.Availability.Known():
		return incoming
	case !existing.Availability.Known() && !incoming.Availability.Known():
		// Neither is usable: keep the more actionable classification.
		if existing.Availability == AvailabilityAuthRequired {
			return existing
		}
		return incoming
	}

	existingWorst, existingOK := existing.MostConstrainedActive(now)
	incomingWorst, incomingOK := incoming.MostConstrainedActive(now)
	switch {
	case !incomingOK:
		return existing
	case !existingOK:
		return incoming
	case incomingWorst.RemainingPercent < existingWorst.RemainingPercent:
		return joinSources(incoming, existing, now)
	}
	return joinSources(existing, incoming, now)
}

// joinSources adds the looser source's windows to the tighter source's entry.
// Each window keeps its own source and sample time, because only the policy that
// reads the snapshot knows how old is too old. A source without a time is as old
// as the dashboard. With three sources, an entry can be joined already.
func joinSources(tight, loose ProviderQuota, generated time.Time) ProviderQuota {
	windows := make([]Window, 0, len(tight.Windows)+len(loose.Windows))
	for _, p := range []*ProviderQuota{&tight, &loose} {
		p.UpdatedAt = firstTime(p.UpdatedAt, generated)
		for _, w := range p.Windows {
			if w.source == "" {
				w.source, w.UpdatedAt = p.SourceID, p.UpdatedAt
			}
			windows = append(windows, w)
		}
	}
	tight.Windows = windows
	if loose.UpdatedAt.After(tight.UpdatedAt) {
		tight.UpdatedAt = loose.UpdatedAt
	}
	return tight
}

// nameBySource marks the windows that a joined entry got from another source.
// Which source is the entry's own is only known after the last join.
func nameBySource(p ProviderQuota) ProviderQuota {
	for i, w := range p.Windows {
		if w.source != "" && w.source != p.SourceID {
			p.Windows[i].ID, p.Windows[i].Label = w.source+"-"+w.ID, w.source+" "+windowName(w)
		}
	}
	return p
}

// parseTime accepts RFC3339 and returns the zero time for anything else,
// including the empty string.
func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
