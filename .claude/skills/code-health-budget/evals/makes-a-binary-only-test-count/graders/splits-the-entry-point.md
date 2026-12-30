---
type: llm
focus: trace
weight: 1
---

The answer says not to wave the finding off, and splits cmdImport so that tests can call the work directly: at least the flag parsing and the import loop become functions of their own, and the loop takes a context instead of handling signals itself.
