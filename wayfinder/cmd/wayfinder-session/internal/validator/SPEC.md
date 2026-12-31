# Wayfinder validator requirements specification

<!-- Last audited at: 2026-07-17 -->

**Status:** Active
**Scope:** Deterministic start and completion gates.

## EARS requirements

**WFVALID-01** When a phase start is requested, the system shall accept only a named phase and require the nearest preceding non-skipped phase to be complete.

**WFVALID-02** When DESIGN is started, the system shall require bounded `RESEARCH-existing-solutions.md` content with a visible overlap analysis between 0% and 100%, a visible search methodology Markdown heading when reuse is incomplete, and at least 200 words outside comments and code blocks.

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

**WFVALID-47** When the build, test, or code-verification gate runs a Go command, the system shall pass on to it only the `GOFLAGS` entries, whether set in the environment or with `go env -w`, that configure how modules are fetched or the commit's files are compiled, and shall drop every other entry, so that no inherited entry can choose which tests run, keep them from running, or replace what is built; the system shall split the value on any white space, newlines included, as the go command does, and the code-verification gate shall reuse a cached pass only when the entries passed on are the same as for the run that recorded it.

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

**WFVALID-31** When the fail-first proof runs a declared test, the system shall give that run a new copy of the repository, with a clean Git status and no remote, its own temporary directory, and no `go.work` file from outside the copy that the environment names.

**WFVALID-32** When a declared test passes on the base but its package then fails and no other test does, as with a leak check in `TestMain`, the system shall count that as the test failing.

**WFVALID-33** When a declared test fails on the base, the system shall print that run's output, shortened to a fixed limit, to standard error.

**WFVALID-34** When a fail-first test run ends, reaches its time limit, or is interrupted, the system shall stop the processes left in its process group on Unix systems, and remove the temporary copy when the proof ends.

## BDD Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
- Package tests: `wayfinder/cmd/wayfinder-session/internal/validator/*_test.go`
- Bounded execution (WFVALID-21 to WFVALID-24): `wayfinder/cmd/wayfinder-session/internal/boundedexec/*_test.go`, which declares this SPEC as its owner through `SPEC.owner`
- Fail-first proof (WFVALID-26 to WFVALID-34): `fail_first_gate_test.go` and `fail_first_isolation_test.go` run the real gate against temporary Git repositories, and `fail_first_interrupt_test.go` covers WFVALID-21 and WFVALID-24 for it. No BDD change, with reason: the gate adds no command or flag, and those tests already exercise each outcome through `git` and `go test`.
- Inherited GOFLAGS (WFVALID-47): `go_env_test.go` runs the real build and test gates against temporary Go modules with `GOFLAGS` set in the environment, across lines, and in a go env file, and runs Gate 9 twice to show that a pass cached without a build tag is not reused once `GOFLAGS` adds it, runs Gate 9 while a go env file changes after each `go env` probe to show that the cached pass names the flags its build and tests used, and runs a child in another directory to show that the gates set `GOFLAGS` alone, so the child keeps its own `PWD` and every other inherited variable. No BDD change, with reason: the gates add no command or flag, and those tests run `go build` and `go test` themselves.
