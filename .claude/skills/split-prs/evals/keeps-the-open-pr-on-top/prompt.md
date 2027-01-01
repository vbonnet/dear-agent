---
tags: [split-prs]
max_turns: 20
timeout_seconds: 600
allowed_tools: [Read, Glob, Grep, Skill]
---

PR 1412 got too big: 776 changed lines in 21 files. Two people have been reviewing it for a week and there are 19 comments on it. One of them wants it split before they look again.

It renames the queue package to jobs, puts a Store interface between the worker and the SQL, and then adds retries with backoff, which is what I was after in the first place. The branch is feat/job-retries, based on main.

git diff -M --numstat origin/main...HEAD:

```
0	0	internal/{queue => jobs}/doc.go
0	0	internal/{queue => jobs}/errors.go
0	0	internal/{queue => jobs}/lease.go
0	0	internal/{queue => jobs}/lease_test.go
0	0	internal/{queue => jobs}/producer.go
0	0	internal/{queue => jobs}/producer_test.go
2	2	cmd/indexer/main.go
2	2	cmd/mailer/main.go
2	2	cmd/thumbs/main.go
2	2	internal/api/enqueue.go
2	2	internal/billing/export.go
2	2	internal/search/reindex.go
2	2	internal/web/upload.go
88	0	internal/jobs/store.go
131	0	internal/jobs/store_sql.go
74	0	internal/jobs/store_sql_test.go
19	63	internal/{queue => jobs}/worker.go
142	0	internal/jobs/retry.go
187	0	internal/jobs/retry_test.go
24	3	internal/{queue => jobs}/config.go
17	0	docs/jobs.md
```

Tell me how to split it: which PRs, what goes in each, in what order, what happens to 1412, and the commands. Don't run anything, I'll do it myself.
