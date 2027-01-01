# Release Build Command Specification

<!-- Last audited at: 2026-12-27 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `tools/release-build`.

## Overview

`release-build` compiles the programs that `.github/workflows/release.yml`
attaches to a GitHub release. The list of programs and platforms lives here, in
Go, so that a pull request tests it. The workflow itself first runs when a tag is
pushed, which is too late to learn that a program is missing.

## EARS Requirements

**RELEASEBUILD-01** When the command runs, the system shall build every command in the README's "What's in here" table and every command that the README installs with `go install`, for Linux and macOS on amd64 and arm64.

**RELEASEBUILD-02** The system shall name each output after the directory of the command it was built from, followed by its operating system and architecture.

**RELEASEBUILD-03** When a program is built, the system shall stamp the given version, the current commit, and the build time into every variable that a shipped program reads them from.

**RELEASEBUILD-04** If a program fails to build, the system shall stop and exit with a non-zero status that names the program.

**RELEASEBUILD-05** If the version is missing or blank, the system shall exit with a non-zero status before it builds anything.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- That feature only checks that this file exists. The command wraps `go build`
  for one workflow and has no cross-harness surface, so its behavior is proven by
  `tools/release-build/main_test.go`, which builds stamped programs and runs them.

## Test Traceability

- Unit package: `tools/release-build`
- Consumer: `.github/workflows/release.yml`
