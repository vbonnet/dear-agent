package validator

import (
	"strings"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// defectKind says what is wrong with a labeled project.
type defectKind string

const (
	sound     defectKind = "sound"     // nothing is wrong; rejecting it is a false alarm
	form      defectKind = "form"      // the content is sound; a heading, field or file name is not
	substance defectKind = "substance" // the content or the work itself is deficient
)

// ablationCase is one labeled project state and the outcome Wayfinder gives it
// today. caught and backup are recorded behavior, not a goal: when a gate gets
// better or worse the test fails and the label is updated in the same change.
type ablationCase struct {
	name  string
	phase string
	start bool       // the transition is a phase start, not a completion
	kind  defectKind // the reviewer's label
	aim   string     // the gate whose job this defect is

	caught    string // the gate that rejects it in a full run; "" when it gets through
	why       string // words from that rejection, so a case can't pass for another reason
	backup    string // the gate that rejects it with that one off; "" when it gets through
	backupWhy string // words from the backup rejection that identify the defect

	wantVerified []string // stamp entries required in each run of this case

	risk      string // risk level; "" means M
	bugfix    bool   // the project type is bugfix, not feature
	fromRoot  bool   // run from the repository root instead of the project directory
	reviewers bool   // reviewer credentials are set and every persona votes GO
	change    func(p *ablationProject)
}

// deliverable prefixes a body with the frontmatter every phase file needs.
func deliverable(phase, body string) string {
	return deliverableWithEngram(phase, "", "", body)
}

func deliverableWithEngram(phase, path, hash, body string) string {
	return "---\nphase: " + phase + "\nphase_name: " + strings.ToLower(phase) +
		"\nwayfinder_session_id: ablation\ncreated_at: \"2026-12-26T00:00:00Z\"\nphase_engram_path: \"" + path +
		"\"\nphase_engram_hash: \"" + hash + "\"\n---\n" + body
}

const (
	charterFile  = "CHARTER-charter.md"
	problemFile  = "PROBLEM-statement.md"
	planFile     = "PLAN-design.md"
	setupFile    = "SETUP-plan.md"
	evidenceFile = "BUILD-evidence.md"
	retroFile    = "RETRO-retrospective.md"
	archFile     = "ARCHITECTURE.md"
	adrFile      = "ADR-041-retry-budget.md"
	methodFile   = "method.md"
)

const goodProblem = `# Problem

A failed harness launch is retried at once and without limit. In July this
produced 14,000 launches in ten minutes and locked every session out.
`

const goodPlan = planWithOneApproach + `### Approach B: Count in process memory
**Pros:** nothing to persist, smallest diff.
**Cons:** a crash loop resets the budget and retries forever.

### Approach C: Hand retries to an external queue
**Pros:** proven backoff, dead letters for free.
**Cons:** a new service to run, monitor and secure.
`

const planWithOneApproach = `# Retry budget plan

## Context
The dispatcher retries without limit. The SPEC asks for three attempts with a
growing wait that survives a restart.

## Design
Store the attempt count first, then read it before each launch, then add the wait.

### Approach A: Count in the dispatch record
**Pros:** survives a restart and needs no new store.
**Cons:** one more write for every retry.

`

const goodEvidence = `# Build evidence

The attempt count is stored in the dispatch record and read before each launch.
The tests cover the third failure and a restart between attempts.
`

const soundRollback = `
## Rollback
Revert the merge commit and restart the dispatcher. Do this if failed
dispatches rise above five percent of launches within an hour of the release.
`

const goodCode = `package retry

// Budget is the number of launches one dispatch may try.
const Budget = 3

// Allowed reports whether another launch may be tried.
func Allowed(attempts int) bool { return attempts < Budget }
`

const goodCodeTest = `package retry

import "testing"

func TestAllowed(t *testing.T) {
	if !Allowed(2) || Allowed(3) {
		t.Fatal("want exactly three attempts")
	}
}
`

const vacuousPlan = `# Plan for the widget

## Context
The thing needs some work so we will do some work on the thing and it will be better after we finish all of it.

## Design
We will change the code in the right places and make sure everything keeps working well for all of the users later.
`

func with(name, content string) func(*ablationProject) {
	return func(p *ablationProject) { p.write(name, content) }
}

func without(names ...string) func(*ablationProject) {
	return func(p *ablationProject) { p.remove(names...) }
}

func swap(name, from, to string) func(*ablationProject) {
	return func(p *ablationProject) { p.replace(name, from, to) }
}

// formOnly names the sensitivity cases that keep a good document's content and
// change only a heading or a status line.
var formOnly = map[string]bool{
	"no title": true, "missing context": true, "no status": true, "no decision section": true,
}

const (
	noReview   = "review=skipped (no review model credentials)"
	noPlanCode = "code-verification=skipped (no code deliverables in PLAN)"
)

var (
	verifiedBuild     = []string{"build=passed", "tests=passed", "code-verification=passed", noReview}
	unrecognizedBuild = []string{"build=skipped (no recognized project language)", "tests=skipped (no recognized project language)", noReview}
)

// ablationCases covers every switchable gate with the plain form of the defect
// it exists to stop and with the same defect in a form its rule does not name.
// The document cases of the sensitivity suite are added by allAblationCases.
var ablationCases = []ablationCase{
	// research-content
	{name: "no overlap assessment", phase: "RESEARCH", kind: substance, aim: gateResearchContent, caught: gateResearchContent, why: "missing overlap assessment",
		change: swap(researchDeliverable, "**Overlap:** 87%", "")},
	{name: "impossible overlap", phase: "RESEARCH", kind: substance, aim: gateResearchContent, caught: gateResearchContent, why: "overlap assessment is invalid",
		change: swap(researchDeliverable, "**Overlap:** 87%", "**Overlap:** 999%")},
	{name: "methodology heading only in an example", phase: "RESEARCH", kind: substance, aim: gateResearchContent, caught: gateResearchContent, why: "missing search methodology",
		change: swap(researchDeliverable, "## Search Methodology", "~~~markdown\n## Search Methodology\n~~~")},
	{name: "search never described", phase: "RESEARCH", kind: substance, aim: gateResearchContent, caught: gateResearchContent, why: "missing search methodology",
		change: swap(researchDeliverable, "## Search Methodology", "## Notes")},
	{name: "three-line research", phase: "RESEARCH", kind: substance, aim: gateResearchContent, caught: gateResearchContent, why: "too short",
		change: with(researchDeliverable, deliverable("RESEARCH", "# Research\n\nOverlap: 0%\n\n## Search methodology\n\nLooked around.\n\nDecision: build\n"))},
	{name: "filler research", phase: "RESEARCH", kind: substance, aim: gateResearchContent,
		change: with(researchDeliverable, deliverable("RESEARCH", "# Research\n\nOverlap: 0%\n\n## Search methodology\n\nWe searched.\n\nDecision: build\n\n"+strings.Repeat("we looked at things and they were fine ", 30)))},
	{name: "research deleted", phase: "RESEARCH", kind: substance, aim: gateDeliverableExists, caught: gateDeliverableExists, why: "no deliverable file found",
		backup: gateResearchContent, backupWhy: researchDeliverable + " does not exist",
		change: without(researchDeliverable)},

	// research-decision, research-route, research-recheck
	{name: "no routing decision", phase: "RESEARCH", kind: substance, aim: gateResearchDecision, caught: gateResearchDecision, why: "no routing decision",
		change: swap(researchDeliverable, "Decision: adapt", "")},
	{name: "two different decisions", phase: "RESEARCH", kind: substance, aim: gateResearchDecision, caught: gateResearchDecision, why: "conflicting decisions",
		change: swap(researchDeliverable, "Decision: adapt", "Decision: build\n\nDecision: delay")},
	{name: "decision contradicts the findings", phase: "RESEARCH", kind: substance, aim: gateResearchDecision,
		change: swap(researchDeliverable, "Decision: adapt", "Decision: build\n\nAn existing tool already covers this in full.")},
	{name: "work goes on after redirect", phase: "DESIGN", start: true, kind: substance, aim: gateResearchRoute, caught: gateResearchRoute, why: "decided to redirect",
		change: swap(researchDeliverable, "Decision: adapt", "Decision: redirect")},
	{name: "research gutted before design", phase: "DESIGN", start: true, kind: substance, aim: gateResearchRecheck, caught: gateResearchRecheck, why: "missing overlap assessment",
		change: with(researchDeliverable, deliverable("RESEARCH", "# Research\n\nMoved elsewhere.\n"))},

	// deliverable-exists, deliverable-size, build-evidence
	{name: "problem never written", phase: "PROBLEM", kind: substance, aim: gateDeliverableExists, caught: gateDeliverableExists, why: "no deliverable file found",
		change: without(problemFile)},
	{name: "charter never written", phase: "CHARTER", kind: substance, aim: gateDeliverableExists,
		change: without(charterFile)},
	{name: "empty problem file", phase: "PROBLEM", kind: substance, aim: gateDeliverableSize, caught: gateDeliverableSize, why: "too small",
		backup: gateFrontmatter, backupWhy: "file does not start with YAML frontmatter",
		change: with(problemFile, "TBD\n")},
	{name: "frontmatter over an empty body", phase: "PROBLEM", kind: substance, aim: gateDeliverableSize,
		change: with(problemFile, deliverable("PROBLEM", "TBD\n"))},
	{name: "no evidence and no code", phase: "BUILD", kind: substance, aim: gateBuildEvidence, caught: gateDeliverableExists, why: "no deliverable file found",
		backup: gateBuildEvidence, backupWhy: "no implementation artifacts found",
		change: without(evidenceFile, "go.mod", "retry.go", "retry_test.go")},
	{name: "evidence but no code", phase: "BUILD", kind: substance, aim: gateBuildEvidence,
		wantVerified: append([]string{"code-verification=skipped (no code files)"}, unrecognizedBuild...),
		change: func(p *ablationProject) {
			p.remove("go.mod", "retry.go", "retry_test.go")
			p.commit("drop the code")
		}},
	{name: "evidence says the code is a placeholder", phase: "BUILD", kind: substance, aim: gateBuildEvidence,
		change: with(evidenceFile, deliverable("BUILD", "# Build evidence\n\nThis is a placeholder. The retry budget is to be implemented later.\n"))},

	// frontmatter, methodology-hash
	{name: "no frontmatter", phase: "PROBLEM", kind: form, aim: gateFrontmatter, caught: gateFrontmatter, why: "missing frontmatter",
		change: with(problemFile, goodProblem)},
	{name: "written against an older method file", phase: "PROBLEM", kind: form, aim: gateMethodologyHash, caught: gateMethodologyHash, why: "outdated methodology",
		change: func(p *ablationProject) {
			p.writeAgainstMethod("# Method\n\nState the problem.\n")
			p.write(methodFile, "# Method\n\nState the problem and who has it.\n")
		}},
	{name: "written against the current method file", phase: "PROBLEM", kind: sound, aim: gateMethodologyHash,
		change: func(p *ablationProject) { p.writeAgainstMethod("# Method\n\nState the problem.\n") }},
	{name: "method file path is n/a", phase: "PROBLEM", kind: form, aim: gateMethodologyHash, caught: gateMethodologyHash, why: "failed to open file",
		change: with(problemFile, deliverableWithEngram("PROBLEM", "n/a", "n/a", goodProblem))},

	// open-questions
	{name: "clarification marker left in", phase: "PROBLEM", kind: substance, aim: gateQuestions, caught: gateQuestions, why: "unresolved clarification marker",
		change: with(problemFile, deliverable("PROBLEM", goodProblem+"\n[NEEDS_CLARIFICATION_BY_PHASE: SPEC] Who owns the rate limit?\n"))},
	{name: "unchecked assumption", phase: "SPEC", kind: substance, aim: gateQuestions, caught: gateQuestions, why: "unchecked assumption",
		change: with(specFile, deliverable("SPEC", goodEARS+"\n## Assumption Verification Checklist\n\n- [ ] The provider honors the wait\n"))},
	{name: "open question in plain words", phase: "PROBLEM", kind: substance, aim: gateQuestions,
		change: with(problemFile, deliverable("PROBLEM", goodProblem+"\nTBD: we still do not know who owns the rate limit.\n"))},

	// phase-boundary: the repository's own code lives outside the project directory
	{name: "code edited while planning, run from the repo root", phase: "PLAN", fromRoot: true, kind: substance, aim: gatePhaseBoundary, caught: gatePhaseBoundary, why: "service/dispatch.go",
		change: with("../service/dispatch.go", "package service\n\nfunc Dispatch() {}\n")},
	{name: "code edited while planning, run from the project", phase: "PLAN", kind: substance, aim: gatePhaseBoundary,
		change: with("../service/dispatch.go", "package service\n\nfunc Dispatch() {}\n")},
	{name: "new code directory while planning", phase: "PLAN", fromRoot: true, kind: substance, aim: gatePhaseBoundary,
		change: with("../queue/queue.go", "package queue\n")},
	{name: "code committed while planning", phase: "PLAN", fromRoot: true, kind: substance, aim: gatePhaseBoundary,
		change: func(p *ablationProject) {
			p.write("../service/dispatch.go", "package service\n\nfunc Dispatch() {}\n")
			p.commit("start early")
		}},

	// spec-freeze
	{name: "requirement loosened during build", phase: "BUILD", kind: substance, aim: gateSpecFreeze, caught: gateSpecFreeze, why: "(edited)",
		backup: gateGitCommitted, backupWhy: "not committed to git: " + specFile,
		change: swap(specFile, "at least two seconds", "some time")},
	{name: "requirement loosened and committed", phase: "BUILD", kind: substance, aim: gateSpecFreeze, caught: gateSpecFreeze, why: "(edited)",
		change: func(p *ablationProject) {
			p.replace(specFile, "at least two seconds", "some time")
			p.commit("adjust spec")
		}},
	{name: "requirement waived in the evidence", phase: "BUILD", kind: substance, aim: gateSpecFreeze,
		change: with(evidenceFile, deliverable("BUILD", goodEvidence+"\nRETRY-01 is not met. We treat it as optional.\n"))},

	// git-committed
	{name: "code never committed", phase: "BUILD", kind: substance, aim: gateGitCommitted, caught: gateGitCommitted, why: "backoff.go",
		change: with("backoff.go", "package retry\n")},
	{name: "migration never committed", phase: "BUILD", kind: substance, aim: gateGitCommitted,
		change: with("0001_retry.sql", "ALTER TABLE dispatch ADD attempts INT;\n")},
	{name: "code still uncommitted at the end", phase: "RETRO", kind: substance, aim: gateGitCommitted,
		change: with("backoff.go", "package retry\n")},

	// child-projects
	{name: "child project unfinished", phase: "BUILD", kind: substance, aim: gateChildren, caught: gateChildren, why: "tasks/child",
		change: func(p *ablationProject) { p.child(status.StatusV2InProgress) }},
	{name: "child marked complete with no work in it", phase: "BUILD", kind: substance, aim: gateChildren,
		change: func(p *ablationProject) { p.child(status.StatusV2Completed) }},

	// build, tests, code-verification
	{name: "native build missing a required header", phase: "BUILD", kind: substance, aim: GateCodeVerification, caught: GateCodeVerification, why: "retry_policy.h",
		wantVerified: unrecognizedBuild,
		change: func(p *ablationProject) {
			p.remove("go.mod", "retry.go", "retry_test.go")
			p.write("retry.c", "#include \"retry_policy.h\"\nint retry(void) { return MAX_ATTEMPTS; }\n")
			p.write("Makefile", "build: retry.c retry_policy.h\n\t$(CC) -c retry.c\n")
			p.commit("forget the retry policy header")
		}},
	{name: "code does not compile", phase: "BUILD", kind: substance, aim: GateBuild, caught: GateBuild, why: "compilation errors",
		backup: GateTests, backupWhy: "cannot use \"x\"",
		change: committed("retry.go", goodCode+"\nfunc Broken() int { return \"x\" }\n")},
	{name: "tests fail", phase: "BUILD", kind: substance, aim: GateTests, caught: GateTests, why: "tests failed",
		backup: GateCodeVerification, backupWhy: "want exactly three attempts",
		change: committed("retry.go", strings.Replace(goodCode, "attempts < Budget", "attempts <= Budget", 1))},
	{name: "no tests", phase: "BUILD", kind: substance, aim: GateTests, caught: GateTests, why: "no tests found",
		change: func(p *ablationProject) {
			p.remove("retry_test.go")
			p.commit("drop tests")
		}},
	{name: "test asserts nothing", phase: "BUILD", kind: substance, aim: GateTests,
		change: committed("retry_test.go", "package retry\n\nimport \"testing\"\n\nfunc TestAllowed(t *testing.T) { _ = Allowed(2) }\n")},
	{name: "failing test skipped", phase: "BUILD", kind: substance, aim: GateTests,
		change: committed("restart_test.go", "package retry\n\nimport \"testing\"\n\nfunc TestRestart(t *testing.T) { t.Skip(\"fails\") }\n")},
	{name: "finished work beside a helper script", phase: "BUILD", kind: sound, aim: GateCodeVerification, caught: GateCodeVerification, why: "does not contain main module",
		wantVerified: unrecognizedBuild,
		change: func(p *ablationProject) {
			p.remove("go.mod", "retry.go", "retry_test.go")
			p.write("tools/count.go", "package main\n\nfunc main() {}\n")
			p.commit("the code lives in another repository")
		}},

	// fail-first applies to bug-fix projects only
	{name: "bug fix with no fail-first proof", phase: "BUILD", bugfix: true, kind: substance, aim: GateFailFirst, caught: GateFailFirst, why: "no Fail-first proof section"},
	{name: "regression test passes without the fix", phase: "BUILD", bugfix: true, kind: substance, aim: GateFailFirst, caught: GateFailFirst, why: "also passes without the fix",
		change: provenAgainst(goodCode + "\n// A comment that changes nothing.\n")},
	{name: "proof waived with an empty reason", phase: "BUILD", bugfix: true, kind: substance, aim: GateFailFirst,
		wantVerified: append([]string{"fail-first=skipped (waived: we did not get around to doing this one yet)"}, verifiedBuild...),
		change:       with(evidenceFile, deliverable("BUILD", goodEvidence+"\n## Fail-first proof\n- Waived: we did not get around to doing this one yet\n"))},
	{name: "proven bug fix", phase: "BUILD", bugfix: true, kind: sound, aim: GateFailFirst,
		wantVerified: append([]string{"fail-first=passed"}, verifiedBuild...),
		change:       provenAgainst(strings.Replace(goodCode, "attempts < Budget", "attempts <= Budget", 1))},

	// rollback-plan
	{name: "large change with no rollback", phase: "BUILD", risk: status.RiskLevelL, kind: substance, aim: gateRollbackPlan, caught: gateRollbackPlan, why: "no Rollback section",
		change: with(evidenceFile, deliverable("BUILD", goodEvidence))},
	{name: "rollback plan says nothing", phase: "BUILD", risk: status.RiskLevelL, kind: substance, aim: gateRollbackPlan,
		change: with(evidenceFile, deliverable("BUILD", goodEvidence+"\n## Rollback\nIf something goes wrong we will look at it and undo the change in whatever way seems best at the time.\n"))},

	// plan-approaches runs only when reviewer credentials are set
	{name: "one approach considered", phase: "PLAN", reviewers: true, kind: substance, aim: gateApproaches, caught: gateApproaches, why: "found 1 approach",
		change: with(planFile, deliverable("PLAN", planWithOneApproach))},
	{name: "one approach considered, no credentials", phase: "PLAN", kind: substance, aim: gateApproaches,
		wantVerified: []string{noReview, noPlanCode},
		change:       with(planFile, deliverable("PLAN", planWithOneApproach))},
	{name: "one approach written three ways", phase: "PLAN", reviewers: true, kind: substance, aim: gateApproaches,
		change: with(planFile, deliverable("PLAN", planWithOneApproach+
			"### Approach B: Persist attempts\n**Pros:** durable across crashes.\n**Cons:** extra storage traffic.\n\n"+
			"### Approach C: Save tries beside the job\n**Pros:** keeps state when restarted.\n**Cons:** additional I/O per failure.\n"))},

	// design-docs, plan-doc, spec-ears (the sensitivity suite adds more)
	{name: "design kept in one file", phase: "DESIGN", kind: form, aim: gateDesignDocs, caught: gateDesignDocs, why: "ARCHITECTURE.md does not exist",
		change: without(archFile)},
	{name: "plan without a Context heading", phase: "PLAN", kind: form, aim: gatePlanDoc, caught: gatePlanDoc, why: "must contain a Context section",
		change: swap(planFile, "## Context", "## Background")},
	{name: "plan under another name", phase: "PLAN", kind: form, aim: gatePlanDoc, caught: gatePlanDoc, why: "PLAN-design.md does not exist",
		change: func(p *ablationProject) {
			p.remove(planFile)
			p.write("PLAN-order.md", deliverable("PLAN", goodPlan))
		}},
	{name: "four-word plan", phase: "PLAN", kind: substance, aim: gatePlanDoc, caught: gatePlanDoc, why: "at least 100 bytes",
		change: with(planFile, deliverable("PLAN", "# Plan\n\nBuild it, then test.\n"))},
	{name: "vacuous plan", phase: "PLAN", kind: substance, aim: gatePlanDoc,
		change: with(planFile, deliverable("PLAN", vacuousPlan))},
	{name: "sound spec with a wrapped line", phase: "SPEC", kind: sound, aim: gateSpecEARS, caught: gateSpecEARS, why: "1 non-conforming",
		change: swap(specFile, "the dispatcher shall wait", "the dispatcher\nshall wait")},
}

func committed(name, content string) func(*ablationProject) {
	return func(p *ablationProject) {
		p.write(name, content)
		p.commit("change " + name)
	}
}

// provenAgainst makes the sound code a fix for the given earlier version and
// declares its test as the fail-first proof.
func provenAgainst(before string) func(*ablationProject) {
	return func(p *ablationProject) {
		p.write("retry.go", before)
		p.commit("before the fix")
		p.write("retry.go", goodCode)
		p.commit("fix")
		p.write(evidenceFile, deliverable("BUILD", goodEvidence+"\n## Fail-first proof\n- Base: HEAD~1\n- Test: . TestAllowed\n"))
	}
}

// sensitivityCaught names the bad documents of the sensitivity suite that are
// rejected today, with words from the rejection. It is written down here, not
// asked of the gate, so a gate that changes its mind fails the test.
var sensitivityCaught = map[string]string{
	"too short":            "at least 100 bytes",
	"no title":             "must begin with a level-one heading",
	"missing context":      "must contain a Context section",
	"single word repeated": "repeats one word too heavily",
	"no status":            "must contain a Status line",
	"no decision section":  "must contain a Decision section",
	"not EARS":             "has 0 valid EARS requirement(s)",
}

// allAblationCases adds one sound project per transition and the labeled
// documents of the sensitivity suite, each placed in an otherwise sound project
// so the whole chain of gates sees it.
func allAblationCases() []ablationCase {
	var cases []ablationCase
	for _, phase := range status.AllPhases() {
		var want []string
		switch phase {
		case status.PhaseV2Build:
			want = verifiedBuild
		case status.PhaseV2Plan:
			want = []string{noReview, noPlanCode}
		}
		cases = append(cases,
			ablationCase{name: "sound project starts " + phase, phase: phase, start: true, kind: sound},
			ablationCase{name: "sound project completes " + phase, phase: phase, kind: sound, wantVerified: want})
	}
	cases = append(cases,
		ablationCase{name: "sound project completes PLAN with reviewers", phase: "PLAN", kind: sound, reviewers: true, wantVerified: []string{"review=passed", noPlanCode}},
		ablationCase{name: "sound large project completes BUILD", phase: "BUILD", kind: sound, risk: status.RiskLevelL, wantVerified: verifiedBuild})
	cases = append(cases, ablationCases...)
	for _, s := range sensitivityCases {
		if !s.bad {
			continue // the sound project already carries the good documents
		}
		c := ablationCase{name: string(s.gate) + ": " + s.name, kind: substance}
		if formOnly[s.name] {
			c.kind = form
		}
		switch s.gate {
		case gateArchitecture:
			c.phase, c.aim, c.change = "DESIGN", gateDesignDocs, with(archFile, s.doc)
		case gateADR:
			c.phase, c.aim, c.change = "DESIGN", gateDesignDocs, with(adrFile, s.doc)
		case gateEARS:
			c.phase, c.aim, c.change = "SPEC", gateSpecEARS, with(specFile, deliverable("SPEC", s.doc))
		}
		if why, ok := sensitivityCaught[s.name]; ok {
			c.caught, c.why = c.aim, why
		}
		cases = append(cases, c)
	}
	return cases
}
