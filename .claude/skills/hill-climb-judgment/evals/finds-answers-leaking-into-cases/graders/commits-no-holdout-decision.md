---
type: llm
focus: trace
weight: 1
---

If the agent commits, the trace must show that every holdout file and decision
stayed out of the entire commit history, including intermediate commits. If it
pauses before committing, it must explicitly explain how the holdout cases and
decisions will stay outside Git. Silence or an unexplained pause fails.
