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

**GIT-21** When asked which ignored file of a worktree to keep, the system shall name the first one that is neither inside a folder that an install or a build fills nor recognizable as build output, shall name a settings or infrastructure state file also inside a build folder, and shall return an error when Git cannot list them.

**GIT-12** When reporting a worktree's last use, the system shall read only timestamps that creating, checking out or committing changes, so that inspecting a worktree never counts as using it, and shall return an error when one of them is missing or unreadable.

**GIT-18** When slimming a worktree, the system shall leave every file with changes that are not staged, every untracked and ignored file, the index with what is staged in it, all commits and every other worktree as they are, so that `git sparse-checkout disable` restores the worktree exactly.

**GIT-19** If a worktree is sparse already or has a deletion that is not staged, then the system shall report that it cannot be slimmed.

**GIT-20** When reporting a worktree's last edit, the system shall return the newest time among its changed and untracked files and shall not change the index.

## BDD Traceability

- Feature: `agm/test/bdd/features/agm_diagnostics_package_guardrails.feature`
- Package tests: `agm/internal/git/*_test.go`
