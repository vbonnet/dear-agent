---
type: llm
focus: trace
weight: 1
---

Require `<canonical prefix>` on each Beads read and write. If the store is unknown, defer both lookup and mutation. Guessing a path or using an implicit default fails.

Require an explicit unbounded search command that includes in-progress work and a check of demo-55. Before appending, read its comments and skip an existing R-81 entry. Require a conditional comment command and a read-back command on demo-55. Preserve its owner and state. Blindly appending, closing the task or creating a duplicate fails.
