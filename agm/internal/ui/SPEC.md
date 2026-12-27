# AGM Operator UI Specification

<!-- Last audited at: 2026-08-14 -->

## Overview

`agm/internal/ui` provides accessible operator forms, pickers, confirmations,
themes, hierarchy views, tables, JSON output, and cleanup selection.

## Requirements

**UI-01** When UI configuration is absent, the system shall use complete defaults and merge partial configuration without clearing omitted values.

**UI-02** When no-color or screen-reader mode is enabled, the system shall remove color dependence and provide textual status equivalents.

**UI-03** When rendering session tables or hierarchies, the system shall preserve status grouping, parent-child structure, stable ordering, and bounded column widths.

**UI-04** When JSON output is requested, the system shall emit the maintained session schema and represent an empty result consistently.

**UI-05** When an operator form or picker has no valid choices, the system shall return an explicit error instead of presenting an unusable interaction.

**UI-06** When an operator selects cleanup actions, the system shall bind each choice to its stable session ID and return only those targets and actions, even when display names match.

**UI-07** When confirmation is disabled by configuration, the system shall follow the configured non-interactive default deterministically.

**UI-08** When prompting for batch cleanup confirmation, the system shall display every selected archive and deletion target with its stable session ID and the irreversible-delete warning before accepting input.

**UI-09** If the batch cleanup confirmation cannot display the selected targets, then the system shall not confirm the batch.

**UI-10** If the operator interrupts the batch cleanup confirmation, then the system shall return without confirming or waiting for further input.

## BDD Traceability

- Feature: `agm/test/bdd/features/agm_product_surface_guardrails.feature`
- Package tests: `agm/internal/ui/*_test.go`
- Shared configuration/default tests: `agm/internal/config/config_strict_test.go`
- Root projection test: `agm/cmd/agm/new_sandbox_test.go`
