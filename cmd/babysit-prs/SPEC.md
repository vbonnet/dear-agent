# Babysit PRs Command Specification

<!-- Last audited at: 2026-07-09 -->

## Overview

`cmd/babysit-prs` serializes safe rebases and guarded merges for repositories
that require linear history.

## EARS Requirements

**BPR-01** When open pull requests are listed, the command shall exclude drafts, and shall stop once it has merged the configured limit. A pull request that is not merged, as in a dry run, does not count toward the limit.

**BPR-02** When the open pull-request count exceeds the configured cap, the command shall apply backpressure without attempting a merge.

**BPR-03** While the session can use the provider's GraphQL interface, when a pull request is behind its base, the command shall request an update-branch rebase before merge evaluation.

**BPR-04** When a pull request is considered for merge, the command shall delegate the merge predicate and squash operation to `safe-merge`.

**BPR-05** When one pull request cannot be updated or merged, the command shall report that result and continue with later pull requests.

**BPR-06** When a per-pull-request timeout expires, the command shall terminate the child operation and return a contextual timeout error.

**BPR-08** When dry-run mode is enabled, the command shall forward dry-run behavior to `safe-merge`, shall not perform a merge, and shall not update any pull-request branch.

**BPR-12** When help is requested, the command shall print its usage and shall neither list, update, nor merge a pull request, whatever other arguments are given and in whatever order.

**BPR-09** While the session cannot use the provider's GraphQL interface, when open pull requests are listed, the command shall read every page of the list over REST, and shall stop before updating or merging any pull request when a page is refused, late, or incomplete.

**BPR-10** While the session cannot use the provider's GraphQL interface, when a pull request is behind its base and its head is an unprotected branch of the same repository, the command shall ask the provider to merge the base into the head it read, instead of a rebase, before merge evaluation.

**BPR-11** When a ready pull request comes from a fork, has an author other than the repository owner or Dependabot, or has no reported author, the command shall neither update nor merge it, and shall still count it toward the configured cap.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- Package tests: `cmd/babysit-prs/*_test.go`

## Retired requirement IDs

`BPR-07` covered forwarding a reason for skipping bot review. `safe-merge` dropped that bypass in #489, and `pretool-bypass-guard` refuses it: the bot is waited for, or the merge is escalated as `docs/adr/ADR-031-agent-escalation-path.md` describes. The ID is retired with no replacement.
