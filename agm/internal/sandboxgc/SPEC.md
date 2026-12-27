# Sandbox Garbage Collection Safety Specification

<!-- Last audited at: 2026-08-14 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `agm/internal/sandboxgc` — provably-safe reaping of session sandbox directories under `~/.agm/sandboxes`

## Overview

`agm/internal/sandboxgc` owns the safety gates that decide whether a sandbox
directory may be deleted, and the reap sequence that deletes it. It exists
because on 2026-07-03 `~/.agm/sandboxes` grew to 2.3T across 541 directories
and crashed the host twice (ce-uxju), and because sandboxes use overlay-style
`merged/` + `upper/` layouts where deleting through a live mount can destroy
the underlying source repository (`~/.agm/cleanup-runbook.md`).

Consumers: the archive-time reap in `agm/internal/ops` (session archive /
orphaned-sandbox cleanup) and the periodic `agm sandbox gc`
sweep scheduled by `deploy/launchd/com.dear-agent.sandbox-gc.plist`.

## EARS Requirements

### Path Validation

**SGC-01** When the reaper evaluates a candidate path, the system shall refuse any path that is not directly under the sandbox base directory as exactly one clean, absolute path component.

**SGC-02** When the reaper is constructed with a base directory that does not end in `.agm/sandboxes`, the system shall refuse every reap against that base.

### Live-Session Gate

**SGC-03** When a live-session source is configured and a non-archived session references the sandbox name, the system shall refuse the reap.

**SGC-04** When the live-session source returns an error or the session store returns zero sessions, the system shall fail closed and refuse the reap.

**SGC-05** When the archive flow reaps the sandbox of a session it has just archived, the system shall allow the live-session gate to be omitted while keeping all other gates mandatory.

**SGC-20** When session garbage collection selects a session for archival from an unauthenticated store, the system shall preserve its sandbox even when archive verification is skipped.

**SGC-14** When the periodic sandbox sweep builds its live-session source from the configured workspace registry and one configured Dolt database does not exist, the system shall record a visible warning and continue with the remaining reachable configured stores; if no configured store is reachable or all reachable stores return zero sessions, the system shall fail closed and refuse the sweep.

**SGC-16** When `agm sandbox gc --reap` runs and any configured workspace store was skipped, the system shall downgrade the run to a scan and delete nothing, because a skipped store contributes none of its live session IDs and its sandboxes would otherwise pass the live-session gate for the sole reason that the store proving them live could not be read.

**SGC-17** When a requested reap is downgraded to a scan under SGC-16, the system shall report the refusal to the caller as an explicit `reap_refused` reason in the machine-readable result, in addition to the warning, so that an automated caller cannot read the refusal as an ordinary preview run nor read the resulting would-reap count as sandboxes deleted.

**SGC-18** When a destructive sandbox sweep cannot authenticate every configured session-store endpoint, the system shall report an error before consulting any endpoint or examining or changing any sandbox.

### Live-Process Gate

**SGC-06** When any process holds a working directory or an open file descriptor at or under the sandbox, the system shall refuse the reap before attempting any unmount.

**SGC-07** When the process table cannot be enumerated or the enumeration times out, the system shall fail closed and refuse the reap.

### Mount Hard Gate

**SGC-08** When a reap proceeds past the liveness gates, the system shall attempt a best-effort unmount of the sandbox overlay and then re-read the mount table before removal.

**SGC-09** When the re-read mount table shows any mount point at or under the sandbox, the system shall refuse the removal.

**SGC-10** When the mount table cannot be read, the system shall fail closed and refuse the removal.

### Probe-Failure Reporting

**SGC-15** When a fail-closed refusal (SGC-04, SGC-07, SGC-10, or SGC-19) is raised because a safety check could not run, rather than because it positively found the sandbox live, mounted, or referenced, the system shall mark the `RefusalError` as a probe failure so that callers can distinguish "not evaluated" from "evaluated and kept" instead of accreting silently into a heartbeat that then reads as healthy.

### Sweep Behaviour

**SGC-11** When `agm sandbox gc` runs without the `--reap` flag, the system shall report reap decisions without deleting anything.

**SGC-12** When the sweep encounters a sandbox entry younger than the configured minimum age, the system shall keep the entry untouched.

**SGC-13** When the sweep encounters non-git, partial, or corrupt sandbox content, the system shall treat it as ordinary reapable content rather than an error.

**SGC-21** When a sandbox sweep cannot record a removal outcome or completion, the system shall fail the sweep and report the partial result on standard error with actual removal outcomes intact.

### Caller Deadlines

**SGC-14** When a caller supplies a bounded reap context, the system shall propagate its deadline into process and mount inspection, fail closed on cancellation, re-check the context before unmount and recursive removal, and never authorize removal from a safety scan that completed after the caller's budget expired.

**SGC-19** When caller cancellation is observed before a periodic sandbox sweep commits its completion record, the system shall abort instead of classifying cancellation as a kept candidate, retain cancellation together with any concurrent operation error, return a partial result that preserves every completed or failed removal receipt, durably record failed removal attempts before emitting a terminal error instead of a completion record (and, when any such receipt or the terminal record cannot be persisted, join that persistence failure into the terminal error and emit the partial result on standard error), carry the runner identity on every durable removal receipt so self-remediation cannot become schedule-liveness evidence, and, when cancellation is already observable before command setup or live-session inventory, consult neither.

## BDD Traceability

- SGC-20 uses `agm/internal/ops/session_archive_test.go::TestArchiveSession_ReloadedSandboxOwnershipControlsCleanup` to compare GC and named archive against identical ownership records and a controlled cleaner.
- SGC-21 uses `TestSandboxGCReportsLostReapReceipt` and `TestSandboxGCAbortReportsUnpersistedReceipts` to isolate failures of individual log writes.
- Feature: `agm/test/bdd/features/spec_coverage.feature` (changed-package SPEC coverage gate)
- Unit evidence: `agm/internal/sandboxgc/sandboxgc_test.go` (table-driven gate tests with fakes: mount-survives-unmount, live fd/cwd, deadline-bounded process and mount inspection, store-down, path escapes), `agm/internal/ops/sandbox_gc_test.go` (sweep dry-run default, age gate, fail-closed storage), and `agm/cmd/agm/sandbox_gc_test.go` (configured workspace missing-database degradation).
- SGC-16 evidence: `agm/cmd/agm/sandbox_gc_test.go::TestEffectiveSandboxGCReapRefusesPartialInventory` (a requested reap with any skipped workspace yields scan-only plus a notice; a complete inventory reaps as asked).
- SGC-17 evidence: `agm/internal/ops/sandbox_gc_test.go::TestSandboxGCResultPublishesTheRefusalOnTheWire` and `::TestSandboxGCResultOmitsTheRefusalWhenItReaped` (the refusal, and only a real refusal, reaches the caller as `reap_refused`); the reciprocal consumer check is `cmd/disk-watchdog/reaper_liveness_honesty_test.go::TestSweepMergedWorktrees_RefusedReapIsARemediationFailure`, which asserts the watchdog treats it as failed remediation rather than a completed sweep.
- Test consequence: No new BDD feature is required because SGC-18 governs one native CLI command boundary whose pre-configuration refusal and preserved read-only path are proven more directly by deterministic command-tree and unit tests.
- SGC-18 evidence: `agm/cmd/agm/sandbox_gc_transport_containment_test.go::TestSandboxGCReapRefusesBeforeInventoryOrCandidateMutation` (direct execution refuses before command-local inventory, store, sweep, sandbox-GC log, or candidate mutation), `::TestSandboxGCReapRefusesBeforeRootPreRun` (the public command refuses before inherited root configuration and its `~/.agm` or configured centralized-storage mutation), and `::TestSandboxGCDryRunRemainsAvailable` (the existing SGC-11 read-only path remains available). Process-global package initialization is outside this command-boundary claim. Focused command-seam tests are the deterministic proof because the requirement governs one native command boundary rather than cross-harness behavior.
- SGC-19 evidence: `agm/internal/sandboxgc/sandboxgc_test.go::TestReapContextBoundsInFlightSafetyScans`, `agm/internal/ops/sandbox_gc_test.go::TestSandboxGCPropagatesContextThroughSafetyGates`, `::TestSandboxGCPreCanceledContextSkipsInventoryAndCandidates`, `::TestSandboxGCRecordsSuccessfulReapBeforeReturningCancellation`, and `::TestSandboxGCRecordsRemovalErrorBeforeReturningCancellation`, plus `agm/cmd/agm/sandbox_gc_transport_containment_test.go::TestSandboxGCPreCanceledDryRunSkipsInventoryAndSweep`, `::TestSandboxGCPreCanceledDryRunRefusesBeforeRootPreRun`, `::TestSandboxGCCancellationBeforeCompletionCommitLogsOnlyError`, and `::TestSandboxGCAbortReportsUnpersistedReceipts` (an unwritable GC log surfaces in the terminal error and the partial result reaches stderr). Cancellation observed before the completion commit aborts instead of becoming a per-entry keep, preserves completed and failed removal receipts in the partial result, carries runner identity into the successful receipt, and refuses before inherited command setup when already canceled. The context check immediately before the append-only completion log is the linearization point; cancellation after it does not retroactively invalidate a completed sweep. Consumer evidence in `cmd/disk-watchdog/reaper_liveness_review_test.go::TestCheckGCHealth_NewerErrorInvalidatesLegacyReapFallback` and `::TestCheckGCHealth_SelfRemediationReapCannotBecomeLegacyProof`, together with `cmd/sweep-health/main_test.go::TestRun_CompatibilityReapNotNewerThanErrorIsDegraded` (SWEEP-10), proves neither an aborted scheduled sweep nor a watchdog-triggered reap can become healthy legacy fallback evidence.
