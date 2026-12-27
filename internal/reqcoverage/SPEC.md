# internal/reqcoverage — Requirements Specification (EARS)

<!-- Last audited at: 2026-12-08 -->

**Status:** Active
**Scope:** Per-requirement BDD coverage of an EARS SPEC.

## Overview

`reqcoverage` is the coverage stage of the SPEC → BDD → BUILD pipeline.
`internal/earslint` proves a SPEC is well formed and `internal/earsbdd` drafts
tagged scenarios from it; this package proves that every requirement is named
by at least one real scenario before implementation starts. It reads files
only and never executes steps; the strict BDD runner owns step execution.

A scenario covers a requirement when the scenario, or one of its `Examples`
blocks, carries the tag `@<ID>` and the scenario has at least one step.

## EARS Requirements

**RQC-01** When the SPEC contains no EARS requirement, the system shall report a no-requirements finding.

**RQC-02** When an EARS requirement has no bold identifier prefix, the system shall report a missing-ID finding at that requirement's line.

**RQC-03** When two EARS requirements share an identifier, the system shall report a duplicate-ID finding at the later requirement.

**RQC-04** When a scenario or one of its Examples blocks is tagged with a requirement identifier and the scenario has at least one step, the system shall record that scenario as covering the requirement.

**RQC-05** When a requirement identifier appears only as a Feature or Rule tag, the system shall not count that tag as coverage.

**RQC-06** When a tagged scenario has no steps, the system shall report an empty-scenario finding and shall not count it as coverage.

**RQC-07** When an identified requirement has no covering scenario, the system shall report an uncovered-requirement finding naming the identifier.

**RQC-08** When a scenario tag names an identifier that shares a SPEC requirement's stem (the identifier without its final number, including any hyphen) but that the SPEC does not define, the system shall report an unknown-requirement-tag finding.

**RQC-09** When a feature file is not valid Gherkin or a SPEC, feature, coverage configuration, or `.earslint.yml` file exceeds the read limit, the system shall return an error instead of a coverage result.

**RQC-10** When a coverage configuration entry matches no regular `.feature` file, the system shall return an error naming the entry.

**RQC-11** When a coverage configuration has an unknown field, an empty feature list, or more than one YAML document, the system shall return an error.

**RQC-12** When a project directory has no `.bddcoverage.yml`, the system shall report that coverage is not configured instead of reporting findings.

**RQC-13** When a project directory has a `.bddcoverage.yml`, the system shall resolve its feature entries relative to that directory and check the named SPEC file against them.

**RQC-14** When an Examples block of a tagged scenario has no rows, the system shall not count that block's tags as coverage, and when no Examples block of the scenario has rows, the system shall report an empty-scenario finding.

**RQC-18** When a tagged scenario has no Examples block and is declared with a Scenario Outline keyword of its feature's Gherkin dialect, the system shall report an empty-scenario finding and shall not count it as coverage.

**RQC-15** When a requirement identifier has no hyphen before its number, the system shall match scenario tags to that identifier exactly as it matches hyphenated identifiers.

**RQC-16** When a project directory has a `.bddcoverage.yaml` instead of a `.bddcoverage.yml`, or its `.bddcoverage.yml` is a link to a missing file, the system shall return an error instead of reporting that coverage is not configured.

**RQC-17** When a project directory has a `.earslint.yml` that sets a requirement keyword, the system shall detect SPEC requirements by that keyword instead of "shall".

## BDD Traceability

- Feature: `agm/test/bdd/features/requirement_coverage_gate.feature`
- Unit tests: `internal/reqcoverage/reqcoverage_test.go`
- Consumer: Wayfinder BUILD-start gate, [`wayfinder/SPEC.md`](../../wayfinder/SPEC.md) WAY-20
