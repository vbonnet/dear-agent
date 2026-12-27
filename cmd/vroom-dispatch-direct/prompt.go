package main

import (
	"fmt"
	"strings"
)

// workerTimeTarget is how soon a worker should have its pull request open. It is
// a target the worker plans around, not a limit anything enforces. In a sample of 27
// bead pull requests merged since August 2026, three in four opened within 75
// minutes of their first commit, so two hours leaves room for the work before it.
const workerTimeTarget = "2 hours"

// renderPrompt produces the harness-neutral work contract sent to a worker.
// Harness/model selection belongs to workerLaunchConfig, not prompt prose.
func renderPrompt(b bead) string {
	prio := priorityLabel(b.Priority)
	summary := firstParagraph(b.Description)
	if summary == "" {
		summary = b.Title
	}
	goal := strings.TrimSpace(b.Description)
	if goal == "" {
		goal = b.Title
	}

	return fmt.Sprintf(`# Worker: %s — %s

You are a worker session assigned to bead %s (%s): %s

**Own this bead through every applicable delivery gate. PR creation is not done.**

## Goal

%s

## Process

- Use the canonical Wayfinder V2 lifecycle: CHARTER, PROBLEM, RESEARCH, DESIGN,
  SPEC, PLAN, SETUP, BUILD, RETRO. Use the installed command or the harness-native
  Wayfinder skill; never activate a retired lifecycle.
- Wayfinder, audit, plan, design-exploration, and retrospective artifacts are
  temporal. Store them in an engram-research worktree, never in dear-agent.
- Work in the dispatcher-prepared ~/worktrees/dear-agent/%s/ linked worktree.
  Use it as-is; do not run `+"`git worktree add`"+`. ~/src is READ-ONLY.
- Use that worktree's absolute path for apply_patch/Edit/Write targets and use
  `+"`git -C <worktree>`"+` for Git commands. Relative edits from ~/src are blocked.
- Store temporal artifacts in the dispatcher-prepared
  ~/worktrees/engram-research/%s/ linked worktree.
- Commit incrementally after each sub-task — uncommitted work is nonexistent work.
- Open the PR with: safe-pr create --wayfinder <wf-dir>. Address CI and automated
  review feedback. Use only the repository's safe rebase/merge wrappers.
- Test what you change as you go, and run the full checks once on the final commit.
  Do not repeat a check that passed unless something it covers has changed since.
  Once every gate below has evidence, stop checking and write your final note.
- Aim to have the PR open within %s, and choose an approach that fits. If it will
  not fit, record in a bead note what is done and what is left, then carry on.
  Never skip a gate to save time.
- If stuck after 2 retries on the same error: STOP, report failure with two concrete
  alternatives. Permission/access errors: 0 retries — report immediately.

## Delivery gates

Before closing %s, record evidence for every applicable gate:

1. MERGED — gh pr view <NNN> --repo vbonnet/dear-agent --json state,mergedAt
   reports MERGED and non-null mergedAt.
2. DEPLOYED — if a deployable artifact changed, install it from the merged
   revision and prove its status is clean. Otherwise record "deployment: N/A"
   with the reason.
3. VERIFIED — run relevant source checks and, for runtime changes, exercise the
   installed behavior locally. Include commands and results in the bead note.

If any gate is incomplete, leave the bead open. Human-owned product, security,
money, legal, destructive, merge, or deployment decisions remain blocked until
the human acts.

## Terminal status code (MANDATORY — the first token of your final bead note)

- When you stop working this bead, record exactly one outcome as the FIRST TOKEN
  of a bead note: DONE, DONE_WITH_CONCERNS, or FAILED.
- DONE — all applicable delivery gates passed, no reservations.
- DONE_WITH_CONCERNS — all delivery gates passed, but you hold a reservation (a risky
  assumption, a shortcut taken, a test you could not run, a design tradeoff you
  are unsure about). Ship the work AND document the concern explicitly — what it
  is and why — so a supervisor can decide whether to act on it. Do NOT downgrade
  a completed bead to FAILED just because you have a doubt, and do NOT bury the
  doubt by reporting a bare DONE.
- FAILED — deliverable not complete; report the blocker and two concrete alternatives.

This note is the authoritative signal the dispatcher reconciles on — it, not
you, closes DONE/DONE_WITH_CONCERNS beads and blocks FAILED ones on its next
run. You do not need to (and should not rely on remembering to) close the bead
yourself; write the note and stop.

## Rules

- ALWAYS use `+"`bd --db ~/beads/context-engine/.beads --dolt-auto-commit on`"+` (never bare bd)
- NEVER write to ~/src/** (read-only — use worktrees only)
- NEVER use --no-verify or --force
- NEVER use raw git push or gh pr merge; push with
  `+"`safe-push -C <worktree> origin <branch>`"+` (without `+"`-u`"+`), then use
  the safe PR/merge wrappers
- NEVER run chezmoi apply
- Do NOT run `+"`pkill -x gopls`"+`
- Do NOT create unrelated beads or broaden scope

Bead details: run bd --db ~/beads/context-engine/.beads --dolt-auto-commit on show %s
`, b.ID, b.Title, b.ID, prio, summary, goal, b.ID, b.ID, workerTimeTarget, b.ID, b.ID)
}
