---
name: wayfinder
description: Use when a change needs explicit discovery, design, requirements, planning, implementation evidence, and a retrospective across the nine-phase Wayfinder workflow.
allowed-tools:
  - Bash
  - Read
  - Write
  - Edit
  - Glob
  - Grep
---

# Wayfinder

Wayfinder is a thin interface to the `wayfinder session` CLI. The CLI and
`WAYFINDER-STATUS.md` own transition state; this skill owns only the working
method.

Use Wayfinder for multi-phase and high-risk work. If the repository requires
a session for every pull request, start one even for a one-line change.
For a small routine change, XS or S is usually enough. When sessions are
optional, you can verify a contained routine change directly.

## Start

1. Choose the project directory that will contain the status and phase
   artifacts.
2. Inspect the installed interface:

   ```sh
   wayfinder session --help
   wayfinder session start --help
   ```

3. Start the session:

   ```sh
   wayfinder -C <project-dir> session start <project-name> \
     --project-type <feature|research|infrastructure|refactor|bugfix> \
     --risk-level <XS|S|M|L|XL>
   ```

Pick the level by consequence first and size second. Changes reserved for
human approval require L or XL, even for one line. These two examples use the
dear-agent merge policy. Open both as drafts: `safe-pr` refuses a critical
change without `--draft`, and a routine one is reviewed before it is ready.

| Changed path | Tier | Example level | Marked ready by |
| --- | --- | --- | --- |
| `README.md` | routine | S | an agent, after two clean reviews |
| `internal/mergeloop/classify.go` | critical | L | a human |

If the same PR touches both files, use the critical tier. A reviewer must
still check for sensitive behavior when the path alone does not reveal it.

Use `--skip-roadmap` only when SETUP adds no useful task breakdown. Never
edit `WAYFINDER-STATUS.md` by hand.

## Work one phase at a time

The only phase sequence is:

`CHARTER → PROBLEM → RESEARCH → DESIGN → SPEC → PLAN → SETUP → BUILD → RETRO`

For each phase:

```sh
wayfinder -C <project-dir> session status
wayfinder -C <project-dir> session next-phase
wayfinder -C <project-dir> session start-phase <PHASE>
# Create or update <PHASE>-<descriptive-name>.md with truthful evidence.
wayfinder -C <project-dir> session complete-phase <PHASE> --outcome success
```

In a Git repository, `complete-phase` commits the canonical status, history,
and phase Markdown artifacts as one scoped commit. It preserves unrelated
staged and unstaged changes.

`complete-phase` prints and records which verification gates passed and which
were skipped (`Verified:` in the output, `Wayfinder-Verified:` in the commit).
A skipped gate does not block, but it is not evidence: if BUILD reports
`none`, or a skipped or not-passed build, tests, or review, say so in `BUILD-evidence.md`
instead of claiming verified work.

Do not bypass a failed gate. Read the error, repair the artifact or
implementation, rerun the relevant verification, and complete the phase again.
Use `--reason` only for the explicit hash-mismatch override described by
`complete-phase --help`.

## Phase intent

| Phase | Required outcome |
|---|---|
| CHARTER | Objective, scope, constraints, success conditions |
| PROBLEM | Evidence that the problem and affected users are understood |
| RESEARCH | Record the existing-solution search. Under `## Prior lessons`, fill in `Searched:` and `Found:` outside code fences. End the record with one plain `Decision:` line followed on that line by exactly one of reuse, adapt, build, redirect, or delay. |
| DESIGN | Current architecture, seams, invariants, and trade-offs in both `DESIGN-<name>.md` and `ARCHITECTURE.md` |
| SPEC | Observable requirements and acceptance criteria |
| PLAN | Ordered implementation and verification steps |
| SETUP | Ready workspace and task breakdown, unless explicitly skipped |
| BUILD | Real changes plus reproducible test, review, and delivery evidence; at risk L or XL, a `## Rollback` section with how to undo it and what triggers that; for a `bugfix` project, a `## Fail-first proof` section naming a test that fails without the fix (format in `PHASES.md`) |
| RETRO | Outcomes, deviations, lessons, and remaining work |

`RESEARCH-existing-solutions.md`, `ARCHITECTURE.md`,
`SPEC-solution-requirements.md`, `PLAN-design.md`, and `SETUP-plan.md` have
additional deterministic checks.
Use `wayfinder session complete-phase --help` and the returned errors as the
authoritative gate contract.

Before deciding in RESEARCH, look up what earlier sessions learned:
`wayfinder session lessons <root> <term>...` ranks the retrospectives under an
archive by how many of the terms they mention. Each additional term can add
matches. Use specific phrases. Record any unreadable entries as coverage gaps
and check the source before relying on an excerpt.

## Rewind and close

Once SPEC completes, its `SPEC-*.md` files are the bar BUILD is judged
against, and later phases refuse to complete if they change. When new
evidence invalidates earlier work, the bar included, rewind explicitly and
record why:

```sh
wayfinder -C <project-dir> session rewind-to <PHASE> --reason "<reason>"
```

In a Git repository, `rewind-to` commits its status, history, and retrospective
updates before returning, so the target phase can be started immediately.

End only after the requested outcome is implemented and its required delivery
state is verified:

```sh
wayfinder -C <project-dir> session end --status completed
```

If the requested outcome includes a PR, deployment, or runtime check, local
tests alone are not completion. Record the actual remaining blocker instead of
claiming success.

This workflow is harness-neutral. When skill activation is unavailable, use
the same CLI commands and artifacts directly.

## References

- Phase contract: `PHASES.md`
- Current architecture: `ARCHITECTURE.md`
- Observable requirements: `SPEC.md`
