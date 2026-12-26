package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// RESEARCH routing decisions. reuse, adapt and build continue the session;
// redirect (solve it another way: plain code, an existing tool, no agent) and
// delay (not ready: access, data or an owner is missing) stop it before any
// design or build work.
const (
	DecisionReuse    = "reuse"
	DecisionAdapt    = "adapt"
	DecisionBuild    = "build"
	DecisionRedirect = "redirect"
	DecisionDelay    = "delay"
)

var researchDecisions = []string{DecisionReuse, DecisionAdapt, DecisionBuild, DecisionRedirect, DecisionDelay}

// researchDecisionRe matches a "Decision: <word>" line, with optional Markdown
// bold, list markers, or a heading marker in front. Blockquoted lines are not
// matched, because a quoted solution's decision is not this project's.
var researchDecisionRe = regexp.MustCompile(`(?im)^[ \t*#-]*\**Decision:\**\s*\**\s*([a-z]+)`)

const researchDeliverable = "RESEARCH-existing-solutions.md"

// readResearchDecision returns the decision named in the RESEARCH deliverable.
// found is false when the file or the field is absent.
func readResearchDecision(projectDir string) (decision string, found bool, err error) {
	path := filepath.Join(projectDir, researchDeliverable)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	// Same bound as the RESEARCH content checks, applied before reading.
	if info.Size() > maxFileSizeBytes {
		return "", false, fmt.Errorf("%s is larger than the 1MB limit", researchDeliverable)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	matches := researchDecisionRe.FindAllStringSubmatch(string(data), -1)
	if len(matches) == 0 {
		return "", false, nil
	}
	decision = strings.ToLower(matches[0][1])
	for _, m := range matches[1:] {
		if other := strings.ToLower(m[1]); other != decision {
			// Picking one silently could let a session continue past a
			// stop decision, so conflicting lines are an error.
			return "", false, fmt.Errorf("%s names conflicting decisions %q and %q", researchDeliverable, decision, other)
		}
	}
	return decision, true, nil
}

// validateResearchCompletion gates RESEARCH completion. It runs the same
// content checks DESIGN start runs, so sessions whose profile skips DESIGN
// are checked too, and it requires an explicit routing decision.
func validateResearchCompletion(projectDir string, ledger *GateLedger) error {
	const op = "complete RESEARCH"
	if err := ledger.run(gateResearchContent, func() error {
		return validateResearchContentFor(projectDir, op)
	}); err != nil {
		return err
	}
	return ledger.run(gateResearchDecision, func() error {
		return validateResearchDecision(projectDir, op)
	})
}

// validateResearchDecision requires one known routing decision in the
// RESEARCH deliverable.
func validateResearchDecision(projectDir, op string) error {
	decision, found, err := readResearchDecision(projectDir)
	if err != nil {
		return NewValidationError(op, fmt.Sprintf("failed to read %s: %v", researchDeliverable, err), "Check file permissions and try again")
	}
	if !found {
		return NewValidationError(
			op,
			researchDeliverable+" has no routing decision",
			"Add a line 'Decision: <"+strings.Join(researchDecisions, "|")+">'.\n"+
				"  reuse/adapt/build continue the session; redirect means another approach fits better\n"+
				"  (plain code, an existing tool, no agent); delay means it is not ready to build yet.",
		)
	}
	if !slices.Contains(researchDecisions, decision) {
		return NewValidationError(
			op,
			fmt.Sprintf("unknown RESEARCH decision %q", decision),
			"Use one of: "+strings.Join(researchDecisions, ", "),
		)
	}
	return nil
}

// validateResearchRoute stops a session from starting any phase after
// RESEARCH when RESEARCH decided to redirect or delay the work. A RESEARCH
// deliverable written before decisions existed has no decision and continues.
func validateResearchRoute(projectDir, phaseName string) error {
	phases := status.AllPhases()
	if slices.Index(phases, phaseName) <= slices.Index(phases, status.PhaseV2Research) {
		return nil
	}
	decision, found, err := readResearchDecision(projectDir)
	if err != nil {
		// Lite sessions never reach the DESIGN content check, so an
		// unreadable decision must not let the session continue.
		return NewValidationError(
			"start "+phaseName,
			fmt.Sprintf("cannot read the RESEARCH decision: %v", err),
			"Make "+researchDeliverable+" readable and under 1MB, then start the phase again",
		)
	}
	if !found {
		return nil
	}
	if decision != DecisionRedirect && decision != DecisionDelay {
		return nil
	}
	return NewValidationError(
		"start "+phaseName,
		fmt.Sprintf("RESEARCH decided to %s this work, so the session does not continue past RESEARCH", decision),
		"Close the session with 'session end --status abandoned' (redirect) or 'session end --status blocked --reason \"<what is missing>\"' (delay).\n"+
			"  If the decision changed, run 'rewind-to RESEARCH --reason \"<why>\"' and record the new decision.",
	)
}
