package validator

import "time"

// Names of the deliverable gates that run in CanStartPhase and
// CanCompletePhase. Each names one check that can reject a transition, so an
// ablation run can switch exactly one of them off. The verification gates
// (GateFailFirst, GateBuild, GateTests, GateCodeVerification) are named in
// ledger.go.
//
// Two kinds of check are deliberately not in this list and so cannot be
// switched off: the phase-order rules, which are the workflow itself, and the
// persona review (GateReview), whose blocking PLAN tier includes the security
// reviewer.
const (
	gateResearchRoute     = "research-route"
	gateResearchRecheck   = "research-recheck"
	gateDeliverableExists = "deliverable-exists"
	gateDeliverableSize   = "deliverable-size"
	gateBuildEvidence     = "build-evidence"
	gateRollbackPlan      = "rollback-plan"
	gateResearchContent   = "research-content"
	gateResearchDecision  = "research-decision"
	gateFrontmatter       = "frontmatter"
	gateMethodologyHash   = "methodology-hash"
	gateQuestions         = "open-questions"
	gatePhaseBoundary     = "phase-boundary"
	gateSpecFreeze        = "spec-freeze"
	gateGitCommitted      = "git-committed"
	gateChildren          = "child-projects"
	gateApproaches        = "plan-approaches"
	gateDesignDocs        = "design-docs"
	gateSpecEARS          = "spec-ears"
	gatePlanDoc           = "plan-doc"
)

// docQualityGate names the document gate validateDocQuality applies to a
// phase, or "" for phases that have none.
func docQualityGate(phaseName string) string {
	switch phaseName {
	case "DESIGN":
		return gateDesignDocs
	case "SPEC":
		return gateSpecEARS
	case "PLAN":
		return gatePlanDoc
	default:
		return ""
	}
}

// run applies one named gate, unless that gate is the one switched off for an
// ablation run. A nil ledger always applies the gate.
func (l *GateLedger) run(gate string, check func() error) error {
	if l == nil || gate == "" {
		return check()
	}
	if l.switchedOff != "" && l.switchedOff == gate {
		return nil
	}
	if l.observe == nil {
		return check()
	}
	began := time.Now()
	err := check()
	l.observe(gate, time.Since(began), err)
	return err
}
