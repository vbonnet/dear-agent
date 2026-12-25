# ci-escape-analysis Command Specification (EARS)

<!-- Last audited at: 2026-08-18 -->

**Version**: 2.0
**Status**: Active
**Scope**: `tools/ci-escape-analysis` — fact gathering, invocation, and issue mutation.

## Overview

This command is the plumbing around `pkg/cihealth`. It gathers facts from the
GitHub CLI, hands them to the classifier, and files the resulting incident brief.

**The classification contract and the ROI arithmetic are NOT specified here.**
They are owned by `pkg/cihealth/SPEC.md` and stated once. An earlier revision
restated them, creating two normative contracts for one behaviour — the sort of
pair that drifts the first time a class or a threshold moves.

## EARS Requirements

### Fact gathering

**CI-ESCAPE-01** When the system invokes the GitHub CLI, the system shall bound the call with a timeout and shall report an expired call as a failure, so a stalled network call or an interactive prompt cannot hang the workflow.

**CI-ESCAPE-02** When a fact lookup fails, the system shall report the failure on standard error and shall carry the fact into the brief as unknown, rather than substituting a zero, an empty list, or a fabricated check name.

**CI-ESCAPE-03** When the system determines the state of `main`, the system shall enumerate the repository's active workflows and query each workflow's own latest run, rather than taking a bounded slice of repository-wide runs.

**CI-ESCAPE-04** When the system judges whether a workflow is red, the system shall treat every terminal unsuccessful conclusion as red, shall treat a cancelled run as carrying no evidence and continue to the last run that concluded, and shall consider only runs from events that evaluate `main`.

**CI-ESCAPE-05** When a workflow's checked-out definition has no trigger reaching `main`, the system shall exclude it from the health picture; the system shall not otherwise expire health state on the ROI lookback window.

**CI-ESCAPE-06** When the system identifies the failing check for a red workflow, the system shall select a failed job belonging to that specific workflow run, and shall report the failure as workflow-level when the run produced no job.

**CI-ESCAPE-07** When the system determines whether a failing check could have run pre-merge, the system shall consider both the workflow's trigger block and the producing job's event guard including its comparison operator, and shall default to pre-merge capable when either is unknown.

**CI-ESCAPE-08** When the system identifies the pull request that introduced a commit on `main`, the system shall require a pull request that merged into `main` with that commit as its merge commit, and shall otherwise report no pull request.

**CI-ESCAPE-09** When the system reads the checks that reported on a pull request, the system shall select each attempt as it stood at the merge, shall report an attempt still running at the merge as pending rather than absent, and shall key attempts by producing app as well as by name.

**CI-ESCAPE-10** When the system counts escapes, the system shall count distinct failing commits across every conclusion it treats as red, shall exclude runs from the events the classifier treats as post-merge detections, and shall report the count as truncated when the query reaches the API page limit and as unmeasured when it fails.

**CI-ESCAPE-11** When the system measures prevention cost, the system shall report whether any qualifying pre-merge run was observed and whether the query reached the API page limit.

### Invocation

**CI-ESCAPE-12** When invoked without `-sweep`, the system shall render one brief to standard output as a pure function of its flags and the facts it looks up, shall mutate nothing, shall accept pre-merge capability and scheduled-detection as explicit inputs, and shall mark any cost term not supplied on the command line as assumed rather than measured.

**CI-ESCAPE-13** When invoked in dry-run mode, the system shall render what it would file and shall not create, comment on, reopen, or close any issue.

### Issue mutation

**CI-ESCAPE-14** When the system files briefs, the system shall label them with a label owned by this command alone, so no other workflow closes or annotates them.

**CI-ESCAPE-15** When sweeping, the system shall file one brief per red workflow, shall comment on an existing open brief rather than opening a duplicate, and shall reopen and requeue a closed brief when the same check fails again.

**CI-ESCAPE-16** When sweeping, the system shall close a brief only when a later run of the same failing job succeeded (for a workflow-level brief, only when the newest completed run of that workflow succeeded), and shall skip reconciliation entirely when any workflow's run lookup failed, so a transient API failure cannot be read as recovery.

**CI-ESCAPE-17** When the system files a brief, the system shall mark it queued; when a sweep completes with every mutation successful, the system shall hand off at most one queued brief by naming its title and number, and shall leave the queue label in place until the dispatch is acknowledged, so simultaneous incidents are worked one at a time and a dispatch that never ran leaves its incident queued rather than stranded.

**CI-ESCAPE-18** When any brief mutation fails, the system shall continue processing the remaining workflows and shall exit non-zero, so a failed alert is never reported as a successful sweep.

**CI-ESCAPE-19** When an open brief already records the failing run, the system shall not comment on it again, so repeated sweeps of an unchanged failure do not bury the diagnosis; when it does not, the system shall comment with the brief recomputed for that run.

**CI-ESCAPE-20** When an open brief carries no diagnosis from the triage agent within the last 30 days and since the system last reopened it, the system shall mark it queued; when it carries one, the system shall clear the queue label, so a failed acknowledgement does not dispatch a diagnosed incident again.

**CI-ESCAPE-21** When a dispatch is acknowledged, the system shall clear the queue label only if the triage agent posted a comment on the brief since that dispatch that opens with the diagnosis marker, and shall otherwise leave the brief queued and record the undiagnosed dispatch on it, so neither the agent's exit status nor a comment saying that it could not tell is read as a diagnosis.

**CI-ESCAPE-22** When a queued brief has 3 recorded undiagnosed dispatches within 7 days and since the system last reopened it, the system shall hand off the next queued brief instead, so one incident cannot hold the queue.

## Test Traceability

- Command tests: `tools/ci-escape-analysis/triggers_test.go`, `tools/ci-escape-analysis/escapes_test.go`
- Triage queue (CI-ESCAPE-17, CI-ESCAPE-19 to CI-ESCAPE-22): `tools/ci-escape-analysis/triage_test.go`
- Classification and ROI contract: `pkg/cihealth/SPEC.md`

## BDD Traceability

- Feature: `agm/test/bdd/features/ci_health_escape_analysis.feature`

## Non-Goals

- Classifying escapes or pricing prevention. Both belong to `pkg/cihealth`.
- Deciding when to run. The watchdog workflow owns the trigger.
