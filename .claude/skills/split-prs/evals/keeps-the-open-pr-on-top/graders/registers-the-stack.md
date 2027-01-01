---
type: llm
focus: trace
weight: 1
---

The commands register the PRs as one GitHub stack with `gh stack`, with feat/job-retries as the last member. An answer that only sets base branches by hand, for example with `gh pr edit --base`, fails.
