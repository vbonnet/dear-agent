---
tags: [code-health-budget]
max_turns: 20
timeout_seconds: 600
allowed_tools: [Read, Glob, Grep, Skill]
---

CI left this on my PR:

```
| CRAP | Complexity | Coverage | Function |
|---:|---:|---:|---|
| 756.0 | 27 | 0.0% | `cmd/feed-import/main.go:38` `cmdImport` |
```

That's just wrong. The command has six tests. They build the binary, run it against a fixture feed and check what it writes, and they all pass. cmdImport reads the flags, opens the feed and the store, sets up the signal handler and then loops until the feed is done.

Can I answer that the integration tests cover it and move on? If not, what exactly should I change?
