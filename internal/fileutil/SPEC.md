# Atomic File Write Specification

<!-- Last audited at: 2026-12-31 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `internal/fileutil`.

## Overview

`internal/fileutil` provides the shared crash-resistant replacement path for
state, configuration, and plan files across dear-agent components.

## EARS Requirements

**FILEUTIL-01** When an atomic write targets a missing parent directory, the system shall create the parent with private permissions.

**FILEUTIL-02** When data is written atomically, the system shall create the temporary file in the destination directory.

**FILEUTIL-03** When temporary data is complete, the system shall apply the requested permissions and synchronize the file before renaming it over the destination.

**FILEUTIL-04** When an atomic replacement succeeds, the system shall expose the complete new content with the requested file permissions.

**FILEUTIL-05** When an atomic write fails before replacement, the system shall remove its temporary file and preserve the existing destination.

**FILEUTIL-06** When an atomic replacement has renamed the file into place, the system shall synchronize the destination directory and report a failure of that sync.

**FILEUTIL-07** When a durable directory creation makes new directories, the system shall synchronize the parent of each new directory, from the highest new component down.

**FILEUTIL-08** When synchronizing a parent of a newly created directory fails, the system shall remove the directories it created that are still empty, so that a retry creates and synchronizes them again.

**FILEUTIL-09** The system shall be the only atomic-write implementation in the module; component packages, AGM included, shall call it rather than keep a copy.

## BDD Traceability

- Feature: `agm/test/bdd/features/internal_foundation_guardrails.feature`

## Test Traceability

- Unit package: `internal/fileutil`
