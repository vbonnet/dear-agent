# Wayfinder lessons search requirements specification

<!-- Last audited at: 2026-12-26 -->

**Status:** Active
**Scope:** Read-only search of past retrospectives for `wayfinder session lessons`.

## EARS requirements

**WFLESSONS-01** When an archive is searched, the system shall search Markdown files named with `retro` or under a `retrospectives` directory, including when that directory is the archive root, and shall skip Git internals and `node_modules`.

**WFLESSONS-02** When matches are ranked, the system shall order them by distinct terms mentioned, then by matching lines, then by path, so the same archive and terms always give the same order.

**WFLESSONS-03** When two retrospectives are byte-identical, the system shall count and report them once.

**WFLESSONS-04** When a file or directory cannot be read, or a retrospective is larger than 1MB, the system shall count it as not searched and continue.

**WFLESSONS-05** If no non-blank term is given or the archive root is not a readable directory, then the system shall return an error.

## BDD Traceability

- Package tests: `wayfinder/cmd/wayfinder-session/internal/lessons/*_test.go`
- Command: `wayfinder/cmd/wayfinder-session/commands/lessons.go`
- Feature: `agm/test/bdd/features/wayfinder_internal_package_guardrails.feature`
