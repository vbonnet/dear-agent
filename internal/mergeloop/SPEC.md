# Merge Loop Policy Engine Specification

<!-- Last audited at: 2026-07-09 -->

## Overview

`internal/mergeloop` classifies pull requests, performs at most one safe action
per pass, tracks bounded repair attempts, and records durable audit evidence.

## EARS Requirements

**MLP-01** When open pull requests exceed the configured cap, the driver shall emit a backpressure audit event and shall perform no pull-request action.

**MLP-02** When one pull request action fails, the driver shall audit that failure and continue driving later pull requests.

**MLP-03** When a pull request is draft, waiting on CI, or already has an active repair agent, the driver shall skip mutation for that pass.

**MLP-04** When a pull request is behind, conflicted, failing CI, green, or policy-blocked, the driver shall choose the corresponding rebase, agent, merge, or escalation action.

**MLP-05** When a complete failure projection establishes that the failure signature changed, the tracker shall reset the exhausted repair-attempt budget before classification.

**MLP-06** When a repair attempt exceeds the configured maximum for the same failure signature, the driver shall escalate instead of spawning indefinitely.

**MLP-07** When a merge gate reports a transient not-ready condition, the driver shall audit a deferred merge rather than a hard merge failure.

**MLP-08** When an actionable pull request remains untouched past the stall threshold, the driver shall record a stall metric and audit event.

**MLP-09** When tracker state is persisted, the system shall use repository-scoped durable state and shall preserve first-seen, action, attempt, session, and escalation evidence.

**MLP-10** When repair-agent arguments are built, the system shall use shell-free argv and preserve the selected AGM harness and model identifiers.

**MLP-11** When no harness or model route is supplied, the argument builder shall omit those flags rather than inserting empty values.

**MLP-12** When a pass completes, the system shall report open, merged, rebased, spawned, escalated, stalled, skipped, and per-state action counts.

**MLP-13** When effective required-check projection is unavailable for one pull request, the classifier shall keep that pull request pending without preventing later independent pull requests from being driven.

**MLP-14** When effective required-check projection is unavailable or contains no failing check, the driver shall preserve the existing repair-attempt budget until a failing projection establishes the current failure signature.

**MLP-15** When a passing projection establishes that a prior failure episode concluded, the tracker shall reset the repair-attempt budget and clear the failure signature.

**MLP-16** When effective required-check projection fails deterministically due to policy constraints, the classifier shall block and escalate the pull request rather than leaving it in pending.

**MLP-17** If the agent-session inventory cannot be read or decoded completely (every page of `agm session list`, since its `total` counts only the returned page), then the driver shall defer and escalate any repair spawn for that pull request instead of treating the inventory as empty, and shall continue rebasing and merging independent pull requests.

**MLP-18** If a rebase attempt fails, then the driver shall not start the rebase cooldown or count the attempt as progress, and shall retry only after a failure backoff that doubles per consecutive failure up to a cap; a successful rebase shall clear that backoff.

**MLP-27** Where an update limit above zero is set, the driver shall reserve one slot per successful update through cooldown, extend it for an unconfirmed head or pending, missing or unreadable required checks until two hours from completion of the update request if later, and report expiry once without restarting that run. A known replacement, draft, retarget or departure ends the reservation. The driver shall defer other updates at capacity or after a merge attempt in the pass, audit `update_slot_held` and neither escalate nor count a PR as stalled just for waiting its turn.

**MLP-28** The driver shall drive pull requests that are current with the base before those behind it, and shall update the behind ones least recently updated first and lowest number first among equals, so a pull request that keeps falling behind cannot keep the others waiting.

**MLP-19** When a pull request has waited in CI_PENDING for longer than the configured CI-pending threshold in one uninterrupted wait, the driver shall record one durable escalation for that wait, and shall clear it when the pull request leaves CI_PENDING.

**MLP-20** If a pull request carries a block label, has a truncated or unreadable changed-file list, touches a path matching a sensitive glob on either side of a rename or copy, or has a changes-requested review, then the classifier shall not classify it green.

**MLP-21** When the changed-file list of a pull request cannot be read, the classifier shall keep that pull request pending without preventing later independent pull requests from being driven.

**MLP-22** When a pass starts while the kill switch is engaged, the driver shall perform no listing, rebase, repair, thread-resolution or merge action for that pass, and shall audit a `paused` event with the switch's reason.

**MLP-23** When the kill switch state cannot be read, the driver shall treat the switch as engaged and shall never treat an unreadable switch as released.

**MLP-24** When a pass has already handed the configured maximum number of merges to the merger, confirmed or not, the driver shall hold further green pull requests for a later pass, audit `merge_cap_held`, and shall neither escalate them nor count them as stalled.

**MLP-29** When a review gate is configured, the driver shall hold a green pull request whose current code a required review does not cover, or whose reviews cannot be read, before it resolves a thread, spends merge allowance or merges; it shall audit the hold and shall leave the stall clock running, so a ready pull request that nobody reviews is reported.

**MLP-30** When the driver hands a pull request to the merger, it shall supply the head commit and target branch it classified so the merger can refuse any observed mismatch before requesting the merge.

**MLP-26** When a change's paths are given a risk tier, the policy shall return critical and name the path and pattern if any path matches a sensitive glob, and routine otherwise, and the classifier shall block exactly the changed paths that the tier calls critical.

**MLP-31** When the driver is about to hand a pull request to the merger, it shall read the kill switch again; when the switch is engaged or unreadable by then, it shall not request that merge, shall start no action on later pull requests in that pass, shall audit a `paused` event naming the held pull request, shall save what the pass already did, and shall neither escalate the held pull request nor count it as stalled.

## Verification

MLP-20 is proved for a Lean model of the classifier in
[`verify/mergeloop`](../../verify/mergeloop/README.md), whose pinned theorem
statements are human-owned. `TestLeanGlobVectors` checks `matchGlob` against
the Lean glob semantics, and `TestClassifyGreenImpliesCarveOutClear` checks
MLP-20 on the Go code with property-based tests.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- Package tests: `internal/mergeloop/*_test.go`
