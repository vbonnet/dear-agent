---
schema: ai.md/v1
type: guide
status: active
created: 2026-07-01
tokens: 850
title: DEAR Retro Everything
description: Every session and task that a person reads ends with a short DEAR retro in its last message, and every systemic defect and every seam gets a full one — Definitions, Enforcement, Audit, Retro — written to the knowledge base. A fix without a retro recurs.
tags: [policy, process, retrospective, dear]
---

# DEAR Retro Everything

A full DEAR retro (process level) has four parts and no Execute step:

- **Definitions**: what should be true, and what broke. Say how many steps
  failed, and add a "Worked around:" line for what was got past without a fix,
  even when the work succeeded.
- **Enforcement**: the check that now holds it (CI, a linter, a guardrail, a
  permission), or "none yet".
- **Audit**: what was fixed, and how the outcome was checked. Add a "How we'll
  know it worked:" line that names the sign that should disappear, so that a
  later pass can look for it.
- **Retro**: the prevention.

(Distinct from the code-level Define/Enforce/Audit/Resolve hooks; see the DEAR
disambiguation in the ADRs.)

## NEVER

- Fix a systemic defect and move on without a retrospective.
- Treat a recurring failure as a one-off ("just re-run it").
- Write the retro into a single agent's private memory instead of the shared
  knowledge base.
- File a "cleanup later" bead as a substitute for paring an over-fit the
  incident touched — pare it in the retro. The later never comes.

## ALWAYS

- End the last message of every session and task that a person reads with a
  short retro: the result first, then one retro for all the work since the last
  one, and a single line when nothing went wrong. Leave it out of an answer that
  a program reads or posts, such as a review.
- The `stop-retrospect` hook asks for that short retro and takes the number of
  failed steps from the session's record. Where no hook asks, use the same form:
  `retroRequest` in
  [its source](../../engram/hooks/cmd/stop-retrospect/main.go), with only the
  lines that have something to say. Say there that the steps weren't counted.
- If work that was called done turns out not to be, the next retro says so.
- After any seam, systemic defect, or "how did this ship?" moment, write a full
  DEAR retro to the knowledge base (`~/src/engram-research`, via a worktree).
- Name the root cause and a concrete prevention (a test, a gate, a constant, a
  policy), then file follow-up beads for each prevention. Check for an existing
  bead on the same prevention first — +1/comment it instead of filing a
  duplicate, so repeat incidents show up as a frequency signal (and can bump
  its priority) rather than as scattered, uncounted duplicates.
- **Pare, don't defer.** If the incident touched an over-fit or idle
  scaffolding, assign it one of the six verdicts (Keep / One home / Load later /
  Turn into a check / Probation / Retire) IN the retro — see
  [harness-hygiene](harness-hygiene.ai.md). Prefer "Turn into a check" so the
  prevention is deterministic, not prose.
- Keep it short and specific — the prevention is the point, not the narrative.

## REMINDER

The retro is where prevention lives. A fix closes one instance; the retro closes
the class. Skipping it guarantees the same failure returns on another agent's watch.
