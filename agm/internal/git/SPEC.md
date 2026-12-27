# Git And Worktree Safety Specification

<!-- Last audited at: 2026-07-09 -->

## Overview

`agm/internal/git` provides bounded repository, pull-request, and worktree
inspection plus guarded manifest commits and cleanup operations.

## Requirements

**GIT-01** When committing a manifest, the system shall operate from the containing repository and avoid including unrelated staged or unstaged files.

**GIT-02** When repository or pull-request state cannot be established, the system shall return an explicit unknown result instead of claiming a branch is merged.

**GIT-03** When listing worktrees, the system shall preserve branch, detached-head, and path state from Git's porcelain output.

**GIT-04** When evaluating worktree cleanup, the system shall retain dirty, unpushed, unmerged, or otherwise unsafe worktrees.

**GIT-05** When removing a worktree or branch, the system shall use the requested force policy and propagate Git failures.

**GIT-06** When resolving a comparison base, the system shall prefer the canonical remote main branch and report no base when the repository is unknown.

**GIT-07** When a caller supplies a directory inside a Git worktree, the system shall resolve the containing worktree root before inventory, removal, or ownership comparison.

**GIT-08** When listing worktrees, the system shall parse and preserve worktree lock state and lock reason from Git porcelain output.

**GIT-09** When unlocking a worktree, the system shall execute Git worktree unlock and succeed idempotently if the worktree is not locked.

**GIT-10** When locking a worktree, the system shall execute Git worktree lock with any requested reason and propagate Git failures.

**GIT-11** When asked for a repository's pull requests by branch, the system shall list them in one call, prefer an open pull request over a closed or merged one and otherwise the most recent, and leave out pull requests from forks.

**GIT-17** When asked for one branch's pull request, the system shall answer only with a pull request of this repository whose head branch has exactly that name, and shall otherwise report it as unknown.

**GIT-12** When reporting a worktree's last use, the system shall read only timestamps that creating, checking out or committing changes, so that inspecting a worktree never counts as using it, and shall return an error when one of them is missing or unreadable.

**GIT-13** When parking a worktree, the system shall store its uncommitted, untracked and ignored files other than build output as one commit on top of its HEAD, staged content that the files no longer have as that commit's second parent, and an otherwise unreferenced detached HEAD as it is, under `refs/agm/parked/`, without changing the worktree or its index. Parking the same work again shall give the same ref.

**GIT-14** If a worktree holds another repository, an ignored file that may have secrets in it, a git operation that waits to be continued, unresolved conflicts, a `HEAD` without a commit, a file whose changes git was told to hide, or more than 200 MiB to save, staged content included, or its files, index or `HEAD` change while it is being saved, then the system shall refuse to park it and shall create no ref.

**GIT-16** When running git or gh for a folder, the system shall work on the repository that the folder belongs to, whichever repository the environment names.

**GIT-15** When parking leaves ignored build output out, the system shall name it in the saved commit's message.

## BDD Traceability

- Feature: `agm/test/bdd/features/agm_diagnostics_package_guardrails.feature`
- Package tests: `agm/internal/git/*_test.go`
