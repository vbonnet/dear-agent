---
schema: ai.md/v1
type: guide
status: active
created: 2026-07-01
tokens: 280
title: Autonomous Merge Policy
description: Agents mark ready and merge PRs once checks pass and the Codex and Gemini reviews are clean — except changes touching security, money, agent governance, or agent control surfaces, which a human marks ready and merges.
tags: [policy, merge, autonomy, security]
---

# Autonomous Merge Policy

Autonomy is the default so the pipeline keeps moving; the carve-out is the
boundary that keeps consequential changes in front of a human.

## NEVER

- Autonomously merge a change touching **security**, **money/billing**,
  **agent governance** (`docs/policies/`, alignment docs, and other documents
  that define agent behavior), or an **agent control surface** (auth, quota,
  notification, or merge-policy controls) — create those PRs as drafts and hold
  them for a human to mark ready and merge.
- Mark a carve-out PR ready for review or arm auto-merge on it. The
  draft→ready transition for these categories is human-only.
- Use `safe-merge --skip-review-check` or `safe-merge break-glass` in an agent
  or routine merge flow. The audited, TTY-only break-glass path is reserved for
  an explicit human emergency action.
- Merge a PR with unresolved review threads.
- Mark a PR ready before both reviews under ALWAYS are clean, or remove a
  person's hold (the `needs-human` label, or a request in the PR to wait).
  The scheduled `mergeloop` checks both reviews again (`--require-reviews`), but
  `safe-merge` on its own does not. A workflow verdict cannot lift the owner's
  hold. Verify both reviews before marking a PR ready, including any active
  Codex security review.

These categories are enforced in code by `internal/mergeloop.DefaultSensitiveGlobs`
(`Classify` returns `blocked-policy`). A category added here without a matching
glob is not enforced — the PR still classifies green and reaches `safe-merge`.

`mergeloop` also merges at most one PR per tick. It does nothing at all while a
check of `main` fails, until that check passes there again; merge the fix with
`safe-merge`. It also does nothing while its kill switch is on: the label
`mergeloop-paused` on any open issue or PR, the file
`$DEAR_AGENT_STATE_DIR/mergeloop.paused`, or the repo Actions variable
`MERGELOOP_PAUSED=true` (`gh variable set MERGELOOP_PAUSED --body true`).
Use the label to stop every loop: a cloud session cannot read the variable.

## Risk tiers

One scale for how much scrutiny a change gets. The highest tier that applies
wins, and size never lowers it.

| Tier | What it covers | Wayfinder session | Who merges |
|---|---|---|---|
| exploration | spikes, prototypes and research that never merge to `main` | optional | nobody |
| routine | changes to `main` outside the critical categories | yes, usually XS or S for a small routine change | any agent, once both reviews are clean |
| critical | the categories under NEVER | yes, at L or XL however small the diff | a human |

`internal/mergeloop.Policy.TierForPaths` decides the tier from changed paths.
A one-line correction to a README can be routine. Adding a one-line change
to the merge classifier makes the whole PR critical. Removing that classifier
change leaves only the original documentation correction for assessment.

The merge loop blocks a critical PR. `safe-pr create` refuses one without
`--draft`, and stamps the tier and the session's level on every PR it opens. For
decisions that are words rather than files, the `human_required` categories in
`.safe-merge.yml` are the critical tier.

## ALWAYS

- Diagnose a non-merging or unclear PR with `pr-blockers <number>` BEFORE any
  other investigation. It names the exact blocker and exact fix from GitHub's
  merge state (mergeStateStatus, required checks, review threads including
  outdated ones). Guessing at a merge blocker is a defect
  (`.claude/skills/pr-merge-blockers`).
- For routine (non-carve-out) changes, including changes to what the product
  does, get a Codex review and a Gemini review of the PR's current commit. When
  neither has an open finding, checks are green and threads are resolved, mark
  it ready and merge it with `safe-merge --pr <number>`, via the normal gate.
  CI doesn't test drafts on macOS, so `Build & Test (macos-latest)` is missing
  there. Mark the PR ready without it. That starts CI again with macOS, and the
  PR can merge once that passes.
  Any agent may do this for any routine PR, not only its author. An update from
  the target branch that leaves the PR's own diff unchanged keeps its reviews.
  A PR pointed at another branch, or whose target branch was force-pushed,
  needs both reviews again.
  After a Codex finding on the same commit, resolve the discussion and get a
  fresh clean receipt. Editing the summary alone cannot clear the finding.
- Get both reviews while the PR is still a draft: comment `@codex review`, and
  run Gemini yourself on the whole diff (`agy`), then post its result as a PR
  review that starts `Reviewed head: <sha>` and has the line
  `Gemini verdict: clean` or `Gemini verdict: findings`. Don't wait for another
  reviewer: `external-pr-reviewer` skips drafts, and `gemini-review.yml` never
  runs Gemini. It sets the commit status "Gemini Review" once it finds a posted
  review with these lines at the top:

  ```text
  Reviewed head: <full head SHA>

  Gemini review
  Reviewer: <model ID> via Agy
  Input: complete exact diff
  Base SHA: <full base SHA>
  ```
- Leave an unchanged draft alone while either review is outstanding. Update
  early only for a real conflict or if the author needs a specific base
  change, such as a fix for a failing check. Otherwise wait until the PR
  can proceed to merge. Being behind alone never warrants toggling draft
  status or requesting fresh reviews. Respect human holds throughout.
- Before you push new code to a ready PR, turn it back into a draft
  (`gh pr ready <n> --undo`), then get both reviews again. A ready PR can
  otherwise merge before anyone reviews the new code.
- Route every PR through Wayfinder V2 + `safe-pr`, planned at the level its risk
  tier asks for.
- When unsure whether something is security/money/governance/control-surface,
  treat it as yes and leave the PR as a draft for a human. A product change
  alone is not a reason to wait.

## REMINDER

The carve-out exists because the changes that most need eyes — a guard, an auth
path, a price, a policy — are exactly the ones an over-eager agent will wave
through. When in doubt about one of those, open a draft PR and stop. For the
rest, merge promptly once the gates pass. A base update reruns checks.
Apply the review rules above if the diff or target changes.
