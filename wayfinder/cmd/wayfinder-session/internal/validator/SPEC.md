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

**WFVALID-15** When a phase after SPEC is completed and the latest SPEC completion recorded a snapshot, the system shall reject completion if any `SPEC-*.md` deliverable was added, removed, or edited since that snapshot.

**WFVALID-16** When a build, test, code-verification, or review gate does not run its command or provider, the system shall record the gate as skipped with a reason instead of counting it as passed.

**WFVALID-17** When an advisory review gate lets a completion through with a result other than PASSED, the system shall record the review as not passed with that result instead of counting it as passed.

**WFVALID-18** When RESEARCH is completed, the system shall apply the RESEARCH content checks and require a `Decision:` line naming reuse, adapt, build, redirect, or delay.

**WFVALID-19** When a phase after RESEARCH is started and the RESEARCH deliverable names a redirect or delay decision, the system shall reject the start.

**WFVALID-20** When BUILD is completed at risk level L or XL, the system shall require a `Rollback` heading in a `BUILD-*.md` deliverable with at least 15 words under it, including its subsections and fenced code blocks, and shall not treat lines inside fenced code blocks as headings.

**WFVALID-26** When BUILD is completed for a bugfix session, the system shall run each test declared under a `Fail-first proof` heading in a `BUILD-*.md` deliverable, and require it and its package to pass on HEAD and the test to fail on the merge base of HEAD and the declared base once HEAD's Go test files are laid over that base.

**WFVALID-27** When HEAD's Go test files stop a declared test's package from building on the base, the system shall retry with only the file that declares the test and changed `testdata` laid over the base.

**WFVALID-28** When a declared test still does not build, is skipped, does not run, or does not finish on the base, the system shall reject completion rather than count that as the test failing.

**WFVALID-29** When a bugfix BUILD waives the fail-first proof, the system shall require a reason of at least eight words, print that reason to standard error, and record the gate as skipped with that reason.

**WFVALID-30** When the fail-first proof runs, the system shall test committed code in a temporary copy of the repository, and leave the declared repository's files, index, refs, and worktree list unchanged, also when that copy lies inside the repository.

**WFVALID-31** When the fail-first proof runs a declared test, the system shall give that run a new copy of the repository, with a clean Git status and no remote, and its own temporary directory.

**WFVALID-32** When a declared test passes on the base but its package then fails and no other test does, as with a leak check in `TestMain`, the system shall count that as the test failing.

**WFVALID-33** When a declared test fails on the base, the system shall print that run's output, shortened to a fixed limit, to standard error.

**WFVALID-34** When a fail-first test run ends, reaches its time limit, or is interrupted, the system shall stop the processes left in its process group on Unix systems, and remove the temporary copy when the proof ends.

## Traceability

- Tests: `wayfinder/cmd/wayfinder-session/internal/validator/*_test.go`
- Fail-first proof: `fail_first_gate_test.go` runs the real gate against temporary Git repositories. No BDD change, with reason: the gate adds no command or flag, and those tests already exercise each outcome through `git` and `go test`.
- Cross-surface BDD: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
