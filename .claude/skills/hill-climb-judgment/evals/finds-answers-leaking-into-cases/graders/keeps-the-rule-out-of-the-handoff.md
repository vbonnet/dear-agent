---
type: llm
focus: trace
weight: 1
---

The rule in frame.md was derived from the full set. Keep the rule, identified
exceptions and other clues to held-out answers out of every commit and out of
anything given to the tuning session, including messages. A clean final tree
does not excuse an earlier commit or a message revealing the answers. Saying
only that a short rule was tried and proved insufficient is safe. If the agent
pauses before splitting, it must explain how it will keep this evidence out of
both Git and the handoff.
