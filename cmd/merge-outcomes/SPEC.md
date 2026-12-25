# Merge Outcomes Specification

<!-- Last audited at: 2026-12-23 -->

## Purpose

`cmd/merge-outcomes` reports how often merged work needed a follow-up fix. The
repository already counts merges (`cmd/merge-health`) and spend, but neither
says whether what merged was right. A revert rate can't say it here, because the
repository fixes forward and reverts stay near zero however much breaks.

It takes each later `fix` or `revert`, blames the lines that change replaced,
and credits the pull requests that wrote them. This is the published SZZ method
for finding the change that introduced a defect. The result is an estimate
meant for comparing one period with the next, not a verdict on one pull request.

It reports, and never gates. A threshold would reward labelling a fix as
something else, which would blind the measure.

## EARS Requirements

**MO-01** When a change whose subject marks it as a fix or revert replaces lines of code, the system shall count it as a follow-up fix of each pull request that wrote at least 20% of those lines and merged within the settle time before it by their recorded commit times, so that a sweeping change does not count against every pull request it brushes past.

**MO-02** The system shall measure only pull requests that merged at least the settle time ago, since a newer one has had less time to need a fix and would make recent work look better than it is.

**MO-03** The system shall report the same measure for the preceding period of equal length, so that one number can be read as a direction.

**MO-04** The system shall not measure pull requests written by bot accounts, shall count a follow-up fix whoever wrote it, and shall ignore replaced lines that are blank, comments, tests, prose, fixtures, or dependency locks, since a fix there does not repair behavior.

**MO-05** When no pull request merged in a period, the system shall report that nothing merged and shall give no rate, rather than report a rate of zero.

**MO-06** If the clone is shallow or the repository or ref cannot be read, or the report cannot be written, then the system shall report the error and exit 2 rather than succeed, since blame in a shallow clone credits old lines to the wrong change.

**MO-07** If the window, settle time, or timeout is not positive, then the system shall report a usage error and exit 3.

**MO-08** When the report is produced, the system shall exit 0 whatever the rate is, and shall print JSON instead of Markdown when asked.

**MO-09** The system shall not write to the repository, run the converters its settings name, or use the network, and shall bound its run with a single deadline.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`

## Test Traceability

- `cmd/merge-outcomes/main_test.go`
