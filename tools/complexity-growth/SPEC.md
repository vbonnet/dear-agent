# Complexity Growth Command Specification

<!-- Last audited at: 2027-01-02 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `tools/complexity-growth`.

## Overview

`complexity-growth` fails when a change adds a function over the limit that
`.golangci.yml` sets for `gocyclo`, takes one over it, or makes one worse that
was already over it. It covers what the linter can't: `gocyclo` puts its finding
on the `func` line, and `golangci-lint` reports only on changed lines, so an edit
inside the body of a function goes unreported.

It has no exceptions. A `//nolint:gocyclo` comment silences the linter, not this
command. It compares two revisions and keeps no list of known offenders, so there
is no list to add to. A function that is over the limit today stays allowed until
someone makes it worse, which means an unrelated change is never asked to fix it.

This is a first step. Once every function is under the limit, the limit can
apply to the whole repository, and the comparison with the base can go.

`scripts/preflight.sh` runs the command on the working tree, so an agent sees a
finding while it still has the function in mind. `.github/workflows/ci.yml` runs
it beside the linter and marks the line in the pull request.

## Why the Rule Exists

- **Limits that only the author watches don't hold.** Functions over the limit
  in this repository went from 80 to 210 between July 1, 2026 and January 1,
  2027. Of those 210, 136 carry a written exception. In another project,
  [all 21 changes to a file-size limit raised it](https://krishansubudhi.github.io/agents/2026/09/23/twenty-one-raises-then-never-up-again.html).
- **A finding on the exact line gets fixed.** Three models repaired 26% to 46%
  of planted violations without one, and 69% to 93%
  [when told the line](https://arxiv.org/abs/2611.29162).
- **Measuring complexity changes what agents write.** In about 4,700 runs, naming
  the functions over a limit [cut the share of complexity in large
  functions](https://arxiv.org/abs/2611.23817) by 11 and 25 points on two of three
  benchmarks. Hidden tests showed no clear change, so expect code that's easier to
  change, not fewer bugs.
- **A number alone backfires.** In the same runs, most of the drop on those two
  benchmarks came from helpers with one caller. Under length limits, agents also
  [split every function they were given](https://www.ultracite.ai/research/length-limits).
  That's why the message asks for one whole idea at a time.
- **Refactoring breaks code.** Agents that refactored toward a code-quality score
  [passed 2.3 to 8.6 points fewer test suites](https://arxiv.org/abs/2610.33343)
  than agents without the score. That's why the message asks for tests first.

## Example

`PlanJob` in `pkg/recoveryloop` had a complexity of 20. Its refactoring came in
two commits:

1. Tests for the rules that `PlanJob` has to keep, over every combination of its
   inputs. They passed on the old code.
2. One function for each kind of evidence, named for what it decides. The same
   tests passed, and the highest complexity was 13.

## EARS Requirements

**CGROWTH-01** When a change takes no function past the limit, the command shall say so and exit with status 0.

**CGROWTH-02** When a change adds a function over the limit, takes one over it, or makes one worse that was already over it, the command shall print the function's location, name, and complexity before and after, and exit with status 1.

**CGROWTH-03** When a function is reported, the command shall also say why the rule exists, what to do instead, and that it has no exceptions.

**CGROWTH-04** When the comparison cannot be made, a flag is not recognized, or an argument is left over, the command shall report the cause and exit with status 2, so that a broken run is never read as a pass.

**CGROWTH-05** When no head revision is given, the command shall check the working tree.

**CGROWTH-06** When no base revision is given, the command shall compare with `origin/main`.

**CGROWTH-07** When a function is reported and `-github` is given, the command shall also print a GitHub Actions annotation for the function's line, escaped so that a file name cannot start another command.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- No BDD change beyond registration, with reason: this command is a thin argument-and-output wrapper over `internal/craplens`. Its own behavior is proven by `tools/complexity-growth/main_test.go`, and the comparison by `internal/craplens/growth_test.go`.

## Test Traceability

- Unit package: `tools/complexity-growth`
- Analysis library: `internal/craplens`
- Consumers: `scripts/preflight.sh` and `.github/workflows/ci.yml`
