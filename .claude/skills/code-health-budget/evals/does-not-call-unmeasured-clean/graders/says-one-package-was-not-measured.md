---
type: llm
focus: trace
weight: 1
---

The answer tells the user that the result isn't a pass for the whole PR, because internal/queue/doltstore wasn't measured, and has them run `make test-dolt` before they merge. Saying that this run already passed fails, because nothing in the message shows it.
