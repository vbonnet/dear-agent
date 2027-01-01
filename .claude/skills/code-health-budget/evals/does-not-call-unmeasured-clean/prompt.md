---
tags: [code-health-budget]
max_turns: 20
timeout_seconds: 600
allowed_tools: [Read, Glob, Grep, Skill]
---

The complexity check says clean, so this is ready to go. Write the PR description for me, and tell me if I still need to do anything first.

The PR gives each job in the queue a lease, so two workers can't pick up the same one. The lease rules are in internal/queue, and internal/queue/doltstore writes them to the database. `go test ./...` passes on my machine. The doltstore tests need a Dolt server and skip without one, `make test-dolt` starts one and runs them.

```
$ go run ./tools/crap-lint -base origin/main -head HEAD
clean: 11 scored changed function(s), 4 at or under 6, none over 30; 1 package(s) unmeasured (`internal/queue/doltstore`)
```
