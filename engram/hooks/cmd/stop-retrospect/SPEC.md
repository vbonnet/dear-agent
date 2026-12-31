# Stop Retrospect Hook Specification

<!-- Last audited at: 2026-12-30 -->

## Overview

`engram/hooks/cmd/stop-retrospect` is an advisory stop-hook adapter that counts
the failed steps of a session and scans it for late promises. It prefers the
harness-provided transcript path and uses Claude project history only as a
compatibility fallback.

## EARS Requirements

**ESRH-01** When hook input is invalid, the command shall report the read failure and exit successfully so retrospective advice cannot block session shutdown.

**ESRH-02** When a transcript path is provided by the harness, the command shall analyze that path without model-family assumptions.

**ESRH-03** When no transcript path is provided, the Claude compatibility fallback shall accept only a path-separator-free session identifier, and shall never read the record of another session.

**ESRH-04** When no conversation can be found, the hook shall report a skipped passing check, and when one cannot be read to its end, a warning and no other check.

**ESRH-05** When a session record is scanned, the system shall read all of it, whatever its length and whatever the length of a line, and shall ignore malformed entries.

**ESRH-06** When assistant content is a string or an array of text blocks, the system shall extract text for promise analysis.

**ESRH-07** When potential late promises are found, the hook shall report warnings with bounded examples and shall remain advisory.

**ESRH-08** When hook execution exceeds 10 seconds, the shared stop-hook runner shall terminate the operation according to its timeout contract.

**ESRH-09** When a session record is scanned, the hook shall report how many steps the session finished and how many of them its harness marked as failed, counting each step once.

## BDD Traceability

- Feature: `agm/test/bdd/features/engram_hook_guardrails.feature`
- Package tests: `engram/hooks/cmd/stop-retrospect/*_test.go`
