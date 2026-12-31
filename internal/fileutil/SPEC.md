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

**FILEUTIL-03** When temporary data is complete, the system shall synchronize it before renaming it over the destination.

**FILEUTIL-04** When an atomic replacement succeeds, the system shall expose the complete new content with the requested file permissions.

**FILEUTIL-05** When an atomic write fails before replacement, the system shall remove its temporary file and preserve the existing destination.

**FILEUTIL-06** When an atomic write returns success, the system shall have made the new content, its requested permissions and the path that reaches it survive a crash, including when the directories were created by an earlier failed attempt or by a concurrent writer; an existing directory the caller cannot open is its owner's to persist.

**FILEUTIL-07** When an atomic write targets any destination name the filesystem accepts, the system shall not fail because of the length of its temporary name.

**FILEUTIL-08** The system shall be the only atomic-write implementation in the module; component packages, AGM included, shall call it rather than keep a copy.

## BDD Traceability

- Feature: `agm/test/bdd/features/internal_foundation_guardrails.feature`

## Test Traceability

- Unit package: `internal/fileutil`
