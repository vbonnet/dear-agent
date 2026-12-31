package validator

import (
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// Validator provides pre-transition validation logic
type Validator struct {
	status *status.StatusV2
	ledger *GateLedger
}

// NewValidator creates a new Validator with the current status
func NewValidator(s *status.StatusV2) *Validator {
	return &Validator{
		status: s,
		ledger: &GateLedger{},
	}
}

// Ledger returns which verification gates ran or were skipped during the
// most recent CanCompletePhase call.
func (v *Validator) Ledger() *GateLedger {
	return v.ledger
}

// CanStartPhase validates if a phase can be started
// Returns ValidationError if:
// - Phase is already in_progress or completed
// - Previous phase is not completed
// - Phase doesn't exist in AllPhases()
// - DESIGN phase attempted without valid RESEARCH content
//
//nolint:gocyclo // reason: linear phase precondition checker
func (v *Validator) CanStartPhase(phaseName, projectDir string) error {
	allPhases := status.AllPhases()

	// Validate phase exists
	phaseIdx := -1
	for i, phase := range allPhases {
		if phase == phaseName {
			phaseIdx = i
			break
		}
	}
	if phaseIdx == -1 {
		return NewValidationError(
			"start "+phaseName,
			"phase does not exist in Wayfinder workflow",
			"Use a valid phase: "+joinPhases(allPhases),
		)
	}
	if v.status.IsPhaseSkipped(phaseName) {
		return NewValidationError(
			"start "+phaseName,
			"phase is configured to be skipped",
			"Continue with the next required phase instead",
		)
	}

	// Check if phase is already started or completed
	existingPhase := v.status.FindPhase(phaseName)
	if existingPhase != nil {
		if existingPhase.Status == status.PhaseStatusInProgress {
			return NewValidationError(
				"start "+phaseName,
				"phase is already in progress",
				"Complete the phase first with 'complete-phase "+phaseName+"'",
			)
		}
		if existingPhase.Status == status.PhaseStatusCompleted {
			return NewValidationError(
				"start "+phaseName,
				"phase is already completed",
				"Use 'rewind-to "+phaseName+"' if you want to restart this phase",
			)
		}
	}

	// For first phase (CHARTER), no previous phase to check
	if phaseIdx == 0 {
		return nil
	}

	// Resolve the previous phase that actually gates this one, walking back over any
	// phases the harness profile skips (ProfileLite skips DESIGN/SPEC/PLAN — ce-12pl /
	// MVD T2.2) or the roadmap phase (SETUP) when skip_roadmap is enabled. This mirrors
	// how the navigation layer (StatusV2.NextWaypoint) advances past skipped phases.
	prevIdx := phaseIdx - 1
	for prevIdx >= 0 && v.isPhaseSkippedForStart(allPhases[prevIdx]) {
		prevIdx--
	}
	if prevIdx < 0 {
		// Every preceding phase is skipped by the profile, so nothing gates this one.
		return nil
	}
	prevPhaseName := allPhases[prevIdx]

	prevPhase := v.status.FindPhase(prevPhaseName)
	if prevPhase == nil || prevPhase.Status != status.PhaseStatusCompleted {
		return NewValidationError(
			"start "+phaseName,
			"previous phase "+prevPhaseName+" is not completed",
			"Complete "+prevPhaseName+" first with 'complete-phase "+prevPhaseName+"'",
		)
	}

	// A RESEARCH decision to redirect or delay ends the path here.
	if err := v.ledger.run(gateResearchRoute, func() error {
		return validateResearchRoute(projectDir, phaseName)
	}); err != nil {
		return err
	}

	// DESIGN requires validated RESEARCH content.
	if phaseName == "DESIGN" {
		return v.ledger.run(gateResearchRecheck, func() error {
			return validateResearchContent(projectDir)
		})
	}

	return nil
}

// isPhaseSkippedForStart reports whether the given phase is skipped for the purpose
// of resolving the previous gating phase. A phase is skipped when the harness profile
// lists it (ProfileLite skips DESIGN/SPEC/PLAN) or when it is the roadmap phase (SETUP)
// and skip_roadmap is enabled.
func (v *Validator) isPhaseSkippedForStart(phase string) bool {
	if slices.Contains(v.status.GetSkipPhases(), phase) {
		return true
	}
	if v.status.GetSkipRoadmap() && phase == status.PhaseV2Setup {
		return true
	}
	return false
}

// CanCompletePhase validates if a phase can be completed
// Returns ValidationError if:
// - Phase is not currently in_progress
// - Phase was never started
// - Deliverable file is missing or invalid (size, frontmatter, hash)
// - BUILD implementation is missing (for BUILD phase)
func (v *Validator) CanCompletePhase(phaseName, projectDir, hashMismatchReason string) error {
	v.ledger = v.ledger.next()
	// Basic validations
	if err := v.validatePhaseExists(phaseName); err != nil {
		return err
	}
	if err := v.validatePhaseStarted(phaseName); err != nil {
		return err
	}
	if err := v.validatePhaseInProgress(phaseName); err != nil {
		return err
	}

	// Deliverable validations
	if err := v.runDeliverableValidations(projectDir, phaseName); err != nil {
		return err
	}

	// Content validations
	if err := v.runContentValidations(projectDir, phaseName, hashMismatchReason); err != nil {
		return err
	}

	// Gate validations
	if err := v.runGateValidations(projectDir, phaseName); err != nil {
		return err
	}

	// The gates above run project builds and tests, which could rewrite a
	// SPEC file, so the freeze is checked again once they have finished.
	return v.runSpecFreeze(projectDir, phaseName)
}

// runSpecFreeze applies the SPEC freeze gate.
func (v *Validator) runSpecFreeze(projectDir, phaseName string) error {
	return v.ledger.run(gateSpecFreeze, func() error {
		return v.validateAcceptanceFrozen(projectDir, phaseName)
	})
}

// validatePhaseExists checks if phase exists in Wayfinder workflow.
func (v *Validator) validatePhaseExists(phaseName string) error {
	allPhases := status.AllPhases()
	for _, phase := range allPhases {
		if phase == phaseName {
			return nil
		}
	}
	return NewValidationError(
		"complete "+phaseName,
		"phase does not exist in Wayfinder workflow",
		"Use a valid phase: "+joinPhases(allPhases),
	)
}

// validatePhaseStarted checks if phase was started.
func (v *Validator) validatePhaseStarted(phaseName string) error {
	existingPhase := v.status.FindPhase(phaseName)
	if existingPhase == nil {
		return NewValidationError(
			"complete "+phaseName,
			"phase was never started",
			"Start the phase first with 'start-phase "+phaseName+"'",
		)
	}
	return nil
}

// validatePhaseInProgress checks if phase is in_progress status.
func (v *Validator) validatePhaseInProgress(phaseName string) error {
	existingPhase := v.status.FindPhase(phaseName)
	if existingPhase.Status != status.PhaseStatusInProgress {
		if existingPhase.Status == status.PhaseStatusCompleted {
			return NewValidationError(
				"complete "+phaseName,
				"phase is already completed",
				"Use 'rewind-to "+phaseName+"' if you want to restart this phase",
			)
		}
		return NewValidationError(
			"complete "+phaseName,
			"phase is not in progress (current status: "+existingPhase.Status+")",
			"Start the phase first with 'start-phase "+phaseName+"'",
		)
	}
	return nil
}

// runDeliverableValidations runs deliverable file validations.
func (v *Validator) runDeliverableValidations(projectDir, phaseName string) error {
	if err := v.ledger.run(gateDeliverableExists, func() error {
		return validateDeliverableExists(projectDir, phaseName)
	}); err != nil {
		return err
	}
	if err := v.ledger.run(gateDeliverableSize, func() error {
		return validateDeliverableSize(projectDir, phaseName)
	}); err != nil {
		return err
	}
	if phaseName == "BUILD" {
		if err := v.ledger.run(gateBuildEvidence, func() error {
			return validateBuildImplementation(projectDir)
		}); err != nil {
			return err
		}
		return v.ledger.run(gateRollbackPlan, func() error {
			return validateRollbackPlan(projectDir, v.status)
		})
	}
	return nil
}

// runContentValidations runs content and methodology validations.
func (v *Validator) runContentValidations(projectDir, phaseName, hashMismatchReason string) error {
	if phaseName == status.PhaseV2Research {
		if err := validateResearchCompletion(projectDir, v.ledger); err != nil {
			return err
		}
	}
	if err := validateMethodologyFreshness(projectDir, phaseName, hashMismatchReason, v.ledger); err != nil {
		return err
	}
	if err := v.ledger.run(gateQuestions, func() error {
		return validatePhaseQuestions(projectDir, phaseName)
	}); err != nil {
		return err
	}
	if err := v.ledger.run(gatePhaseBoundary, func() error {
		return v.validatePhaseBoundaries(phaseName, projectDir)
	}); err != nil {
		return err
	}
	return v.runSpecFreeze(projectDir, phaseName)
}

// runGateValidations runs completion gate validations.
func (v *Validator) runGateValidations(projectDir, phaseName string) error {
	if err := v.ledger.run(gateGitCommitted, func() error {
		return validateGitCommitStatus(projectDir, phaseName)
	}); err != nil {
		return err
	}
	if err := v.ledger.run(GateFailFirst, func() error {
		return validateFailFirstProof(projectDir, phaseName, v.status, v.ledger)
	}); err != nil {
		return err
	}
	if err := validateCompilation(projectDir, phaseName, v.ledger); err != nil {
		return err
	}
	if err := v.ledger.run(gateChildren, func() error {
		return CheckChildrenComplete(projectDir)
	}); err != nil {
		return NewValidationError(
			"complete "+phaseName,
			"child projects must be completed first",
			err.Error()+"\n\nComplete all child projects before completing parent phase.",
		)
	}
	if err := ValidateGate(projectDir, phaseName, v.status, v.ledger); err != nil {
		return err
	}
	// Documentation quality gate for SPEC and PLAN phases
	if err := v.ledger.run(docQualityGate(phaseName), func() error {
		return validateDocQuality(phaseName, projectDir)
	}); err != nil {
		return err
	}
	// Gate 9: Code verification gate for all phases with code deliverables
	return v.ledger.run(GateCodeVerification, func() error {
		return validateCodeDeliverables(phaseName, projectDir, v.ledger)
	})
}

// CanRewindTo validates if can rewind to target phase
// Returns ValidationError if:
// - Target phase is after current phase (not a rewind)
// - Target phase doesn't exist
// - Target phase is not completed (can't rewind to pending)
func (v *Validator) CanRewindTo(targetPhase string) error {
	allPhases := status.AllPhases()

	// Validate target phase exists
	targetIdx := -1
	for i, phase := range allPhases {
		if phase == targetPhase {
			targetIdx = i
			break
		}
	}
	if targetIdx == -1 {
		return NewValidationError(
			"rewind to "+targetPhase,
			"phase does not exist in Wayfinder workflow",
			"Use a valid phase: "+joinPhases(allPhases),
		)
	}

	// Get current phase index
	currentIdx := -1
	currentPhase := v.status.GetCurrentPhase()
	if currentPhase != "" {
		for i, phase := range allPhases {
			if phase == currentPhase {
				currentIdx = i
				break
			}
		}
	}

	// Validate target is before current (is actually a rewind)
	if currentIdx != -1 && targetIdx >= currentIdx {
		return NewValidationError(
			"rewind to "+targetPhase,
			"target phase is not before current phase (not a rewind)",
			"Current phase is "+currentPhase+". Use 'start-phase' to move forward",
		)
	}

	// Validate target phase is completed
	targetPhaseData := v.status.FindPhase(targetPhase)
	if targetPhaseData == nil {
		return NewValidationError(
			"rewind to "+targetPhase,
			"target phase was never started",
			"Cannot rewind to a phase that was never completed",
		)
	}
	if targetPhaseData.Status != status.PhaseStatusCompleted {
		return NewValidationError(
			"rewind to "+targetPhase,
			"target phase is not completed (current status: "+targetPhaseData.Status+")",
			"Can only rewind to completed phases",
		)
	}

	return nil
}

// joinPhases joins phase names with commas for error messages
func joinPhases(phases []string) string {
	return strings.Join(phases, ", ")
}
