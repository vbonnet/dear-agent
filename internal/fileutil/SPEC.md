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

**FILEUTIL-07** When a durable directory creation returns success, the system shall have synchronized every ancestor of the directory from the filesystem root down, whether or not this call created the directory, skipping only an existing ancestor the caller cannot open.

**FILEUTIL-08** When synchronizing an ancestor fails, the system shall return the failure, and a retry shall synchronize the whole ancestry again.

**FILEUTIL-10** When naming the temporary file, the system shall use at most 32 bytes of the destination name, cut on a character boundary, so that any destination name the filesystem accepts can be written.

**FILEUTIL-09** The system shall be the only atomic-write implementation in the module; component packages, AGM included, shall call it rather than keep a copy.

## BDD Traceability

- Feature: `agm/test/bdd/features/internal_foundation_guardrails.feature`

## Test Traceability

- Unit package: `internal/fileutil`
