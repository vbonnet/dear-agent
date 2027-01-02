# Disk Ledger Specification

<!-- Last audited at: 2026-12-08 -->

Attributes disk growth to the agent run that caused it, and decides whether the
reclaim path is actually reclaiming anything.

Free-space thresholds answer the wrong question: they cannot name which run
leaked, and they only fire once the volume is nearly full, by which point the
evidence is gone. On 2026-09-08 the shared Go build cache grew from 1.4 MB to
44 GiB in four days while every disk alarm stayed green, because the host still
had roughly 70 GiB free.

## EARS Requirements

### Measurement

**DL-01** When measuring a path, the system shall report allocated bytes as the sum of st_blocks times 512 over distinct file and directory inodes on the root device, skipping subtrees on other devices.

**DL-02** When a tree contains several links to one inode, the system shall count that inode once within the tree and describe allocated bytes as referenced blocks, since external links and copy-on-write clones may retain those blocks.

**DL-03** The system shall not follow symbolic links, so bytes owned by another tree are never charged to the tree that points at them.

**DL-04** When measuring a path, the system shall report apparent bytes alongside allocated bytes, because sparse files make the two disagree by a large factor.

**DL-05** If a path does not exist, then the system shall report zero usage marked missing rather than an error.

**DL-06** If part of a tree is unreadable, then the system shall return the partial total marked partial. A child that disappears during enumeration shall contribute zero without making the remaining inventory partial.

### Ledger

**DL-07** When a run opens an entry, the system shall record the run id, the owner, the kind, the absolute path resolved at open, and the usage measured at that moment.

**DL-08** When a run closes an entry, the system shall charge only positive growth in referenced blocks since a complete opening measurement. If the baseline is incomplete, the system shall identify growth as unknown and charge zero.

**DL-09** When a run closes after removing everything it created, the system shall record zero leaked bytes.

**DL-10** If an open reuses a run ID or a close has no matching open run, then the system shall report an error and leave the durable history unchanged, including when independent writers race.

**DL-11** The system shall write leaked bytes on every close record including zero, so a reader can distinguish nothing-leaked from nothing-ran.

### Reconciliation

**DL-12** When an entry was opened and never closed and its owner is no longer live, the system shall attribute only positive growth beyond the opening measurement to that owner.

**DL-13** While an open entry is younger than the grace period, the system shall not report it as a leak, because a slow run must never be mistaken for a leaked one.

**DL-14** While an open entry owner is live or its liveness is unverified, the system shall exclude that entry from attributed leaks.

**DL-15** If an open entry path no longer exists, then the system shall report no leak for it even though it was never closed.

### Budgets and reclaim health

**DL-16** When a tracked root exceeds its byte budget, the system shall report that root as over budget.

**DL-17** If a budgeted root does not exist, then the system shall not report it as over budget.

**DL-18** When an over-budget root has a measured zero reclaim in the window, the system shall report silent_gc even if another root reclaimed bytes.

**DL-19** When one or more roots exceed their budgets, every such root has positive measured reclaim in the window and all measurements are complete, the system shall report pressure.

**DL-20** While every tracked root is fully measured or confirmed absent and none is over budget, the system shall report ok even when nothing was reclaimed.

**DL-21** The system shall track by default the shared Go build caches, the module cache, the lint cache, and the preflight scratch roots, resolving the lint and preflight roots under the same cache directory their producers write to.

### Reporting

**DL-22** The system shall report health on the repository health-binary exit contract of 0 healthy, 1 degraded, 2 down, and 3 usage.

**DL-23** When the reclaim path is silently doing nothing, the system shall exit 2.

**DL-24** When leaks are attributable to dead owners, the system shall exit at least 1 even when every tracked root is within budget.

**DL-25** If any over-budget root lacks a valid reclaim observation for that same root and window and no root qualifies for silent_gc, then the system shall report unknown and exclude unrelated reclaim totals.

**DL-26** The system shall not delete anything, because remediation belongs to the existing reapers and a defect in a detector must not destroy data.

### Recovery

**DL-27** When a run closed with leaked bytes or reconciliation persisted a leak, the system shall re-measure its path and attribute any growth beyond its baseline that is still present, unless a later open of the same path supersedes that finding.

**DL-28** When a close names a run whose open record was written by another process, the system shall take the baseline from that durable open record.

**DL-29** If the closing measurement is incomplete or the close record cannot be written or synced, then the system shall keep the run closable so the close can be retried.

**DL-30** If a ledger line is malformed, then the system shall skip that line and keep every valid record after it.

**DL-31** If the remaining bytes of an unclosed entry cannot be measured, then the system shall report that entry marked partial rather than as no leak.

**DL-32** If a root measurement is partial, then the system shall report at least degraded health and identify that root in the report.

## BDD Traceability

- Feature: `agm/test/bdd/features/disk_ledger_guardrails.feature`
- Test consequence: the feature enforces that both disk-ledger packages keep co-located SPEC coverage; a package that drops its SPEC fails the scenario.
- Package tests: `pkg/diskledger/measure_test.go`, `ledger_test.go`, `ledger_recovery_test.go`, `writer_contract_test.go`, `budget_test.go`, `attribution_test.go`, `root_evidence_test.go`, `devkey_linux_test.go`
- Command tests: `cmd/disk-ledger/main_test.go`
