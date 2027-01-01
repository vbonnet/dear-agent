# AGM Readiness Signal Specification

<!-- Last audited at: 2026-07-04 -->

## Purpose

`agm/internal/readiness` waits for AGM session association signals written as
ready files under the AGM state directory. It bounds startup waits, validates
ready-file payloads, handles crash signals, and removes stale or consumed
signals so session creation cannot hang indefinitely.

## EARS Requirements

**READY-01** When readiness timeout is read from the environment, the system shall clamp valid values between the configured minimum and maximum timeout.

**READY-02** When waiting for a ready file, the system shall create the AGM state directory with user-only permissions before watching it.

**READY-03** When a ready file already exists before the watcher starts, the system shall parse it, handle ready or crashed status, and remove the consumed file.

**READY-04** When watching for readiness, the system shall use both filesystem notifications and periodic fallback checks until the timeout expires.

**READY-05** When a ready file reports crashed status, the system shall remove the file and return a startup crash error.

**READY-06** When the AGM CLI polls for the initial Claude composer in a new tmux session, the system shall clamp a positive integer `AGM_READY_TIMEOUT_SECONDS` to 5–600 seconds and use 90 seconds if the value is missing, invalid or nonpositive.

Setting the override to 30 shortens the composer wait from 90 seconds to 30 and can cut off a cold start. Unset it to restore the 90-second default. Caller cancellation can end the poll earlier. The override does not affect the separate shared harness readiness check.

The spawning CLI attempts session association directly. It tries to record the Claude UUID when available and writes a ready file even if storage is unavailable. A write failure produces a warning. The CLI does not wait for this file or apply the override to association.

The separate `ReadyTimeout()` helper clamps positive integer overrides to 5–120 seconds for ready-file waits and returns 15 seconds for missing, invalid or nonpositive values. The CLI launch path does not call it.

## BDD Traceability

- Feature: `agm/test/bdd/features/harness_parity.feature`
