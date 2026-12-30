# CI Trend Specification

<!-- Last audited at: 2026-12-30 -->

## Purpose

`pkg/citrend` finds the workflows of a repository that stopped working without
turning `main` red. It reads runs that GitHub already keeps, so it needs no
database, and any past day can be judged again.

It is a set of pure functions. The caller reads GitHub.

## Relationship to the other monitors

- `ci-health-monitor.yml` and `tools/ci-escape-analysis` ask whether `main` is
  red.
- `pkg/gatehealth` asks whether one required check blocks the open queue now.
- This package asks which workflows stopped working, required or not, on any
  branch or schedule.

## How the limits were chosen

The limits in `DefaultConfig` were replayed over this repository's own runs, one
evaluation a day, for June 20 to September 20 and December 8 to 29, 2026.

- **Broken, on 8 branches or 3 times on a schedule:** failures of one pull
  request say nothing about the workflow, however many there are.
- **Overdue, twice the usual gap plus a day:** GitHub often starts schedules
  hours late.

## EARS Requirements

**CITREND-01** When a workflow's finished runs have failed without a success in between, three or more times on a schedule or the default branch or on eight or more branches, the package shall report it as `broken`.

**CITREND-02** When repeated failures all come from fewer branches than that, the package shall not report the workflow, because one pull request's failures say nothing about the workflow.

**CITREND-03** When GitHub refused to start every run of the row, or the newest failure never got a machine, the package shall say so, because neither leaves a log to read.

**CITREND-05** When a workflow only skipped for thirty days and its newest runs number at least fifty, the package shall report it as `never-runs`.

**CITREND-06** When a schedule has been silent for more than twice its usual gap plus a day, the package shall report it as `overdue`.

**CITREND-07** When GitHub switched a workflow off for inactivity, the package shall report it as `off`.

## Non-Goals

- The package performs no network access and changes nothing.
- It does not decide a cause. It names the run to read.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`

## Test Traceability

- Unit package: `pkg/citrend`
