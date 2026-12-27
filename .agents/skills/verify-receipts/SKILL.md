---
name: verify-receipts
description: Check a completion claim before closing work or accepting a handoff. Trace the exact revision through CI, merge, deployment and runtime, and distinguish missing activity from a planned wait.
---

# Verify receipts

## Workflow

1. Identify the claim, revision, expected event, source of evidence and due
   time. Use the scope of the claim. A passing test can prove a regression
   fixed locally. [Delivery](../../../docs/policies/definition-of-done.ai.md)
   requires merge, deployment where applicable and verification on the real
   surface. Keep the work open while any required layer lacks proof.
2. Read the PR and check runs for the precise head. For a non-merging PR,
   start with `pr-blockers "$number" --repo "$repo"`. Read back the PR with
   `gh pr view "$number" --repo "$repo" --json state,mergedAt,mergeCommit,headRefOid,baseRefName,statusCheckRollup`.
   Confirm that the relevant jobs actually executed on that revision.
   Skips, missing runs and checks on another head do not establish a pass.
3. Verify the base ref against the provider. In a worktree with up-to-date
   refs and complete history, run
   `git -C "$worktree" merge-base --is-ancestor "$sha" "$target"`.
   Zero means reachable, one means absent, other statuses mean the check
   failed. After a squash or rebase, check the resulting commit and review
   the resulting content. A branch head can legitimately have a different ID.
4. Compare the deployment revision with the resulting commit and verify the
   promised behavior where it runs. Re-read the task state. A write result
   alone cannot establish that a consumer received anything.
5. For an expected event, check the dispatch, acknowledgement or task result
   for that specific session and time window. For supervisors use
   `agm supervisor status` and the relevant heartbeat or delivery log.
   Equal creation and update timestamps say nothing about task activity.
   A scheduled hold has no overdue event until its agreed deadline passes.
   With incomplete logs, record the evidence gap separately from a missed event.

## Verification

Report the verified layers, the exact failing or unknown layer and the next
check. Preserve human holds. Do not close a delivery task on intermediate
proof. Track a confirmed recurring failure through
[the improvement workflow](../propose-process-improvement/SKILL.md).
A verified, healthy result needs no new task.
