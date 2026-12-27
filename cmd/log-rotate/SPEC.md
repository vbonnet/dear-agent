# Agent Log Rotation Command Specification

<!-- Last audited at: 2026-07-09 -->

## Overview

`cmd/log-rotate` bounds append-only AGM, VROOM, and dear-agent state logs by
size, age, count, and optional compression.

## EARS Requirements

**LRC-01** When no targets are supplied, the command shall select only single-link regular files at the VROOM trail and dear-agent state log locations under a literal absolute home, skip linked files and directory components below that home, and refuse a missing or relative home before rotation.

**LRC-02** When explicit target patterns are supplied, the command shall expand a leading home reference literally, expand globs in the supplied suffix, and select regular files in deduplicated lexical order while skipping symlink entries even when named explicitly.

**LRC-03** When a live log exceeds the configured size, the command shall rotate it through the shared log-rotation implementation.

**LRC-04** When rotated siblings exceed age or count limits, the command shall apply retention only to selected logs processed without error and leave the history of failed and unselected logs intact.

**LRC-05** When dry-run mode is selected, the command shall report intended rotation and pruning without changing files.

**LRC-06** When no files match scheduled patterns, the command shall report no matches and exit successfully.

**LRC-07** When discovery or rotation fails for a target, the command shall report the error, continue processing other files and directories and return exit code 1 even if no target succeeded.

**LRC-08** When size, duration, or glob syntax is invalid, the command shall return the usage exit code without rotating files.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_safety_command_guardrails.feature`
- Package tests: `cmd/log-rotate/*_test.go`
