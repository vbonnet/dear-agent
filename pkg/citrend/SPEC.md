# CI Trend Specification

<!-- Last audited at: 2026-12-30 -->

## Purpose

`pkg/citrend` finds the workflows of a repository that stopped working without
turning `main` red. It reads runs that GitHub already keeps, so it needs no
database, and any past day can be judged again.

It also warns when the check time that an account includes for private
repositories will run out before the month does.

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
- **Failing, one job first on 8 branches and in 15% of runs:** this raised five
  alarms over the summer.
- **Overdue, twice the usual gap plus a day:** GitHub often starts schedules
  hours late.

## EARS Requirements

### Outcomes

**CITREND-01** When a workflow's finished runs have failed without a success in between, three or more times on a schedule or the default branch or on eight or more branches, the package shall report it as `broken`, however many skipped or cancelled runs lie in between.

**CITREND-02** When repeated failures all come from fewer branches than that, the package shall not report the workflow, because one pull request's failures say nothing about the workflow.

**CITREND-03** When GitHub refused to start every run of the row, or the newest failure never got a machine, the package shall say so, because neither leaves a log to read.

**CITREND-04** When the same job failed first on eight or more branches and in at least 15% of the finished runs of one trigger, the package shall report it as `failing`, once for each such job, unless the workflow is `broken`. The job counts whether or not its run failed with it.

**CITREND-05** When a workflow only skipped for thirty days and its newest runs number at least fifty, the package shall report it as `never-runs`, and shall still judge its schedule.

**CITREND-06** When a schedule has been silent for more than twice its usual gap plus a day, the package shall report it as `overdue`; a run that has not ended yet shows that the schedule fired.

**CITREND-07** When GitHub switched a workflow off for inactivity, the package shall report it as `off`.

**CITREND-18** When a past moment is judged, the package shall ignore runs that were created later, and shall treat a run whose jobs ended later as one that has not ended yet.

### Allowance

**CITREND-16** When a third of the account's included minutes is gone and the faster of the month's average and the last day's pace would use up the rest before the month ends, the package shall report `allowance`.

**CITREND-17** When adding up included minutes, the package shall round each job up to a whole minute and convert Windows and Mac time to Linux minutes, as GitHub charges them, and shall leave out the owner's own machines, which are free.

## Non-Goals

- The package performs no network access and changes nothing.
- It does not decide a cause. It names the run to read.

## BDD Traceability

- Feature: `agm/test/bdd/features/ci_trend_rules.feature`

## Test Traceability

- Unit package: `pkg/citrend`
