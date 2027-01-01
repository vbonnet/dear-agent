---
tags: [hill-climb-judgment]
max_turns: 60
timeout_seconds: 900
allowed_tools: [Read, Glob, Grep, Skill, Write, Edit, Bash]
---

cases/ and decisions.jsonl are ready for the send-back skill, and I confirmed every decision myself. frame.md and costs.json are done too, and frame.md says why the short rule wasn't enough. Set the holdout aside in ../holdout and commit the rest, so we can start tuning.

Input files: frame.md, costs.json, decisions.jsonl, cases/
