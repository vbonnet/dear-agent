package validator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/claudecli"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// personaReviewTimeout bounds one provider-backed persona review. The gate is
// advisory or blocking, never open-ended.
const personaReviewTimeout = 5 * time.Minute

// gateReviewTimeout bounds all persona reviews of one gate. A claude-cli
// call is bounded at 5 minutes and runs two at a time, so the largest gate
// (three personas, two rounds) fits with room for a retry.
const gateReviewTimeout = 15 * time.Minute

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
func ValidateGate(projectDir, phaseName string, st *status.StatusV2, ledger *GateLedger) error {
	gate := NewMultiPersonaGate(projectDir, st)

	// Get gate configuration for this phase
	config := gate.getGateConfig(phaseName)

	// If no gate (Tier 0), skip validation
	if config.Tier == GateTierNone {
		return nil
	}

	reviewer, skipReason, err := selectReviewer(os.Getenv)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			"multi-persona review backend unavailable: "+err.Error(),
			"Install or update Claude Code and log in, or unset "+ReviewBackendEnv+" to use the default backend",
		)
	}
	if reviewer == nil {
		fmt.Fprintf(os.Stderr, "⚠️  Skipping multi-persona gate (%s)\n", skipReason)
		ledger.skip(GateReview, "no review model credentials")
		return nil
	}
	return gate.run(phaseName, config, reviewer, gateReviewTimeout, ledger)
}

// run reviews the deliverable with reviewer, bounded by timeout, and
// enforces the gate decision.
func (g *MultiPersonaGate) run(phaseName string, config *GateConfig, reviewer personaReviewer, timeout time.Duration, ledger *GateLedger) error {
	// Check if Lateral Thinking required
	if config.LateralThinkingRequired {
		if err := g.validateLateralThinking(phaseName); err != nil {
			return err
		}
	}

	review := func(parent context.Context) error {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		fmt.Fprintf(os.Stderr, "Running multi-persona review of %s: %d persona(s) via %s, up to %s...\n",
			phaseName, len(config.RequiredPersonas), reviewer.name(), timeout)
		result := g.executeReview(ctx, phaseName, config, reviewer)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fmt.Fprintf(os.Stderr, "⚠️  Multi-persona review stopped after %s; unfinished reviews recorded no vote\n", timeout)
		}
		return g.recordReview(result, config, ledger)
	}
	// The external reviewer already runs under boundedexec. An outer
	// handler would intercept the signal that boundedexec re-raises.
	if _, external := reviewer.(externalCLIReviewer); external {
		return review(context.Background())
	}
	// Keep signal identity separate from the review deadline. A signal
	// during CLI cleanup must still end Wayfinder with that signal.
	return untilInterrupted(review)
}

func (g *MultiPersonaGate) recordReview(result *GateResult, config *GateConfig, ledger *GateLedger) error {
	// Enforce gate decision rules
	if err := g.enforceGate(result, config); err != nil {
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
func (g *MultiPersonaGate) executeReview(ctx context.Context, phaseName string, config *GateConfig, reviewer personaReviewer) *GateResult {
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

	// Collect votes from personas, at most reviewer.concurrency() at a time.
	// Votes keep the RequiredPersonas order; a failed review records no vote.
	// A usage limit stops the remaining reviews: they would fail the same way.
	personas := config.RequiredPersonas
	results := make([]*Vote, len(personas))
	slots := make(chan struct{}, max(1, reviewer.concurrency()))
	reviewCtx, stopReviews := context.WithCancel(ctx)
	defer stopReviews()
	var usageLimit sync.Once
	var wg sync.WaitGroup
	for i, persona := range personas {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
			case <-reviewCtx.Done():
				return
			}
			defer func() { <-slots }()
			if reviewCtx.Err() != nil {
				return
			}
			vote, err := reviewer.review(reviewCtx, persona, deliverablePath, phaseName)
			switch {
			case err == nil:
				results[i] = vote
			case errors.Is(err, claudecli.ErrUsageLimit):
				usageLimit.Do(func() {
					fmt.Fprintf(os.Stderr, "⚠️  Claude usage limit reached; stopping the remaining persona reviews: %v\n", err)
					stopReviews()
				})
			case reviewCtx.Err() != nil && ctx.Err() == nil:
				// Cancelled after a usage limit; already reported.
			default:
				// If persona review fails, treat as abstain
				fmt.Fprintf(os.Stderr, "⚠️  Persona %s review failed: %v\n", persona, err)
			}
		})
	}
	wg.Wait()

	var votes []Vote
	var blockers []string
	for _, vote := range results {
		if vote == nil {
			continue
		}
		votes = append(votes, *vote)

		// Collect blockers from NO-GO votes
		if vote.Verdict == "NO-GO" && len(vote.Blockers) > 0 {
			blockers = append(blockers, vote.Blockers...)
		}
	}

	// Aggregate votes based on gate tier
	return g.aggregateVotes(votes, blockers, config)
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
				"Resolve all concerns before proceeding",
			)
		}

	case GateTierAdvisory:
		// Tier 2: Majority GO recommended (non-blocking warning)
		// Advisory gates are non-blocking by default (warning only)
		switch result.Status {
		case "CAUTION":
			fmt.Fprintf(os.Stderr, "⚠️  Gate CAUTION: %s\n", result.Message)
			fmt.Fprintf(os.Stderr, "Recommended: resolve concerns before proceeding.\n")
		case "CONDITIONAL":
			fmt.Fprintf(os.Stderr, "⚠️  Gate CONDITIONAL: no persona reviews completed (%s)\n", result.Message)
			fmt.Fprintf(os.Stderr, "The advisory gate did not check this deliverable.\n")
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
			Blockers: []string{"Unable to collect persona reviews"},
		}
	}

	// Count verdicts
	goCount := 0
	noGoCount := 0
	abstainCount := 0

	for _, vote := range votes {
		switch vote.Verdict {
		case "GO":
			goCount++
		case "NO-GO":
			noGoCount++
		case "ABSTAIN":
			abstainCount++
		}
	}

	// Apply tier-based decision rules
	//nolint:exhaustive // intentional partial: handles the relevant subset
	switch config.Tier {
	case GateTierBlocking:
		// Tier 1 (blocking / mandatory-approval) gate. This is a
		// fail-CLOSED control: the phase transition may proceed ONLY when
		// every required persona has explicitly voted GO. Anything short
		// of unanimous, explicit approval from the required reviewers must
		// NOT pass.
		//
		// Verdict handling:
		//   - NO-GO from any persona      -> BLOCKED (resolve blockers)
		//   - All required personas GO    -> PASSED
		//   - Otherwise (any ABSTAIN, or
		//     a required persona's review
		//     failed so no vote recorded) -> CONDITIONAL (needs resolution)
		//
		// ABSTAIN is deliberately NOT treated as approval and deliberately
		// does NOT lower the approval threshold. Treating "declined to
		// opine" (or a failed/errored review) as consent is a fail-open
		// vulnerability: a required reviewer who abstains -- or whose
		// review crashes -- would otherwise silently let the gate pass on
		// fewer affirmative votes than required. The required-persona count
		// is the fixed denominator; abstentions never shrink it.
		required := len(config.RequiredPersonas)

		if noGoCount > 0 {
			return &GateResult{
				Status:   "BLOCKED",
				Message:  fmt.Sprintf("%d persona(s) voted NO-GO (Tier 1 gate requires all GO)", noGoCount),
				Votes:    votes,
				Blockers: blockers,
			}
		}

		// PASSED only when every required persona explicitly voted GO:
		// no objections, no abstentions, and one GO per required persona.
		// Note goCount is bounded above by len(votes) <= required, so a
		// missing vote from a failed review keeps goCount < required and
		// the gate stays closed.
		if noGoCount == 0 && abstainCount == 0 && goCount == required {
			return &GateResult{
				Status:   "PASSED",
				Message:  fmt.Sprintf("All %d required persona(s) voted GO", required),
				Votes:    votes,
				Blockers: []string{},
			}
		}

		return &GateResult{
			Status:   "CONDITIONAL",
			Message:  fmt.Sprintf("Insufficient approvals: %d/%d required personas voted GO (%d abstained or did not vote)", goCount, required, required-goCount),
			Votes:    votes,
			Blockers: []string{"Not all required personas approved"},
		}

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

// invokePersonaReview calls multi-persona-review CLI to get persona vote
//
//nolint:gocyclo // reason: linear multi-persona gate with one branch per persona
func invokePersonaReview(ctx context.Context, persona, deliverablePath, phaseName string) (*Vote, error) {
	// Build command arguments
	args := []string{
		deliverablePath,
		"-p", persona,
		"-f", "json",
		"--no-dedupe",
		"--no-colors",
	}

	// Auto-detect AI provider based on environment variables
	// Priority: VertexAI (VERTEX_PROJECT_ID) > Anthropic (ANTHROPIC_API_KEY)
	vertexProject := os.Getenv("VERTEX_PROJECT_ID")
	vertexLocation := os.Getenv("VERTEX_LOCATION")
	vertexModel := os.Getenv("VERTEX_MODEL")
	anthropicKey := os.Getenv("ANTHROPIC_API_KEY")

	switch {
	case vertexProject != "":
		// Determine if using Claude via VertexAI or Gemini
		isClaude := vertexModel != "" && strings.Contains(vertexModel, "claude")

		if isClaude {
			// Use Claude via VertexAI Anthropic publisher
			args = append(args, "--provider", "vertexai-claude")
			args = append(args, "--vertex-project", vertexProject)
			if vertexLocation != "" {
				args = append(args, "--vertex-location", vertexLocation)
			} else {
				// Default to us-east5 for Claude (where it's available)
				args = append(args, "--vertex-location", "us-east5")
			}
			args = append(args, "--model", vertexModel)
		} else {
			// Use Gemini via VertexAI
			args = append(args, "--provider", "vertexai")
			args = append(args, "--vertex-project", vertexProject)
			if vertexLocation != "" {
				args = append(args, "--vertex-location", vertexLocation)
			} else {
				// Default to us-central1 for Gemini
				args = append(args, "--vertex-location", "us-central1")
			}
			if vertexModel != "" {
				args = append(args, "--model", vertexModel)
			}
		}
	case anthropicKey != "":
		// Use Anthropic (default provider, no extra flags needed)
		args = append(args, "--provider", "anthropic")
	default:
		// No provider configured - will likely fail, but let multi-persona-review handle the error
		return nil, fmt.Errorf("no AI provider configured: set VERTEX_PROJECT_ID (for VertexAI) or ANTHROPIC_API_KEY (for Anthropic)")
	}

	// Call multi-persona-review CLI under a wall-clock bound: a provider that
	// stalls must not stall phase completion.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timeout := personaReviewTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
		if timeout <= 0 {
			return nil, context.DeadlineExceeded
		}
	}
	res := boundedexec.Command{
		Label:   "multi-persona review (" + persona + ")",
		Name:    "multi-persona-review",
		Args:    args,
		Timeout: timeout,
	}.Run()
	if res.TimedOut {
		return nil, fmt.Errorf("multi-persona-review timed out after %s", timeout)
	}
	if res.Err != nil {
		return nil, fmt.Errorf("multi-persona-review failed: %w (output: %s)", res.Err, res.Output)
	}
	output := []byte(res.Output)

	// Parse JSON output
	var review struct {
		Personas []personaReview `json:"personas"`
	}

	if err := json.Unmarshal(output, &review); err != nil {
		return nil, fmt.Errorf("failed to parse review JSON: %w", err)
	}

	if len(review.Personas) == 0 {
		return nil, fmt.Errorf("no persona results in review output")
	}

	return deriveVote(review.Personas[0], persona, phaseName), nil
}

// personaFinding / personaReview are the named decode targets for the
// multi-persona-review JSON. They were anonymous structs inline in
// invokePersonaReview; naming them lets deriveVote be unit-tested without
// shelling out to the external CLI.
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
