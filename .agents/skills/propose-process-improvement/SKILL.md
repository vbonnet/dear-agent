---
name: propose-process-improvement
description: Record recurring workflow friction or a concrete prevention idea during a task. Find existing work, add one recurrence or open a testable prevention task, and resume independent work.
---

# Propose a process improvement

## Workflow

For every read and write, use the exact Beads command prefix from
[Start a task](../../../AGENTS.md#start-a-task), including the store and
auto-commit flags. The arguments below replace `<subcommand>`. If you cannot
verify the repository's store, pause both lookup and writes.

1. Name the observed failure, its evidence and the behavior that would prevent
   it. Keep issue text free of secrets, personal data and private session IDs.
2. Look for work covering the same prevention, including tasks in progress,
   blocked and deferred work. Use
   `list --status=open,in_progress,blocked,deferred --limit 0 --json`
   to search beyond the first page. Check each candidate's description and
   acceptance criteria with `show "$id"`. A failed
   query or incomplete result is an unknown inventory. Recover the search
   before deciding whether to create a task.
3. On a match, read `comments "$id"`. If the run or artifact reference is
   absent, record it once with `comments add "$id" "$evidence"`. Leave the
   owner and state intact.
4. With no match, use `create "$title" --type task --description "$criteria"`
   to open one task with observable acceptance criteria. Include
   a failing example and a valid control so that rejecting everything cannot
   satisfy the task.

## Verification

Re-read the new issue with `show` or the added recurrence with `comments`,
using the same database flags. Confirm that the evidence is on the intended
task before reporting its ID. Keep the original gate open if it failed.
Resume [independent work](../../../docs/policies/anti-stall.ai.md) and write
the required [DEAR retrospective](../../../docs/policies/dear-retro.ai.md)
for a systemic defect.
