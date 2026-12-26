# Wayfinder validator requirements specification

<!-- Last audited at: 2026-07-17 -->

**Status:** Active
**Scope:** Deterministic start and completion gates.

## EARS requirements

**WFVALID-01** When a phase start is requested, the system shall accept only a named phase and require the nearest preceding non-skipped phase to be complete.

**WFVALID-02** When DESIGN is started, the system shall require bounded `RESEARCH-existing-solutions.md` content with overlap analysis, search methodology when reuse is incomplete, and at least 200 words.

**WFVALID-03** When phase completion is requested, the system shall require that phase to be in progress and a substantive canonical deliverable to exist.

**WFVALID-04** When SPEC is completed, the system shall validate strict EARS requirements without a model provider.

**WFVALID-05** When required design or plan review is configured, the system shall apply it to the canonical artifact and preserve deterministic gates.

**WFVALID-06** When a pre-BUILD phase contains modified source code, the system shall reject completion as a phase-boundary violation.

**WFVALID-07** When BUILD is completed, the system shall require implementation evidence and reject placeholder-only claims.

**WFVALID-08** When code verification runs, the system shall contain paths, bound file sizes and execution time, and require successful applicable commands.

**WFVALID-21** When a gate runs an external command, the system shall detach standard input, bound the wall-clock duration such that the bound holds even when a descendant process keeps the output pipes open, and report progress while the command runs.

**WFVALID-22** When a gate's external command ends, the system shall distinguish a command that exceeded its wall-clock bound from one that failed on its own, and shall report an ordinary failure with its own exit status and the end of its captured output.

**WFVALID-23** When a gate's external command exceeds its wall-clock bound on a platform that provides process groups, the system shall terminate the command's descendant processes as well as the process it started; where the platform provides no process groups, the system shall terminate only the direct child and shall not claim descendant termination.

**WFVALID-24** When an interrupt or termination signal reaches the system while a gate's external command runs or is being torn down, the system shall terminate the command and then end with that signal rather than continuing the phase transition.

**WFVALID-25** When a phase produces no code deliverables, the system shall not run the project build and test commands for that phase.

**WFVALID-09** When unresolved clarification markers, required unchecked assumptions, or pending questions exist, the system shall reject completion.

**WFVALID-10** When a skipped phase precedes the requested phase, the system shall gate on the nearest preceding non-skipped phase.

**WFVALID-11** When a provider review is unavailable, the system shall report that boundary without manufacturing a passing result.

**WFVALID-12** When a project without a completed lifecycle state is evaluated for parent completion, the system shall require every canonical non-skipped waypoint to be present and completed.

**WFVALID-13** When BUILD or RETRO completion validates Git state, the system shall allow the current phase artifact to reach the scoped completion commit while rejecting untracked artifacts from earlier phases and untracked BUILD source code.

**WFVALID-14** When `phase_engram_path` is relative, the system shall resolve it against the Wayfinder project directory before hashing while continuing to accept absolute and home-relative paths.

Only exact `~` and `~` followed by a platform path separator are home-relative. Other leading-tilde path components are project-relative.

**WFVALID-15** When a phase after SPEC is completed and the latest SPEC completion recorded a snapshot, the system shall reject completion if any `SPEC-*.md` deliverable was added, removed, or edited since that snapshot.

**WFVALID-16** When a build, test, code-verification, or review gate does not run its command or provider, the system shall record the gate as skipped with a reason instead of counting it as passed.

**WFVALID-17** When an advisory review gate lets a completion through with a result other than PASSED, the system shall record the review as not passed with that result instead of counting it as passed.

**WFVALID-18** When RESEARCH is completed, the system shall apply the RESEARCH content checks and require a `Decision:` line naming reuse, adapt, build, redirect, or delay.

**WFVALID-19** When a phase after RESEARCH is started and the RESEARCH deliverable names a redirect or delay decision, the system shall reject the start.

**WFVALID-20** When BUILD is completed at risk level L or XL, the system shall require a `Rollback` heading in a `BUILD-*.md` deliverable with at least 15 words under it, including its subsections and fenced code blocks, and shall not treat lines inside fenced code blocks as headings.

**WFVALID-35** When RESEARCH is completed, the system shall require a `Prior lessons` heading in `RESEARCH-existing-solutions.md` with an answer after both a `Searched:` and a `Found:` field, shall accept `none` as what was found, and shall not count an unfilled `<placeholder>` as an answer.

**WFVALID-36** When a phase after RESEARCH is started, the system shall not re-check the Prior lessons section, so a session that completed RESEARCH before the requirement existed continues.

## Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
- Package tests: `wayfinder/cmd/wayfinder-session/internal/validator/*_test.go`
- Bounded execution (WFVALID-21 to WFVALID-24): `wayfinder/cmd/wayfinder-session/internal/boundedexec/*_test.go`, which declares this SPEC as its owner through `SPEC.owner`
