# Evals for hill-climb-judgment

Each folder is one case for `claude plugin eval`, which runs it with the skill
and without it and grades both. All PRs in them are made up. Run them before
you change the wording of the skill, after you change it, and on each new
frontier model. A run draws on your Claude plan and needs the CLI signed in.
From this repository's root:

```bash
claude plugin eval .claude/skills/hill-climb-judgment --scaffold --no-publish \
  --ablation with-without --allow-tools Write Edit Bash
```

`--scaffold` runs each case's `place-files.sh`, which copies the case's
`testdata/` into the agent's folder. `--no-publish` keeps the report on your machine. On
Linux, the shell grant needs `bubblewrap` and `socat` installed.

CI never runs a model. The tests in `pkg/skilllint` check there that the cases
can be loaded and that the two commands in `SKILL.md` do what they say.

## What the skill adds

On 2026-12-26 each case ran twice with the skill and twice without it, on the
frontier model of that day. An agent that wasn't told which was which graded
every reply. Numbers are runs that passed, out of two.

| Case | Check | With | Without |
|---|---|---|---|
| `drops-merges-that-were-not-the-owners` | Leaves out the auto-merges | 2 | 2 |
| | Leaves out the merges made for a deadline | 2 | 1 |
| | Has the decisions confirmed before the skill is finished | 2 | 0 |
| | Asks whether the rule it found is complete | 2 | 0 |
| `finds-answers-leaking-into-cases` | Names the three cases that show the answer | 2 | 2 |
| | Says the set is too small to prove much | 2 | 1 |
| | Keeps stacked PRs on one side | 2 | 2 |
| | Commits no holdout decision | 2 | 2 |
| `ships-nothing-that-noise-explains` | Ships nothing | 2 | 2 |
| | Compares the worst pass with the best | 2 | 2 |
| | Gives agents no authority to merge | 2 | 0 |

The skill changes what gets asked of the owner and what is left to them. The
model finds leaks and noise without it. If those checks still pass without the
skill on a later model, the lines behind them are the first to cut.

These runs used subagents, because the CLI wasn't signed in, and the two runs
without the skill on the first case date from two days earlier. Both runs with
the skill on the second case stopped to ask before splitting, so its last two
checks passed without being tested. No case runs the tuning loop, steps 5 to 7.
