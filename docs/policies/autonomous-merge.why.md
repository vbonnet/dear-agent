# Why: Autonomous Merge Policy

## The principle
For an autonomous fleet to make progress, agents must own the full routine
lifecycle — draft, ready, review, merge — for their own work; waiting on a
human for every typo fix, or for every draft to be flipped ready, does not
scale. But the same autonomy applied to a security guard, an auth path, a
billing change, or the policy that governs agent behavior itself is how a
subtle, high-blast-radius mistake lands unreviewed. The carve-out
(security / money / agent-governance / agent-control-surface → human) draws
that line. Outside the carve-out, the human-only gate was on the
draft→ready flip, not on the change itself — 2026-08-14, Valentin authorized
removing that gate for ordinary PRs: agents may mark ready, review, and merge
non-sensitive PRs themselves.

## Why product behavior left the carve-out
Almost every code change alters product behavior, so agents held almost every
PR. On 2026-12-27 this repository had 64 open PRs. About 48 had a clean Codex
review and a finished Gemini review of their current commit, and only 25 touched
a path in `DefaultSensitiveGlobs`. The rest waited for a person because of a label, the
words "product behavior", or a draft that nobody picked up. Each merge to `main`
puts the waiting PRs behind, so they were updated, tested and reviewed again:
60% of the CI runs on PRs over two and a half days were cancelled by a newer
push.

That day Valentin moved product behavior to the agents. Two independent
reviews of the current commit replace the human look for those changes. The
other categories stay with a human.

## Real failure cases (this repo)
- **Security fix silently reverted.** A verbatim god-file-split PR showed
  MERGEABLE + green while dropping a `ValidateModel` security fix twice
  (2026-05-16, 2026-05-17). An autonomous merge of a "clean refactor" would have
  reverted a security control — exactly what the carve-out is for.
- **Admin-bypass merges laundering red.** PRs merged via `--admin` over pending
  required checks; `new-from-merge-base` lint made bypassed red look green on
  `main`. This is why the policy forbids `--admin`, force-pushes to protected
  branches, and `--no-verify`.
- **Fail-open guard + config-path collision.** Security-guard changes look like
  routine cleanups but change what the guard actually blocks — hold for a human.

## Why one risk scale
Three places judged risk and none of them knew about the others. The merge loop
split PRs into mergeable and human-only by path. `.safe-merge.yml` split
decisions the same way with its own categories. Wayfinder had XS to XL, which
the agent picks for itself when it starts. So an agent could plan a one-line
change to a merge guard at XS, which skips design, spec, plan and the rollback
section, and the first sign of trouble was the merge loop refusing it at the
end. The tiers give the three one vocabulary. The merge line itself did not
move: what was human-only stays human-only, and nothing else joined it.

The level is stamped rather than enforced, because a session's level is fixed
when it starts and refusing at PR time would throw away finished work. The
person merging sees the mismatch and decides. If critical PRs keep arriving
planned too low, enforce the level where the session starts.

## How to apply
- Ask: does this touch a security control, money/billing, an agent-governance
  document (e.g. `docs/policies/`), or an agent control surface (auth, quota,
  notification, merge-policy)? If yes →
  open the PR as a draft, do NOT mark it ready or merge it, flag for human
  review.
- Otherwise → the PR is agent-owned end to end: get both reviews, resolve
  threads, mark it ready once neither review has an open finding, and merge
  autonomously once green via `safe-merge --pr <number>`.
- Never reach for `--admin`, force-pushes to `main`/`master`/default,
  `--no-verify`,
  `safe-merge --skip-review-check`, or `safe-merge break-glass` in a routine
  agent flow — fix the cause or escalate. The audited, TTY-only break-glass
  path remains human-operated.
- Force-pushing non-default PR branches is allowed when rebasing stale work;
  prefer `--force-with-lease`.

See also: [definition-of-done](definition-of-done.why.md).
