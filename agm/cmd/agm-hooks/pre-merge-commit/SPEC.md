# Pre-Merge Commit CI Gate Hook Specification

<!-- Last audited at: 2026-07-04 -->

## Overview

`pre-merge-commit` enforces local CI gate policy during git merge commits.

## EARS Requirements

**PMC-01** When neither an automatic merge callback nor a pending merge is present, the hook shall skip CI gate execution.

**PMC-02** When Git invokes the hook during an automatic merge, the hook shall load the target branch policy before Git writes `MERGE_HEAD`. A manual invocation during a pending merge shall locate `MERGE_HEAD` through Git, including when the worktree uses a separate Git directory.

**PMC-03** When the policy allows a configured bypass and `SKIP_CI_GATES` requests it, the system shall allow the merge and record a bypass audit entry.

**PMC-04** When dry-run mode is requested, the system shall report the workflows that would run without executing them.

**PMC-05** When required workflows fail under a blocking policy, the hook shall report remediation and return a failing exit code. If Git supplies `GIT_INDEX_FILE`, the hook shall leave the index and worktree under Git's control, including when a commit hook checks a resolved merge. Only a manual check of a pending merge without that variable shall request rollback.

**PMC-06** When all required workflows satisfy the policy, the system shall allow the merge.

## BDD Traceability

- Feature: `agm/test/bdd/features/hook_parity.feature`
- Package tests: `agm/cmd/agm-hooks/pre-merge-commit/main_test.go`, `agm/cmd/agm-hooks/pre-merge-commit/merge_lifecycle_test.go`
- Test consequence: Real Git merges must select the target policy, reject malformed policy, retain the staged result after a blocked callback and detect a pending merge with a separate Git directory.
