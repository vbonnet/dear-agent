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

**WFVALID-09** When unresolved clarification markers, required unchecked assumptions, or pending questions exist, the system shall reject completion.

**WFVALID-10** When a skipped phase precedes the requested phase, the system shall gate on the nearest preceding non-skipped phase.

**WFVALID-11** When a provider review is unavailable, the system shall report that boundary without manufacturing a passing result.

**WFVALID-12** When a project without a completed lifecycle state is evaluated for parent completion, the system shall require every canonical non-skipped waypoint to be present and completed.

**WFVALID-13** When BUILD or RETRO completion validates Git state, the system shall allow the current phase artifact to reach the scoped completion commit while rejecting untracked artifacts from earlier phases and untracked BUILD source code.

**WFVALID-14** When `phase_engram_path` is relative, the system shall resolve it against the Wayfinder project directory before hashing while continuing to accept absolute and home-relative paths.

Only exact `~` and `~` followed by a platform path separator are home-relative. Other leading-tilde path components are project-relative.

**WFVALID-15** When a multi-persona gate runs with `WAYFINDER_REVIEW_BACKEND=claude-cli`, the system shall obtain each required persona's review through the Claude Code CLI login and shall not use an API key or provider configured in user settings or the parent environment.

**WFVALID-16** When a multi-persona gate runs with no review backend selected and no API key or Vertex AI configuration, the system shall skip the gate and name the `WAYFINDER_REVIEW_BACKEND=claude-cli` opt-in instead of falling back to the CLI.

**WFVALID-17** When `WAYFINDER_REVIEW_BACKEND` names an unknown backend, the system shall reject completion of a gated phase.

**WFVALID-18** When `WAYFINDER_REVIEW_BACKEND=claude-cli` is set and the `claude` CLI is missing or lacks an isolation option the reviews rely on, the system shall reject completion of a gated phase.

**WFVALID-19** When the `claude-cli` backend reviews a gate, the system shall run at most two persona reviews at once.

**WFVALID-20** When a persona reviewer reports that the deliverable contains text trying to direct the review, the system shall record a NO-GO vote for that persona.

**WFVALID-21** When persona reviews start, the system shall print the phase, the number of personas and the review backend.

**WFVALID-22** When persona reviews have not finished within the gate time limit, the system shall stop them and record no vote for them.

**WFVALID-23** When an interrupt or termination signal arrives during persona reviews, the system shall stop the reviews and reject completion of the phase.

**WFVALID-24** When no persona review completes on an advisory gate, the system shall print a warning that the deliverable was not reviewed.

**WFVALID-25** When a persona review reports a usage limit, the system shall stop the remaining persona reviews of that gate and print one usage-limit warning.

## Traceability

- Tests: `wayfinder/cmd/wayfinder-session/internal/validator/*_test.go`
- Cross-surface BDD: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
