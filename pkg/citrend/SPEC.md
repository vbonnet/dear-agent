# CI Trend Specification

<!-- Last audited at: 2026-12-30 -->

## Purpose

`pkg/citrend` finds the workflows of a repository that stopped working without
turning `main` red. It reads runs that GitHub already keeps, so it needs no
database, and any past day can be judged again.

It is a set of pure functions. `cmd/ci-trend` owns the output.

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

## EARS Requirements

**CITREND-01** When a workflow's finished runs have failed without a success in between, three or more times on a schedule or the default branch or on eight or more branches, the package shall report it as `broken`, however many skipped or cancelled runs lie in between.

**CITREND-02** When repeated failures all come from fewer branches than that, the package shall not report the workflow, because one pull request's failures say nothing about the workflow.

**CITREND-03** When GitHub refused to start every run of the row, or the newest failure never got a machine, the package shall say so, because neither leaves a log to read.

**CITREND-07** When GitHub switched a workflow off for inactivity, the package shall report it as `off`.

**CITREND-18** When a past moment is judged, the package shall ignore runs that were created later, and shall treat a run whose jobs ended later as one that has not ended yet.

## Non-Goals

- The package performs no network access and changes nothing.
- It does not decide a cause. It names the run to read.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`

## Test Traceability

- Unit package: `pkg/citrend`
