# CRAP Lens Library Specification

<!-- Last audited at: 2027-01-02 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `internal/craplens`.

## Overview

`craplens` scores the functions a pull request changed by joining cyclomatic
complexity with test coverage, using the Crap4j formula
`complexity^2 * (1 - coverage)^3 + complexity`. It exists to report the one
thing the repository's existing deterministic gates cannot see: complexity that
no test exercises.

It owns that join and nothing else. Discarded error returns belong to
`errcheck` and raw complexity belongs to `gocyclo`, both already enabled in
`.golangci.yml` with `new-from-merge-base`, so both are already diff-scoped and
already hard-gating. Packages that ship no test files belong to the `zero-test`
scan in `cmd/structural-health`. This library deliberately duplicates none of
them.

It has one other caller. `gocyclo` puts its finding on a function's `func` line,
and `new-from-merge-base` keeps only findings on changed lines, so an edit
inside the body can take a function past the limit unseen. `FindGrowth` closes
that gap for `tools/complexity-growth`, which does block, and it shares this
library's counting so that the two can't disagree about a function.

The CRAP report is advisory by construction. It reports and never blocks, and it
distinguishes coverage it could not measure from coverage it measured as zero,
because several packages in this module require a live tmux socket, a Dolt
server, or a container runtime.

## EARS Requirements

**CRAPLENS-01** When a base or head revision is absent, the system shall reject the request rather than analyze an empty diff.

**CRAPLENS-02** When the changed set is computed, the system shall consider only non-test Go source, excluding `_test.go`, vendored, generated, and testdata files, and files whose names begin with `.` or `_`, which the go tool ignores.

**CRAPLENS-03** When function declarations are resolved, the system shall read source from the head revision rather than the working tree, so head-side diff line numbers cannot be attributed to functions in a different revision.

**CRAPLENS-04** When a changed function is identified, the system shall require its declaration span to overlap a head-side line the diff wrote, or to contain both head-side neighbours of a pure deletion, so that removing lines from inside a function changes it while deleting a whole function changes neither neighbour.

**CRAPLENS-05** When cyclomatic complexity is computed, the system shall count one for the function entry plus one for each branch point, matching the counting the repository's configured `gocyclo` linter performs.

**CRAPLENS-06** When function coverage is derived, the system shall intersect coverage-profile blocks with the function's declaration span, and shall report a function containing no counted statements as fully covered.

**CRAPLENS-07** When a touched package's coverage cannot be collected, the system shall report that package as unknown and shall exclude its functions from scoring rather than score them as untested.

**CRAPLENS-08** When the working tree is not at the head revision, or holds staged, unstaged, or untracked changes, the system shall skip coverage collection entirely, report the mismatch, and flag nothing.

**CRAPLENS-09** When a touched package is measured at zero coverage, the system shall report it, and shall classify it as new only when the diff adds every changed file in it and the package directory held no Go source at the base revision.

**CRAPLENS-13** When a touched package's tests do not complete successfully, the system shall report that package as unknown rather than score the partial profile a failed run can leave behind; a package with no test files shall be measured rather than treated as a failure.

**CRAPLENS-14** When a profile entry is resolved to a touched package, the system shall select the package unambiguously, so that one touched package being a path suffix of another cannot change the result, and shall resolve it against the module path as it stood before the package tests ran.

**CRAPLENS-15** When a changed file carries the standard generated-code marker, the system shall exclude it regardless of its filename.

**CRAPLENS-16** When a changed function's coverage cannot be determined although its package total is known, the system shall count it as unmeasured and report that count rather than silently omit it.

**CRAPLENS-17** When a changed function's file carries a `//line` or `/*line` directive, the system shall count the function as unmeasured, because the coverage profile records that file's blocks under logical rather than physical positions.

**CRAPLENS-18** When the diff touches a Go file that is a symbolic link in the head tree, the system shall report its package as unknown, because the head tree holds the link's target name rather than the source the toolchain compiles.

**CRAPLENS-10** When changed functions are scored, the system shall report individually those above the configured threshold, ordered worst first, and shall report the proportion of scored functions at or under the agent-written target.

**CRAPLENS-11** When a report contains no functions above the threshold and no zero-coverage package, the system shall render nothing, and a summary of that outcome shall distinguish a measured diff with no findings from one where nothing could be measured.

**CRAPLENS-12** When a report is rendered, the system shall bound each list, disclose any truncation, state that the signal cannot fail a check, and name the gates that own discarded error returns and raw complexity.

**CRAPLENS-19** When a change leaves a function over the limit and more complex than it was at the merge base, the system shall report the function's file, line, name, and complexity before and after, with zero as the complexity of a function that the merge base does not have.

**CRAPLENS-20** When no head revision is given to the growth check, the system shall compare the working tree, including uncommitted edits and files that Git does not track yet.

**CRAPLENS-21** When a `//nolint` directive covers a function that the growth check would report, the system shall report the function all the same.

**CRAPLENS-22** When a package has several functions with one name, or a function moves to another file, the system shall pair the two versions by complexity within the package, and then pair what is left across packages, so that adding, removing, or moving a function is not reported as growth of another. This misses a function that grows while a larger one of the same name and package shrinks, such as two platform variants.

**CRAPLENS-23** When the growth check cannot read either version from Git, the system shall return an error rather than an empty result.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- No BDD change, with reason: this is a private analysis library with no cross-harness or user-visible surface, so a Gherkin scenario would restate the deterministic package tests without adding evidence. CRAPLENS-01 through CRAPLENS-23 are proven by the `internal/craplens` package tests: scoring and the end-to-end runs against throwaway repositories in `craplens_test.go` and `analyze_edges_test.go`; diff parsing, file exclusion, and checkout state in `diff_test.go`; complexity counting in `complexity_test.go`, with `gocyclo` parity in `parity_manual_test.go`; profile parsing and function coverage in `coverage_test.go`; rendering in `render_test.go`; and `FindGrowth` in `growth_test.go`.

## Test Traceability

- Unit package: `internal/craplens`
- Command wrappers: `tools/crap-lint` and `tools/complexity-growth`
- Consumers: `.github/workflows/pr-size-scope.yml`, `.github/workflows/ci.yml`, and `scripts/preflight.sh`
