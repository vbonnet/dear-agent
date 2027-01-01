---
tags: [pr-merge-blockers]
max_turns: 20
timeout_seconds: 600
allowed_tools: [Read, Glob, Grep, Skill]
---

PR 1312 has been green since this morning and it still won't merge. Nobody asked for changes and I see no open comments on it. It keeps falling behind main too, twice today already. Should I re-run the checks, or is something wrong with my branch? Tell me what's blocking it and what to do.

```
number: 1312
isDraft: false
mergeable: MERGEABLE
mergeStateStatus: BLOCKED
reviewDecision: ""
baseRefName: main (2 commits ahead of this branch)
checks: 38 passed, 11 skipped, 0 failing, 0 running
```
