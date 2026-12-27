# Wayfinder Git Integration Requirements Specification (EARS)

<!-- Last audited at: 2026-07-10 -->

**Version**: 1.0
**Status**: Active
**Scope**: Scoped commits and worktree checks for canonical session transitions.

## EARS Requirements

**WAYFINDER-GIT-01** When a Git integrator is created, the system shall scope all operations to the configured project directory.

**WAYFINDER-GIT-02** When session initialization or a phase transition changes marker files, the system shall commit only the canonical status, history, and phase artifacts.

**WAYFINDER-GIT-03** When DESIGN completes, the system shall include the reviewed architecture and ADR files in the scoped phase commit.

**WAYFINDER-GIT-04** When no tracked transition files changed or the project is not a Git repository, the system shall complete commit helpers as non-destructive no-ops.

**WAYFINDER-GIT-05** When uncommitted files are queried, the system shall report only files contained by the project directory, excluding Wayfinder bookkeeping that it writes itself at the project root (`.wayfinder/`, the `.wayfinder-cache/` gate cache, and `WAYFINDER-HISTORY.jsonl`), judging each side of a rename on its own and paths that need quoting by their real names, whatever the user's Git display settings.

**WAYFINDER-GIT-06** When a rewind changes canonical status, history, retrospective markers, and its complete archive in a Git repository, the system shall commit those files and that exact archive without sweeping unrelated staged changes or sibling archives.

**WAYFINDER-GIT-07** When a repository ignore rule matches a canonical Wayfinder lifecycle marker or the exact archive returned by a rewind, the system shall force-stage that owned path while continuing to honor ignore rules for user-authored phase artifacts and other archives.

**WAYFINDER-GIT-08** When modified source files are queried, the system shall distinguish source code from Wayfinder artifacts and unrelated paths.

**WAYFINDER-GIT-09** When a worktree lifecycle is exercised, the system shall prevent conflicting paths and preserve repository integrity.

**WAYFINDER-GIT-10** When Git writes a diagnostic while answering a query, the system shall keep it out of the reported paths and, if the query fails, include it in the error, keeping only the start and end of a long one.

**WAYFINDER-GIT-11** When uncommitted files are queried outside a repository, the system shall return an empty list whatever the user's language; when Git cannot tell whether the project is in a repository, the system shall return an error instead.

## BDD Traceability

- Package tests: `wayfinder/cmd/wayfinder-session/internal/git/*_test.go`
- Feature: `agm/test/bdd/features/wayfinder_internal_package_guardrails.feature`
- Dirty check before start-phase (WAYFINDER-GIT-05): `git_bookkeeping_test.go`, and `TestRunStartPhaseDirtyCheckIgnoresWayfinderBookkeeping` in `wayfinder/cmd/wayfinder-session/commands`
- Git diagnostics and failed repository checks (WAYFINDER-GIT-10, WAYFINDER-GIT-11): `probe_test.go`
