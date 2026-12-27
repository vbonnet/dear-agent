# Absence Alarm Specification

<!-- Last audited at: 2026-09-04 -->
<!-- Audit scope: pkg/absencealarm (domain) + cmd/absence-alarm (CLI), both
     present at this revision. cmd/absence-alarm/SPEC.owner delegates here.

     Domain (pkg/absencealarm/*_test.go):
       AA-01 through AA-06 (pulse classification), AA-09 (journal record),
       AA-11 (re-dispatch interval decision), AA-14 (snooze rejection),
       AA-18 (unreadable alarm state), AA-19 (configuration loading),
       AA-25 (deadline → UNDETERMINED),
       AA-26 through AA-28 (json-timestamp pulse classification).

     CLI (cmd/absence-alarm/main_test.go):
       AA-07 (exit 1 when absent/undetermined), AA-08 (exit 0 when healthy),
       AA-10 (notify on transition), AA-12 (recovery notification),
       AA-13 (snooze applied → SNOOZED), AA-15 (expired snooze re-alarms),
       AA-16 (heartbeat written on tick completion),
       AA-17 (notification dispatch failure reported on stderr),
       AA-20 (dry-run: no writes, no notifications),
       AA-21 (report emitted to stdout), AA-22 (--json flag),
       AA-23 (persistence failure reported, exit code unchanged). -->

## Purpose

`cmd/absence-alarm` is the fleet-wide generalization of the disk-watchdog's
reaper-liveness check (DW-17): a launchd-driven tick that alarms on the
ABSENCE of expected positive events, not on the presence of errors.

Every silent multi-week outage in the 2026-07/08 window shared one shape: a
mechanism stopped producing its positive event and nothing was watching for
that event, so the gap was invisible until a human tripped over it.
Concretely: `com.dear-agent.mergeloop` was `launchctl disable`d around
2026-07-22 and stayed dark for 41 days; OTel span production stopped for ~46
days while a daily check kept reporting success; the VROOM supervisors were
down ~44 days; the sandbox GC failed on every hourly tick for a month into an
unread log (the DW-17 lineage); the disk-watchdog itself logged thousands of
identical failed remediations that nothing consumed. Error-presence
monitoring cannot see any of these, because a dead process emits no errors.

The absence alarm inverts the question. It carries a declarative set of
**pulses** - expected positive events with a maximum silence window - and
alarms LOUDLY when a pulse has not been observed inside its window: a merge
into main, fresh OTel traces, a supervisor heartbeat, a completed sweep,
a critical launchd job still loaded. It runs as a host-level launchd tick,
independent of the mesh, Dispatch, and any agent session, because "the
watcher lives inside the thing being watched" is the exact anti-pattern that
produced the 46-day OTel gap (the prior health check degraded into a
sandboxed reminder addressed to an offline Dispatch).

The OTel restore sharpened the diagnosis this tool answers. The fleet did
not lack absence detectors: `cmd/jaeger-health` already implemented exactly
the right check (alive but no traces in the lookback window reports
degraded, exit 1) while OTel sat dark for 46 days - because nothing ran it,
and no sink consumed its exit code. What was missing is generic: a registry
of liveness checks, a scheduler that guarantees each one runs, and an alarm
sink that escalates each failure to a human even when the mesh is down.
That is this tool's decomposition:

- **Registry**: the pulse config. Each entry declares one expected positive
  event and how to probe it.
- **Scheduler**: the launchd tick. One job runs every registered check; a
  check can no longer exist without being run.
- **Sink**: the alarm ladder - desktop notification with backoff, the
  escalation journal, the exit code - one shared, tested path instead of a
  seventh bespoke notify implementation.

Probe checks themselves follow the `jaeger-health` pattern: small,
spec-pinned, no-side-effect binaries sharing the exit contract 0 healthy /
1 degraded / 2 down / 3 usage, registered here as `command` pulses.
`jaeger-health` is the first registered check; `merge-health` (the
merge-pipeline absence probe, EARS MH-01..MH-08) is its first deliberate
sibling; bead-close and sweep-success checks follow the same shape rather
than becoming bespoke one-liners inside this config.

Three design rules carried over from the disk-watchdog retros:

- **Undetermined is not OK** (DW-28 lineage): a probe that cannot be
  evaluated alarms exactly like an absent pulse. "Could not check" must never
  print as health.
- **Silence may not be purchased permanently** (the mergeloop lesson): a
  pulse can be snoozed only with an explicit expiry, and an over-long or
  expiry-less snooze is a usage error, so "disabled temporarily" cannot
  silently become "disabled forever".
- **Degrade toward louder, never toward quieter**: losing the dedup state
  file re-notifies; a notification dispatch failure never masks the alarm
  exit code; a config error refuses to run a subset rather than silently
  unmonitoring part of the fleet (DW-31 lineage).

The alarm ladder is transition-plus-backoff: one desktop notification when a
pulse goes absent, re-notifications at escalating intervals while it stays
absent, one recovery notification when it returns. A standing alarm can
neither fall silent nor become notification noise that trains the operator to
ignore it - both failure modes are attested in the retro record.

Every tick writes its own heartbeat file so an independent watcher (the
disk-watchdog, or a second trivial launchd job) can alarm on the absence of
the absence alarm itself.

## EARS Requirements

**AA-01** When a file-mtime pulse's file has a modification time older than the pulse window, the system shall classify the pulse as ABSENT.

**AA-02** When a file-mtime pulse's file does not exist, the system shall classify the pulse as ABSENT with a reason recording that the file is missing.

**AA-03** When a launchd pulse's label does not appear in the launchd job listing, the system shall classify the pulse as ABSENT.

**AA-04** When a command pulse's command exits non-zero, the system shall classify the pulse as ABSENT with the exit status in the reason.

**AA-05** If a pulse's probe cannot be evaluated (the launchd listing cannot be obtained, a command cannot be started, or a file's metadata cannot be read for a reason other than absence), then the system shall classify the pulse as UNDETERMINED and the system shall alarm exactly as for an absent pulse.

**AA-06** When a pulse's evidence timestamp is more than the clock-skew tolerance (5 minutes) in the future, the system shall classify the pulse as UNDETERMINED.

**AA-07** When at least one pulse is ABSENT or UNDETERMINED, the system shall exit 1.

**AA-08** When every pulse is PRESENT or SNOOZED, the system shall exit 0.

**AA-09** When a pulse is ABSENT or UNDETERMINED, the system shall append one alarm record carrying the pulse name, status, reason, window, evidence timestamp, and consecutive-miss count to the escalation journal.

**AA-10** When a pulse transitions from healthy to ABSENT or UNDETERMINED, the system shall dispatch a notification naming the pulse and the expected event.

**AA-11** While a pulse remains ABSENT or UNDETERMINED, the system shall re-dispatch a notification only when the alarm age crosses an escalation point (1h, 6h, 24h, then every 24h), so a standing alarm neither falls silent nor becomes noise.

**AA-12** When a pulse transitions from ABSENT or UNDETERMINED back to PRESENT, the system shall dispatch one recovery notification and the system shall clear that pulse's alarm state.

**AA-13** When a snooze entry names a pulse and carries an expiry in the future within the maximum snooze horizon (14 days), the system shall classify the pulse as SNOOZED and the system shall not notify for it.

**AA-14** When a snooze entry has no expiry or an expiry beyond the maximum snooze horizon, the system shall reject the configuration with a usage error and exit 2.

**AA-15** When a snooze entry's expiry has passed, the system shall evaluate the pulse normally and the system shall include the expired snooze in any alarm reason for that pulse.

**AA-16** When a tick completes and dry-run mode is not set, the system shall write a heartbeat file recording the tick time and every pulse's status, so an independent watcher can alarm on the absence of the absence alarm itself.

**AA-17** If dispatching a notification fails, then the system shall report the failure on stderr and the system shall not change its exit code.

**AA-18** If the alarm-state file cannot be read, then the system shall treat every alarming pulse as newly transitioned and notify for it, so losing dedup state degrades toward louder rather than toward silent.

**AA-19** When the pulse configuration cannot be loaded, contains no pulses, or contains an invalid pulse (unknown type, missing required field, non-positive window on a file-mtime pulse, or a duplicate name), the system shall exit 2 with a usage error rather than evaluate a subset.

**AA-20** While dry-run mode is set, the system shall evaluate and report pulses but the system shall not notify, shall not write alarm state, shall not write the heartbeat, and shall not append to the escalation journal.

**AA-21** The system shall include every configured pulse exactly once in its report, with the pulse's status, reason, window, and evidence timestamp.

**AA-22** When JSON output mode is set, the system shall emit the full report as a single JSON object on stdout.

**AA-23** If appending to the escalation journal or writing the heartbeat or state file fails, then the system shall report the failure on stderr and the system shall not change its exit code.

**AA-24** When a pulse is evaluated, the system shall bound that evaluation with a per-pulse deadline inside a bounded tick deadline, and the system shall continue evaluating the remaining pulses.

**AA-25** If a pulse's probe does not finish before its deadline, then the system shall classify that pulse as UNDETERMINED rather than ABSENT, because a check that did not complete is not evidence that the monitored event is missing.

**AA-26** When a json-timestamp pulse's file has a content timestamp older than the pulse window, the system shall classify the pulse as ABSENT.

**AA-27** When a json-timestamp pulse's file does not exist, the system shall classify the pulse as ABSENT with a reason recording that the file is missing.

**AA-28** If a json-timestamp pulse's file cannot be read, is not valid JSON, or does not contain the configured field, then the system shall classify the pulse as UNDETERMINED.

**AA-29** When a valid default host configuration lacks `sandbox-gc-tick`, the system shall supply the scheduled sweep timestamp probe in memory with a six-hour window.

**AA-30** When a host has configured its own `sandbox-gc-tick` or loads a different configuration path, the system shall preserve that pulse selection without updating the file.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`
- Package tests: `pkg/absencealarm/*_test.go` (domain)

- CLI tests: `cmd/absence-alarm/main_test.go` (AA-07, AA-08, AA-10, AA-12,
  AA-13, AA-15, AA-16, AA-17, AA-20, AA-21, AA-22, AA-23,
  AA-24 (per-pulse + tick deadline; remaining pulses continue after a hung probe))
