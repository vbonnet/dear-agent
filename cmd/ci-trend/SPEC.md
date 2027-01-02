# CI Trend Command Specification

<!-- Last audited at: 2026-12-30 -->

## Overview

`cmd/ci-trend` reads a repository's workflow runs and reports what
`pkg/citrend` finds in them. That package owns the rules and their limits. This
command owns the flags, the GitHub reads, the exit contract, and the text.

It shares the absence-probe contract that `pkg/absencealarm/SPEC.md` owns: exit
0 healthy, 1 degraded, 2 down, 3 usage.

## EARS Requirements

**CTC-01** When nothing got worse, the command shall exit 0; when there is at least one finding, it shall exit 1.

**CTC-02** When the runs cannot be read, the command shall exit 2 and report the cause.

**CTC-03** If the flags are malformed, then the command shall exit 3.

**CTC-04** When `--as-of` is given, the command shall judge that moment, read no later run, and leave out `off`, which GitHub only knows about today.

**CTC-05** When a workflow's usual success takes under three minutes, the command shall not request jobs for speed comparisons.

**CTC-06** When a repository is private, the command shall estimate this month's billed time from a sample of all its runs; a public one runs for free.

**CTC-07** When reading runs, the command shall only send requests that change nothing.

**CTC-08** When `--config` is given, the command shall take the repositories and the included minutes from that file, and shall exit 3 when the file is invalid.

**CTC-09** When it runs in GitHub Actions and a repository is private, the command shall exit 3 without naming it or reading its runs.

## What stays out of this repository

This repository is public. It holds the rules and the code, never the list of
repositories to watch, their figures, or a report. The list is a `--config`
file in a private repository, as `infra/repos.auto.tfvars.example` already
asks of the repository inventory:

```json
{"repos": ["owner/name", "owner/other"], "included_minutes": 2000}
```

## Where to run it

Run it where only the owner can read the output. One evaluation of this repository
costs about a thousand API requests from an hourly limit that all of the owner's
tools share, so run it daily, not hourly.

## BDD Traceability

- Feature: `agm/test/bdd/features/ci_trend_command.feature`

## Test Traceability

- Unit package: `cmd/ci-trend`
