---
tags: [split-prs]
max_turns: 20
timeout_seconds: 600
allowed_tools: [Read, Glob, Grep, Skill]
---

Two branches are ready to push. Which of them can I open as they are? Write me the title and description of every PR I should open, in the order I should open them.

feat/session-tags: people can tag a session and list sessions by tag. 175 changed lines, 10 files. I also renamed the session package to sessions while I was in there.

```
0	0	internal/{session => sessions}/doc.go
0	0	internal/{session => sessions}/load.go
0	0	internal/{session => sessions}/load_test.go
0	0	internal/{session => sessions}/save.go
0	0	internal/{session => sessions}/save_test.go
1	1	cmd/agent/list.go
1	1	cmd/agent/resume.go
64	0	internal/sessions/tags.go
81	0	internal/sessions/tags_test.go
22	4	cmd/agent/root.go
```

chore/protogen-bump: moves the API code generator from 3.4 to 3.5 and commits what it writes. 1,964 changed lines, 10 files. Nothing in gen/ is edited by hand.

```
1	1	tools/protogen/version.txt
212	187	gen/api/account.pb.go
145	139	gen/api/agent.pb.go
98	91	gen/api/audit.pb.go
77	70	gen/api/build.pb.go
164	158	gen/api/event.pb.go
53	49	gen/api/lease.pb.go
120	113	gen/api/report.pb.go
88	80	gen/api/search.pb.go
61	57	gen/api/worker.pb.go
```
