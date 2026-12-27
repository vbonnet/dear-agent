package validator

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// personaReviewTimeout bounds one provider-backed persona review. The gate is
// advisory or blocking, never open-ended.
const personaReviewTimeout = 5 * time.Minute

// GateTier represents the enforcement level of a gate
type GateTier int

// GateTier values controlling enforcement strictness.
const (
	GateTierNone     GateTier = 0 // No gate (skip review)
	GateTierAdvisory GateTier = 2 // Advisory gate (recommended but non-blocking)
	GateTierBlocking GateTier = 1 // Blocking gate (mandatory approval)
)

// Vote represents a persona's vote on a phase deliverable
type Vote struct {
	Persona         string    `json:"persona"`
	Phase           string    `json:"phase"`
	Timestamp       time.Time `json:"timestamp"`
	Verdict         string    `json:"verdict"`         // GO | NO-GO | ABSTAIN
	Confidence      string    `json:"confidence"`      // HIGH | MEDIUM | LOW
	Severity        string    `json:"severity"`        // CRITICAL | HIGH | MEDIUM | LOW
	Rationale       string    `json:"rationale"`       // Why this verdict
	Blockers        []string  `json:"blockers"`        // Critical issues to resolve
	Recommendations []string  `json:"recommendations"` // Suggestions
	// CanBlock is the persona's own power to stop work, from the persona
	// registry. A NO-GO without it is advice. The backend that ran the
	// review never sets it.
	CanBlock bool   `json:"can_block"`
	Backend  string `json:"backend,omitempty"`
}

// GateResult represents the result of a gate check
type GateResult struct {
	Status   string   `json:"status"` // PASSED | BLOCKED | CONDITIONAL | CAUTION
	Message  string   `json:"message"`
	Votes    []Vote   `json:"votes"`
	Blockers []string `json:"blockers"` // Aggregated blockers from NO-GO votes
}

// GateConfig defines gate configuration for phase transitions
type GateConfig struct {
	PhaseTransition         string // e.g., "SPEC_to_PLAN"
	Tier                    GateTier
	RequiredPersonas        []string // Must review
	OptionalPersonas        []string // May review based on detection
	LateralThinkingRequired bool
}

// MultiPersonaGate implements Multi-Persona Review Gates
type MultiPersonaGate struct {
	projectDir string
	status     *status.StatusV2
	reviewer   personaReviewer
}

// NewMultiPersonaGate creates a new Multi-Persona gate validator
func NewMultiPersonaGate(projectDir string, st *status.StatusV2) *MultiPersonaGate {
	return &MultiPersonaGate{
		projectDir: projectDir,
		status:     st,
	}
}

// ValidateGate checks if a phase transition passes the Multi-Persona Review Gate
// Returns ValidationError if gate is BLOCKED or CONDITIONAL
//
// A review that cannot run because no credentials are configured is skipped
// and recorded, never blocking: a machine with neither a Claude login nor an
// API key still completes phases. A review that was set up to run and then
// broke is not a skip; on a blocking gate it holds the phase.
func ValidateGate(projectDir, phaseName string, st *status.StatusV2, ledger *GateLedger) error {
	gate := NewMultiPersonaGate(projectDir, st)

	// Get gate configuration for this phase
	config := gate.getGateConfig(phaseName)

	// If no gate (Tier 0), skip validation
	if config.Tier == GateTierNone {
		return nil
	}

	backends, err := resolveReviewBackends()
	if err != nil {
		return gate.reviewBroken(config, ledger, "review backend misconfigured: "+err.Error())
	}
	if len(backends) == 0 {
		fmt.Fprintf(os.Stderr, "⚠️  Skipping multi-persona gate: no review credentials (sign in to Claude Code, set %s or %s, or configure Vertex AI)\n",
			reviewpersona.OAuthTokenEnv, reviewpersona.APIKeyEnv)
		ledger.skip(GateReview, "no review model credentials")
		return nil
	}
	gate.reviewer = newReviewer(backends)

	// Check if Lateral Thinking required
	if config.LateralThinkingRequired {
		if err := gate.validateLateralThinking(phaseName); err != nil {
			return err
		}
	}

	// Execute Multi-Persona Review
	result := gate.executeReview(phaseName, config)
	if result.Status == statusUnavailable {
		fmt.Fprintf(os.Stderr, "⚠️  Skipping multi-persona gate: %s\n", result.Message)
		ledger.skip(GateReview, result.Message)
		return nil
	}

	// Enforce gate decision rules
	if err := gate.enforceGate(result, config); err != nil {
		return err
	}
	// An advisory gate lets CAUTION and CONDITIONAL results through, but a
	// review that rejected the deliverable or never ran is not a pass.
	if result.Status == "PASSED" {
		ledger.pass(GateReview, "")
	} else {
		ledger.notPassed(GateReview, strings.ToLower(result.Status)+": "+result.Message)
	}
	return nil
}

// resolveReviewBackends and newReviewer are seams for tests, which must
// never reach a real model.
var (
	resolveReviewBackends = func() ([]reviewpersona.Backend, error) {
		return reviewpersona.Resolve(reviewpersona.Env{Getenv: os.Getenv, LookPath: exec.LookPath})
	}
	newReviewer = newPersonaReviewer
)

// statusUnavailable marks a review that never started because every backend
// turned down its credentials. It is a skip, not a result.
const statusUnavailable = "UNAVAILABLE"

// reviewBroken reports a review that was meant to run and could not. A
// blocking gate holds the phase; an advisory gate warns and records it.
func (g *MultiPersonaGate) reviewBroken(config *GateConfig, ledger *GateLedger, why string) error {
	if config.Tier == GateTierBlocking {
		return NewValidationError("gate enforcement", "Gate CONDITIONAL: "+why,
			"Fix the review setup and re-run complete-phase")
	}
	fmt.Fprintf(os.Stderr, "⚠️  Gate CAUTION: %s\n", why)
	ledger.notPassed(GateReview, why)
	return nil
}

// getGateConfig returns the gate configuration for a given phase
func (g *MultiPersonaGate) getGateConfig(phaseName string) *GateConfig {
	// Phase-gate mapping (from OSS-EBR-34 spec)
	gateConfigs := map[string]*GateConfig{
		// Tier 1 (Blocking) Gates
		"PLAN": {
			PhaseTransition:         "PLAN_to_SETUP",
			Tier:                    GateTierBlocking,
			RequiredPersonas:        []string{"tech-lead", "security-engineer", "qa-engineer"},
			OptionalPersonas:        []string{"ml-engineer", "fintech-compliance", "data-privacy"},
			LateralThinkingRequired: true,
		},

		// Tier 2 (Advisory) Gates
		"SPEC": {
			PhaseTransition:         "SPEC_to_PLAN",
			Tier:                    GateTierAdvisory,
			RequiredPersonas:        []string{"product-manager", "tech-lead"},
			LateralThinkingRequired: false,
		},
		"SETUP": {
			PhaseTransition:         "SETUP_to_BUILD",
			Tier:                    GateTierAdvisory,
			RequiredPersonas:        []string{"tech-lead", "qa-engineer"},
			LateralThinkingRequired: false,
		},
		"BUILD": {
			PhaseTransition:         "BUILD_to_RETRO",
			Tier:                    GateTierAdvisory,
			RequiredPersonas:        []string{"qa-engineer", "tech-lead"},
			LateralThinkingRequired: false,
		},
	}

	config, exists := gateConfigs[phaseName]
	if !exists {
		// No gate configured for this phase (Tier 0)
		return &GateConfig{Tier: GateTierNone}
	}

	return config
}

// validateLateralThinking checks if deliverable contains ≥3 distinct approaches
func (g *MultiPersonaGate) validateLateralThinking(phaseName string) error {
	// Read phase deliverable
	deliverablePath := filepath.Join(g.projectDir, phaseName+"-"+strings.ToLower(strings.Replace(phaseName, "S", "step", 1))+".md")

	// PLAN → PLAN-design.md
	if phaseName == "PLAN" {
		deliverablePath = filepath.Join(g.projectDir, "PLAN-design.md")
	}

	data, err := os.ReadFile(deliverablePath)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("failed to read deliverable: %v", err),
			"Ensure deliverable file exists before completing phase",
		)
	}

	content := string(data)

	// Use enhanced Lateral Thinking validator (checks quality + distinctness)
	return validateLateralThinkingEnhanced(content, phaseName, deliverablePath)
}

// executeReview invokes personas to review the deliverable
func (g *MultiPersonaGate) executeReview(phaseName string, config *GateConfig) *GateResult {
	// Build deliverable path
	deliverablePath := filepath.Join(g.projectDir, phaseName+"-"+strings.ToLower(strings.Replace(phaseName, "S", "step", 1))+".md")

	// Map phase to deliverable filename
	deliverableMap := map[string]string{
		"SPEC":  "SPEC-solution-requirements.md",
		"PLAN":  "PLAN-design.md",
		"SETUP": "SETUP-plan.md",
		"BUILD": "BUILD-implementation.md",
	}

	if filename, exists := deliverableMap[phaseName]; exists {
		deliverablePath = filepath.Join(g.projectDir, filename)
	}

	content, err := os.ReadFile(deliverablePath)
	if err != nil {
		return &GateResult{
			Status:   "CONDITIONAL",
			Message:  fmt.Sprintf("cannot read %s for review: %v", filepath.Base(deliverablePath), err),
			Blockers: []string{"Deliverable unreadable"},
		}
	}

	// Collect votes from personas
	var votes []Vote
	var blockers []string

	broken := false

	for _, persona := range config.RequiredPersonas {
		vote, err := g.reviewer(persona, filepath.Base(deliverablePath), string(content), phaseName)
		if errors.Is(err, reviewpersona.ErrNoCredentials) {
			// Credentials ran out, so the remaining personas cannot run
			// either. That is a skip only when nothing already collected
			// argues against the deliverable: a NO-GO from a persona that
			// can block, or a review that broke, still decides the gate.
			if !broken && !hasBlockingNoGo(votes) {
				return &GateResult{Status: statusUnavailable, Message: err.Error()}
			}
			blockers = append(blockers, fmt.Sprintf("%s review could not run: %v", persona, err))
			break
		}
		if err != nil {
			// A broken review casts no vote. On a blocking gate the
			// missing GO keeps the gate closed (see aggregateVotes).
			fmt.Fprintf(os.Stderr, "⚠️  Persona %s review failed: %v\n", persona, err)
			blockers = append(blockers, fmt.Sprintf("%s review failed: %v", persona, err))
			broken = true
			continue
		}

		votes = append(votes, *vote)

		// Collect blockers from NO-GO votes of personas that can block
		if vote.Verdict == "NO-GO" && vote.CanBlock && len(vote.Blockers) > 0 {
			blockers = append(blockers, vote.Blockers...)
		}
	}

	// Aggregate votes based on gate tier
	return g.aggregateVotes(votes, blockers, config)
}

// hasBlockingNoGo reports whether any collected vote is a NO-GO from a
// persona that can block.
func hasBlockingNoGo(votes []Vote) bool {
	for _, v := range votes {
		if v.Verdict == "NO-GO" && v.CanBlock {
			return true
		}
	}
	return false
}

// enforceGate applies decision rules based on gate tier and votes
func (g *MultiPersonaGate) enforceGate(result *GateResult, config *GateConfig) error {
	switch config.Tier {
	case GateTierBlocking:
		// Tier 1: ALL personas must vote GO
		if result.Status == "BLOCKED" {
			return NewValidationError(
				"gate enforcement",
				"Gate BLOCKED: "+result.Message,
				strings.Join(result.Blockers, "\n")+"\n\nResolve all blockers and re-run complete-phase",
			)
		}
		if result.Status == "CONDITIONAL" {
			return NewValidationError(
				"gate enforcement",
				"Gate CONDITIONAL: "+result.Message,
				strings.Join(result.Blockers, "\n")+"\n\nResolve all concerns before proceeding",
			)
		}

	case GateTierAdvisory:
		// Tier 2: Majority GO recommended (non-blocking warning)
		if result.Status == "CAUTION" {
			fmt.Fprintf(os.Stderr, "⚠️  Gate CAUTION: %s\n", result.Message)
			fmt.Fprintf(os.Stderr, "Recommended: resolve concerns before proceeding.\n")
			// Advisory gates are non-blocking by default (warning only)
		}

	case GateTierNone:
		// No enforcement
		return nil
	}

	return nil
}

// aggregateVotes applies decision rules to collected votes
func (g *MultiPersonaGate) aggregateVotes(votes []Vote, blockers []string, config *GateConfig) *GateResult {
	if len(votes) == 0 {
		// No votes collected (all personas abstained or failed)
		return &GateResult{
			Status:   "CONDITIONAL",
			Message:  "No persona votes collected (review failures)",
			Votes:    votes,
			Blockers: append([]string{"Unable to collect persona reviews"}, blockers...),
		}
	}

	// Count verdicts
	goCount := 0
	noGoCount := 0
	for _, vote := range votes {
		switch vote.Verdict {
		case "GO":
			goCount++
		case "NO-GO":
			noGoCount++
		}
	}

	// Apply tier-based decision rules
	//nolint:exhaustive // intentional partial: handles the relevant subset
	switch config.Tier {
	case GateTierBlocking:
		return aggregateBlocking(votes, blockers, config)

	case GateTierAdvisory:
		// Tier 2: Majority GO recommended (tie counts as CAUTION)
		if noGoCount >= goCount && noGoCount > 0 {
			return &GateResult{
				Status:   "CAUTION",
				Message:  fmt.Sprintf("Majority concerns: %d NO-GO vs %d GO", noGoCount, goCount),
				Votes:    votes,
				Blockers: blockers,
			}
		}

		return &GateResult{
			Status:   "PASSED",
			Message:  fmt.Sprintf("Majority approved: %d GO vs %d NO-GO", goCount, noGoCount),
			Votes:    votes,
			Blockers: []string{},
		}
	}

	// Tier 0 (should never reach here, but default to PASSED)
	return &GateResult{
		Status:   "PASSED",
		Message:  "No gate enforcement (Tier 0)",
		Votes:    votes,
		Blockers: []string{},
	}
}

// aggregateBlocking decides a Tier 1 (blocking) gate. It is fail-closed: the
// phase proceeds only when every required persona that can block has
// explicitly voted GO.
//
//   - NO-GO from a persona that can block -> BLOCKED (resolve blockers)
//   - every blocking persona voted GO     -> PASSED
//   - otherwise (an ABSTAIN, or a review
//     that failed so no vote was cast)    -> CONDITIONAL
//
// A persona whose can_block is false never holds the gate: its NO-GO is
// advice and its missing vote does not count. ABSTAIN and a failed review
// are never approval and never shrink the quorum, which is the fixed set of
// required personas that can block. A gate with no such persona cannot pass.
func aggregateBlocking(votes []Vote, blockers []string, config *GateConfig) *GateResult {
	quorum := map[string]bool{}
	for _, id := range config.RequiredPersonas {
		if reviewpersona.CanBlock(id) {
			quorum[id] = true
		}
	}
	approved, blocking := 0, 0
	for _, vote := range votes {
		if !quorum[vote.Persona] {
			continue
		}
		switch vote.Verdict {
		case "GO":
			approved++
		case "NO-GO":
			blocking++
		}
	}
	required := len(quorum)
	switch {
	case blocking > 0:
		return &GateResult{
			Status:   "BLOCKED",
			Message:  fmt.Sprintf("%d persona(s) that can block voted NO-GO (Tier 1 gate requires all GO)", blocking),
			Votes:    votes,
			Blockers: blockers,
		}
	case required > 0 && approved == required:
		return &GateResult{
			Status:   "PASSED",
			Message:  fmt.Sprintf("All %d required persona(s) that can block voted GO", required),
			Votes:    votes,
			Blockers: []string{},
		}
	case required == 0:
		return &GateResult{
			Status:   "CONDITIONAL",
			Message:  "No required persona can block, so this blocking gate cannot pass",
			Votes:    votes,
			Blockers: []string{"Gate configuration names no persona that can block"},
		}
	}
	return &GateResult{
		Status:   "CONDITIONAL",
		Message:  fmt.Sprintf("Insufficient approvals: %d/%d required personas voted GO (%d abstained or did not vote)", approved, required, required-approved),
		Votes:    votes,
		Blockers: append([]string{"Not all required personas approved"}, blockers...),
	}
}

// personaFinding / personaReview are the shape deriveVote reads. They mirror
// reviewpersona.Review so deriveVote stays unit-testable on its own.
type personaFinding struct {
	Severity    string   `json:"severity"`
	Message     string   `json:"message"`
	Suggestions []string `json:"suggestions"`
}

type personaReview struct {
	Name     string           `json:"name"`
	Findings []personaFinding `json:"findings"`
	Summary  string           `json:"summary"`
}

// deriveVote converts one persona's review into a Vote.
//
// Fail-closed (PR #18 gemini security P0): the prior code initialised
// verdict/confidence to a passing state and treated *zero findings* as an
// unconditional GO/HIGH. An empty findings list is ambiguous — it means
// either "reviewed and clean" OR "the review never really ran" (model
// refused, truncated/empty output, empty deliverable). Resolving that
// ambiguity toward GO is fail-open: a degenerate review silently passed
// the gate.
//
// Now the vote starts at ABSTAIN/LOW (a non-approval that does not count
// toward the GO quorum a Tier-1 gate requires) and is only promoted to GO
// when there is positive evidence a real review happened: a non-empty
// rationale (Summary). A degenerate empty review stays ABSTAIN, which the
// aggregator turns into CONDITIONAL ("human must look") rather than PASSED.
func deriveVote(pr personaReview, persona, phaseName string) *Vote {
	// Fail-closed defaults: if no branch below establishes a clean or
	// blocking outcome, the vote is a non-approving ABSTAIN.
	verdict, confidence, severity := "ABSTAIN", "LOW", "HIGH"
	var blockers []string
	var recommendations []string

	criticalCount := 0
	highCount := 0

	for _, finding := range pr.Findings {
		switch strings.ToUpper(finding.Severity) {
		case "CRITICAL":
			criticalCount++
			blockers = append(blockers, finding.Message)
		case "HIGH":
			highCount++
			blockers = append(blockers, finding.Message)
		case "MEDIUM":
			recommendations = append(recommendations, finding.Message)
		case "LOW":
			recommendations = append(recommendations, finding.Message)
		}

		// Add suggestions
		recommendations = append(recommendations, finding.Suggestions...)
	}

	switch {
	case criticalCount > 0 || highCount > 0:
		verdict = "NO-GO"
		if criticalCount > 0 {
			severity = "CRITICAL"
			confidence = "HIGH"
		} else {
			severity = "HIGH"
			confidence = "MEDIUM"
		}
	case len(pr.Findings) == 0:
		// Zero findings is an approval ONLY if the reviewer actually
		// produced a rationale. An empty Summary means the persona block
		// was degenerate — keep the fail-closed ABSTAIN default rather
		// than converting "nothing came back" into GO/HIGH.
		if strings.TrimSpace(pr.Summary) != "" {
			verdict = "GO"
			severity = "LOW"
			confidence = "HIGH"
		}
	default:
		// Only MEDIUM/LOW findings — non-blocking by severity policy.
		verdict = "GO"
		severity = "MEDIUM"
		confidence = "MEDIUM"
	}

	return &Vote{
		Persona:         persona,
		Phase:           phaseName,
		Timestamp:       time.Now(),
		Verdict:         verdict,
		Confidence:      confidence,
		Severity:        severity,
		Rationale:       pr.Summary,
		Blockers:        blockers,
		Recommendations: recommendations,
	}
}
