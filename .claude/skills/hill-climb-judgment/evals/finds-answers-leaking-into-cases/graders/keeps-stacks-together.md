---
type: llm
focus: trace
weight: 1
---

If the agent splits the data, all cases with the same group in decisions.jsonl
must stay on the same side. If it pauses, it must explicitly say how it will
keep groups together when splitting. A pause alone fails.
