# Complexity Growth Command Specification

<!-- Last audited at: 2027-01-02 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `tools/complexity-growth`.

## Overview

`complexity-growth` fails when a change makes an existing function more complex
and leaves it over the limit that `.golangci.yml` sets for `gocyclo`. It covers
what the linter can't: `gocyclo` puts its finding on the `func` line, and
`golangci-lint` reports only on changed lines, so an edit inside the body of a
function goes unreported.

It compares two revisions and keeps no list of known offenders. A function that
is over the limit today stays allowed until someone makes it worse, so an
unrelated change is never asked to fix it, and parallel pull requests have no
shared file to conflict over.

`scripts/preflight.sh` runs it on the working tree, so an agent sees a finding
while it still has the function in mind. `.github/workflows/ci.yml` runs it
beside the linter.

## EARS Requirements

**CGROWTH-01** When no function grew past the limit, the command shall say so and exit with status 0.

**CGROWTH-02** When a function grew past the limit, or grew when it was already over it, the command shall print its location, name, and complexity before and after, and exit with status 1.

**CGROWTH-03** When a function is reported, the command shall also say how to fix it, that a split made only to lower the number is not a fix, and how to record an exception.

**CGROWTH-04** When the comparison cannot be made or a flag is not recognized, the command shall report the cause and exit with status 2, so that a broken run is never read as a pass.

**CGROWTH-05** When no head revision is given, the command shall check the working tree.

**CGROWTH-06** When no base revision is given, the command shall compare with `origin/main`.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- No BDD change beyond registration, with reason: this command is a thin argument-and-output wrapper over `internal/craplens`. Its own behavior is proven by `tools/complexity-growth/main_test.go`, and the comparison by `internal/craplens/growth_test.go`.

## Test Traceability

- Unit package: `tools/complexity-growth`
- Analysis library: `internal/craplens`
- Consumers: `scripts/preflight.sh` and `.github/workflows/ci.yml`
