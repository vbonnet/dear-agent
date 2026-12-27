# Scheduled Sandbox-GC Log Health Specification

## Purpose

`internal/gcloghealth` is the one observation boundary used by
`cmd/disk-watchdog` and `cmd/sweep-health` to decide what an append-only
`gc.jsonl` log proves about the scheduled sandbox reaper. It returns evidence,
not a command status, exit code, alarm, or remediation decision. The producer
wire type remains in `agm/internal/gclog`, which root commands cannot import;
both sides pin one literal JSONL fixture.

## EARS Requirements

**GCLH-01** When either health command reads sandbox-GC JSONL, the observer shall decode and fold that log through one shared contract.

**GCLH-02** When a record has the ignored `disk-watchdog` source, the observer shall not accept it as scheduled-reaper success, reap fallback, or diagnostic error.

**GCLH-03** When a completion is dry-run or reports deletion errors or safety-probe failures, the observer shall reject it as proof and retain the reason for the rejection.

**GCLH-04** When a sandbox-GC error record is newer than the latest accepted proof, the observer shall retain its explicit error text while ignoring unrelated session-GC errors.

**GCLH-05** When a record is more than five minutes ahead of evaluation time, the observer shall not accept it as liveness proof and shall retain future-completion evidence for the sweep-health command's DOWN policy.

**GCLH-06** When a truncated whole-record tail has no qualified completion inside the liveness window, the observer shall widen the scan until it finds one, reaches the file start, or reaches the configured hard byte cap.

**GCLH-07** When a widened scan reaches the hard cap with unread earlier bytes and no recent qualified completion, the observer shall mark the result indeterminate instead of declaring that no sweep ever happened or that an observed stale completion was the latest.

**GCLH-08** When a record is malformed or oversized, the observer shall skip that record and continue with later whole records; when reading or seeking fails, the observer shall return the I/O error.

**GCLH-09** When a complete log has an untagged reap strictly newer than every admitted sandbox GC error and no completion record of any source, the observer shall offer that reap as legacy proof.

**GCLH-10** When a log is truncated or contains any modern completion record, the observer shall not offer an untagged reap as legacy proof.

**GCLH-11** When a reap carries a nonempty modern source tag, the observer shall not offer that reap as legacy proof even if no completion follows.

**GCLH-12** When the watchdog's own modern completion is present beside a historical untagged reap, the observer shall use that completion only to disqualify legacy fallback, never as scheduled-reaper success.

**GCLH-13** When a truncated tail contains a backdated record, the observer shall not treat the minimum observed event timestamp as proof that unseen earlier bytes cannot contain a recent completion.

**GCLH-14** When a completion record is dated beyond the clock-skew horizon, the observer shall not count it as a completion for the purpose of disqualifying legacy reap fallback, while still retaining it, whatever its source tag, as the latest future-dated completion for consumers whose policy is about clock correctness rather than liveness.

## Traceability

- Executable BDD feature: `agm/test/bdd/features/observability_package_guardrails.feature`
  validates co-located ownership and critical source/fallback requirements.
- `scan_test.go` exercises source filtering, rejection reasons, explicit
  errors, future timestamps, widening, indeterminate history, backdated
  records, legacy proof, historical mixed logs, malformed records, and the
  shared producer fixture.
- `agm/internal/gclog/gclog_test.go` verifies the producer's wire fields
  against `testdata/wire.jsonl` without an illegal `agm/internal` import.
- `agm/internal/ops/sandbox_gc_test.go` verifies that the per-sandbox reap
  producer carries its declared runner source under a synthetic HOME.
- Command-specific mapping remains in `cmd/disk-watchdog/SPEC.md` and
  `cmd/sweep-health/SPEC.md` with adapter tests in those packages.
