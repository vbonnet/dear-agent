# CI Trend Command Specification

<!-- Last audited at: 2026-12-30 -->

## Overview

`cmd/ci-trend` reads a repository's saved workflow runs and reports what
`pkg/citrend` finds in them. That package owns the rules and their limits. This
command owns the flags, the exit contract, and the text.

It shares the absence-probe contract that `pkg/absencealarm/SPEC.md` owns: exit
0 healthy, 1 degraded, 2 down, 3 usage.

## EARS Requirements

**CTC-01** When there is nothing to report, the command shall exit 0; when there is at least one finding, it shall exit 1.

**CTC-02** When the saved runs cannot be read, the command shall exit 2 and carry the cause in the report.

**CTC-03** If the flags are malformed, then the command shall exit 3.

**CTC-04** When `--as-of` is given, the command shall judge that moment and shall read no later run, so a limit can be tested on the past. A run that was still going then has no outcome. It shall then leave out `off`, because GitHub only tells which workflows are off today.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`

## Test Traceability

- Unit package: `cmd/ci-trend`
