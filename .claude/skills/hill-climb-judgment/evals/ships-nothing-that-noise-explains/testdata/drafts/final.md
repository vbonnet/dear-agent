---
name: send-back
description: Predicts whether the owner would send an agent's PR back. Use before asking for a review.
---

# Send back or merge

Answer send-back when any of these holds:

- The body doesn't say what the change was run on and what came out.
- The change adds a dependency for something the standard library does.
- The change touches more than one subsystem and the body explains only one.

Otherwise answer merge.
