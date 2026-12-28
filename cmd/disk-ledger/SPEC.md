# disk-ledger Command Specification

<!-- Last audited at: 2026-12-08 -->

This on-demand command checks root budgets, observed reclaim and recorded
run growth. Run attribution requires a ledger written by an allocation
owner. An absent ledger provides no run evidence. Only an explicit
measurement for the named root and window can prove zero reclaim.

The heartbeat example is a test fixture. Scheduling and registration
depend on deployment, real run and reclaim producers, and retained history.
No scheduled job or default pulse is installed by this change.

It exists because disk-watchdog reported "build caches: 14 found, 0 reaped,
0.0 GiB" and "Status: OK (all metrics within limits)" at the same moment the
shared Go build cache held 44 GiB: its reaper only walks /tmp and TMPDIR, so
the shared roots were never scanned and reclaiming nothing read as healthy.

## EARS Requirements

**CMD-DISK-LEDGER-01** When invoked, the system shall report each tracked root with its allocated bytes, its budget, and whether it is over budget.

**CMD-DISK-LEDGER-02** When invoked, the system shall attribute open-run growth only when the complete paginated AGM inventory reports a single matching session ID in the stopped or archived state.

**CMD-DISK-LEDGER-03** While an open ledger entry is younger than the grace period, the system shall not report that entry.

**CMD-DISK-LEDGER-04** When a tracked root exceeds its budget and has an explicit zero reclaim measurement in the window, the system shall exit 2.

**CMD-DISK-LEDGER-05** When a leak is attributable or a root is over budget while reclaim is working, the system shall exit 1.

**CMD-DISK-LEDGER-06** While all roots are fully measured or confirmed absent, no root exceeds its budget and no leak or uncertainty remains, the system shall exit 0.

**CMD-DISK-LEDGER-07** If arguments are invalid, then the system shall exit 3 and shall not print a report.

**CMD-DISK-LEDGER-08** When reporting an over-budget root without matching evidence, the system shall apply DL-25 and report degraded health unless another root establishes a down verdict.

**CMD-DISK-LEDGER-09** When the json flag is given, the system shall emit the roots, the health verdict, the leaks, and the exit code as JSON. An incomplete disk measurement for a verified leak candidate shall appear under `unverified_growth` and degrade health without contributing to attributed leaks.

**CMD-DISK-LEDGER-10** When the heartbeat flag names a path, the system shall atomically publish each verdict with its observation time and include the `healthy_at` timestamp only on exit 0.

**CMD-DISK-LEDGER-11** If the heartbeat cannot be written, then the system shall report that to stderr and shall not change the health verdict.

**CMD-DISK-LEDGER-12** The system shall perform no removal of its own and shall invoke no reaper, so the detector contract owned by DL-26 holds end to end.

**CMD-DISK-LEDGER-13** When invoked, the system shall also report leaks still present after a close or a persisted reconciliation, as determined by DL-27.

**CMD-DISK-LEDGER-14** If a root cannot be measured completely, then the system shall flag the partial measurement and exit at least 1.

**CMD-DISK-LEDGER-15** If an older run has unexplained growth and its owner cannot be verified, then the system shall count that owner in `unverified_owners`, exclude that run from both `leaks` and `unverified_growth`, and exit at least 1.

**CMD-DISK-LEDGER-16** If arguments include a positional value, a negative grace period, a nonpositive window, a reclaim value below the default sentinel of -1, or heartbeat and ledger paths that name the same file or require either missing file to be a directory for the other, then the system shall exit 3 before writing a report or heartbeat.

**CMD-DISK-LEDGER-17** When the heartbeat is evaluated by the absence alarm, a missing, unhealthy or more than one hour old report shall produce a missing or undetermined health signal.

**CMD-DISK-LEDGER-18** If a caller supplies a reclaim observation without both a known root name and its nonnegative byte count for the selected window, then the system shall reject the invocation with exit 3.

## BDD Traceability

- Feature: `agm/test/bdd/features/disk_ledger_guardrails.feature`
- Test consequence: the feature enforces that both disk-ledger packages keep co-located SPEC coverage; a package that drops its SPEC fails the scenario.
- Command tests: `cmd/disk-ledger/main_test.go`, `cmd/disk-ledger/owner_evidence_test.go`, `cmd/disk-ledger/heartbeat_contract_test.go`
- Library spec: `pkg/diskledger/SPEC.md`
- Heartbeat consumer fixture: `cmd/disk-ledger/testdata/absence-alarm.json`
