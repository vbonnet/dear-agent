# safe-pr Command Specification

<!-- Last audited at: 2026-07-20 -->

**Version:** 1.0
**Status:** Baseline
**Scope:** `cmd/safe-pr`.

## Overview

`safe-pr` is the sanctioned CLI for audited PR creation, closure, and reopening. It wraps
GitHub CLI operations with Wayfinder attribution, remote-url preflight, denied
interactive modes, timeout control, and optional CI verification after PR
creation.

## EARS Requirements

**SAFE-PR-01** When help is requested, the system shall print usage without treating it as an error.

**SAFE-PR-02** When no verb is provided, the system shall reject the command.

**SAFE-PR-03** When a PR command runs from a git repository, the system shall require the origin remote URL to target the sanctioned GitHub organization before invoking GitHub CLI.

**SAFE-PR-04** While the session can use the provider's GraphQL interface, when `create` is requested without `--skip-preflight`, the system shall run `make preflight-full` before invoking GitHub CLI.

**SAFE-PR-05** When `--skip-preflight` is provided, the system shall not run `make preflight-full` while retaining the Wayfinder and remote-url guards.

**SAFE-PR-06** When CI verification is requested after PR creation, the system shall check that the created PR has check runs.

**SAFE-PR-07** When a PR URL is returned, the system shall parse owner, repository, and PR number from GitHub URLs.

**SAFE-PR-08** When the canonical Wayfinder writer creates a schema 2.0 `planning` session with `project_name`, the system shall accept that trace as the sole attribution identity.

**SAFE-PR-09** When safe-pr control flow is tested, the system shall replace the GitHub mutation boundary so unit tests cannot create real pull requests.

**SAFE-PR-10** When safe-pr runs the repository full preflight, the system shall allow at least sixty minutes before terminating the gate.

**SAFE-PR-11** When `create --draft` succeeds, the system shall leave the pull request unarmed for its owner to advance. For the autonomous-merge carve-out categories that owner is a human; for an ordinary pull request the authoring agent may advance it.

**SAFE-PR-12** When pull request creation succeeds, the system shall not invoke a merge command after creation.

**SAFE-PR-13** When draft detection scans GitHub CLI arguments, the system shall treat `-R` and every other value-taking shorthand as consuming its repository value rather than interpreting that value as Boolean flags.

**SAFE-PR-14** When pull request creation runs, the system shall protect the linked worktree across both the full preflight and GitHub mutation boundaries.

**SAFE-PR-15** When pull request creation manages safe-pr lock ownership, the system shall hold a per-worktree operating-system serialization lock across the transaction so process termination releases liveness ownership without relying on reusable numeric process IDs.

**SAFE-PR-16** When pull request creation launches preflight, GitHub mutation, or CI-discovery commands, the system shall attach the active worktree transaction guard so child process lifetime remains part of the protected transaction after abrupt parent termination. For preflight, the guard runner shall require its argument to match its current working directory and shall close the inherited descriptor before it launches nested build or test processes, so detached test helpers cannot retain the transaction after the guard exits.

**SAFE-PR-17** When a protected safe-pr child command is canceled or times out, the system shall terminate its isolated process group and bound pipe draining before the parent releases Git worktree ownership.

**SAFE-PR-18** When an attributed safe-pr transaction finishes, the system shall append exactly one audit record whose exit code and error reflect the final acquisition, GitHub mutation, and worktree release outcome.

**SAFE-PR-19** When `reopen` is requested, the system shall require an explicit, non-blank reason and stamp the active Wayfinder trace into the reopening comment before invoking GitHub CLI.

**SAFE-PR-20** When `make preflight-full` fails, the system shall report the gate that failed, and the names of the failing tests when the gate collected them, rather than only the process exit status.

**SAFE-PR-21** When `--fixes <number>` is provided one or more times, the system shall record each number as a fixed pull request and shall not pass the flag through to GitHub CLI.

**SAFE-PR-22** While the session cannot use the provider's GraphQL interface, the system shall create, close, and reopen pull requests over REST behind the same Wayfinder, remote-url, preflight, worktree, and audit guards, and shall refuse before the preflight any GitHub CLI argument it cannot carry over.

**SAFE-PR-23** While pull requests are created over REST, when `create` names no head branch, the system shall refuse to create the pull request unless GitHub holds the current branch at the local commit.

**SAFE-PR-24** While the session cannot use the provider's GraphQL interface, when `create` is requested without `--skip-preflight`, the system shall run `make preflight` and `make test-affected` before creating the pull request, since the full preflight does not yet pass in a cloud session.

**SAFE-PR-25** While the session cannot use the provider's GraphQL interface, when `create` is requested without a draft flag, the system shall refuse to create the pull request, since its full test suite has not run.

**SAFE-PR-26** While pull requests are created over REST, when `create` names no base branch, the system shall use the base that git configuration names for the head branch, or else the repository's default branch, as the GitHub CLI does.

**SAFE-PR-27** When `create` is requested, the system shall take the risk tier from every repository-relative path that differs between the merge base and the pull request head, counting both sides of a rename, using the repository, base and head that `gh pr create` would use for the same arguments and Git settings, and shall treat a change whose paths cannot be listed, whose repository is chosen among remotes on several hosts without naming one, or whose requested head is not known as a pushed branch of the requested repository, as critical.

**SAFE-PR-28** If a critical change is requested without `--draft`, then the system shall refuse the creation before the preflight runs and shall name the path that makes it critical.

## BDD Traceability

- Feature: `agm/test/bdd/features/local_development_guardrails.feature`

## Test Traceability

- Unit package: `cmd/safe-pr`
