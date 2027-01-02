# CI Trend Specification

<!-- Last audited at: 2026-12-30 -->

## Purpose

`pkg/citrend` decides whether a repository's CI got slower, dearer, or badly
timed. It compares recent runs with earlier ones, so it needs no database:
GitHub keeps the history, and any past day can be judged again.

It is a set of pure functions. `cmd/ci-trend` reads GitHub and owns the output.

## Relationship to the other monitors

- `ci-health-monitor.yml` and `tools/ci-escape-analysis` ask whether `main` is
  red.
- `pkg/gatehealth` asks whether one required check blocks the open queue now.
- This package asks what changed over days and months, for every workflow,
  required or not. A check that passes twice as slowly is its case alone.

## How the limits were chosen

The limits in `DefaultConfig` were replayed over this repository's own runs, one
evaluation a day, for June 20 to September 20 and December 8 to 29, 2026.

- **Jump, 1.25 times:** at 1.3 the replay missed the July jump of the slowest
  job from 14 to 18 minutes; at 1.2 it added an alarm on December 19 that was
  gone a day later.
- **Slow growth, 1.5 times in 90 days:** the slowest job grew from 13 to 22
  minutes between June and September without one large step.
- **One branch, 1.5 times the others, twice in a row:** of 179 December branches
  with two successful runs, none came near it, so a branch that does is news.
- **Failing, one job first on 8 branches and in 15% of runs:** this raised five
  alarms over the summer.
- **Waiting, 10 minutes:** a wait that lasts one evening can fall between two
  evaluations and is missed.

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

### Speed and machine time

**CITREND-08** When comparing speed, the package shall select the most frequent trigger among successful first attempts before filtering out missing timings. It shall measure that trigger's jobs from their own start and end times.

**CITREND-09** When either group has too few runs or its sample limits are unset, the package shall draw no conclusion from the comparison.

**CITREND-10** When the median slowest job grew by a quarter and by three minutes against the runs before, the package shall report `slower` and name the first slow run.

**CITREND-11** When there was no such jump and the median slowest job is half again what it was ninety days before, the package shall report `creep`.

**CITREND-12** When there was no jump and a run's machine time grew by half, the package shall report `dearer` and name the job that added the most.

**CITREND-13** When a named branch's two newest successful runs both take at least 1.5 times as long or use at least twice as much machine time as other branches, with an increase of at least three minutes, the package shall report `branch` and name the job responsible. Missing timings on either run prevent this comparison. A caller names a fork's branch `owner:branch`, because many forks share a name such as `main`.

**CITREND-14** When runs usually wait ten minutes for a machine, the package shall report `queue`, and shall keep that wait out of every speed comparison.

**CITREND-15** When cancelled runs used at least 40% of the recent machine time, the package shall report `cancelled`. If either cancelled or other runs are present but none in that group has known timings, the report shall leave the cancellation share unavailable (`null` in JSON).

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
