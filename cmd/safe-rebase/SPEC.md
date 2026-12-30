# safe-rebase Command Specification

<!-- Last audited at: 2026-07-08 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `cmd/safe-rebase`.

## Overview

`safe-rebase` is the sanctioned CLI for rebasing feature worktrees, and, in
`--pr` mode, for bringing a pull request up to date on GitHub. It parses
repository, base branch, dry-run, and automation options before delegating to
`internal/safegit` so protected branches, preflight, conflicts, and force-push
handling stay centralized.

## EARS Requirements

**SAFE-REBASE-01** When help is requested, the system shall print usage without treating it as an error.

**SAFE-REBASE-02** When rebase arguments are malformed, the system shall reject the command before invoking git.

**SAFE-REBASE-03** When a repository directory is not provided, the system shall default to the current directory.

**SAFE-REBASE-04** When a base branch is not provided, the system shall use the configured default base.

**SAFE-REBASE-05** When arguments are valid, the system shall delegate to the safe rebase policy.

**SAFE-REBASE-06** When invoked with `--pr` and `--repo`, the system shall ask GitHub to rebase that pull request onto its base with the head SHA it read as the expected head, without touching a local checkout.

**SAFE-REBASE-07** If the pull request is not open, its head is in another repository, its head branch is main, master or the repository's default branch, the default branch is not reported, or its head branch equals its base, or GitHub returned it incompletely, then the system shall refuse without requesting a rebase.

**SAFE-REBASE-08** If `--pr` is combined with `-C`, `--base` or `--auto`, or given without `--repo`, then the system shall reject the command before contacting GitHub.

**SAFE-REBASE-09** While the session cannot use the provider's GraphQL interface, when invoked with `--pr` and `--repo`, the system shall apply the same refusals, shall ask GitHub to merge the base into that pull request's head with the head SHA it read as the expected head, since REST offers no rebase, and shall instead report that nothing is to be done when the head already contains the base's newest commit.

## BDD Traceability

- Feature: `agm/test/bdd/features/local_development_guardrails.feature`

## Test Traceability

- Unit package: `cmd/safe-rebase`
- PR mode policy: `internal/safegit/pr_rebase_test.go` (SAFE-REBASE-06, SAFE-REBASE-07)
- PR mode without GraphQL: `internal/safegit/pr_rebase_rest_test.go` (SAFE-REBASE-09)
