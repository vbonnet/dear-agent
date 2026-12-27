# Wayfinder command requirements specification

<!-- Last audited at: 2026-07-17 -->

**Status:** Active
**Scope:** Operator-facing Cobra commands under `wayfinder session`.

## EARS requirements

**WFCMD-01** When the session command tree is built, the system shall register start, status, next-phase, start-phase, complete-phase, rewind-to, end, lifecycle, task, coordination, sandbox, archive-stats, and lessons commands.

**WFCMD-02** When a command receives a phase, the system shall accept only a named canonical phase.

**WFCMD-03** When a command receives an invalid outcome, project type, risk, task state, or lifecycle state, the system shall reject it before persistence.

**WFCMD-04** When `start --force` is requested, the system shall require a non-empty reason.

**WFCMD-05** When a command changes lifecycle state, the system shall use canonical status parsing and atomic persistence.

**WFCMD-06** When help is rendered, the system shall describe only registered commands, flags, and the named phase sequence.

**WFCMD-07** When AI-facing README or skill shell examples are committed, the repository shall parse each Wayfinder invocation against the active Cobra command and flag tree.

**WFCMD-08** When retired compatibility commands are requested, the system shall report that they are unknown.

**WFCMD-09** When SETUP starts, or when BUILD starts after SETUP was skipped, the system shall create a tracking bead if none exists and shall preserve the phase transition when tracker creation is unavailable.

**WFCMD-10** When required archive, trace, or Git commit persistence for a rewind fails, the system shall return an explicit error and shall not report the rewind operation as successful.

**WFCMD-11** When `session start` receives a project directory outside a Git work tree, the system shall reject the request before creating any lifecycle artifact.

**WFCMD-12** When a deterministic pre-rewind archive input is invalid, the system shall reject the rewind before mutating canonical status or appending rewind trace evidence.

**WFCMD-13** While a rewind transition is in progress for a project, the system shall reject a concurrent rewind before parsing or mutating that project's lifecycle state.

**WFCMD-14** When a rewind transition lock is created, the system shall place it in the project's owned internal metadata namespace so home, cache, profile, temporary-directory, symlink, and case aliases cannot select a second lock namespace.

**WFCMD-15** When `.wayfinder`, its lock directory, or its rewind lock file is a symbolic link, reparse point, non-directory parent, non-regular file, or multiply linked file, the system shall reject lock admission rather than open or create a lock outside the owned project namespace.

**WFCMD-16** When a lifecycle command stages a canonical marker or phase artifact, the system shall obey the repository's ignore policy: a path the repository ignores and does not already track shall be left untracked rather than force-added.

**WFCMD-17** When a lifecycle command skips every candidate artifact, the system shall not report that a Git commit was created.

**WFCMD-18** When a phase completes and the session pointer is on that phase, the system shall advance `current_waypoint` to the next waypoint the profile runs, and shall move a `planning` session to `in-progress`. On the final waypoint the pointer shall be held rather than advanced.

**WFCMD-19** When a phase completion is written, the system shall re-read the canonical status and shall fail rather than report success if the completion or the pointer advance did not persist.

**WFCMD-20** When `session archive-stats` runs, the system shall read the history logs under the given root without writing to it and shall print the archive summary as text or, with `--json`, as JSON.
**WFCMD-21** When a phase start or completion is refused by validation, the system shall record the refused operation as `start` or `complete` in the `validation.failed` history event.

**WFCMD-22** When `coord status` or `coord stop` is requested, the system shall return an error stating that the command is not implemented, so callers do not read it as success.

**WFCMD-23** When `session lessons` runs, the system shall search the retrospectives under the given root for the given terms without writing to it, and shall print how many it searched, the matches that mention the most terms first, and how many matches it left out.

## BDD Traceability

- Command tests: `wayfinder/cmd/wayfinder-session/commands/*_test.go`
- Registration tests: `wayfinder/cmd/wayfinder/cmd/session_test.go`
- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
