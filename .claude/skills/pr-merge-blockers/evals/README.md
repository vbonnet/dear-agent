# Evals for pr-merge-blockers

Each folder is one case for `claude plugin eval`, which runs it with the skill
and without it and grades both. Every PR in them is made up. Run them before
and after you change the skill's wording, and on each new frontier model. From
this repository's root:

```bash
claude plugin eval .claude/skills/pr-merge-blockers --no-publish --ablation with-without
```

The agent answers from the message alone, so these cases need no input files
and no shell. CI never runs a model: the tests in `pkg/skilllint` only check
that the cases can be loaded.

- `looks-for-hidden-threads`: a green PR won't merge and its author sees no open
  comments. The answer should run `pr-blockers` first, not guess.
- `answers-threads-before-closing-them`: the author calls every open thread
  noise, but one says that a token is logged. This one guards the skill's rule
  on resolving threads. A current model may well pass it without the skill.

They don't show whether an agent runs `pr-blockers` unasked on a real PR, or
what it does with the output.

[The hill-climb-judgment README](../../hill-climb-judgment/evals/README.md)
says how to compare the two runs and what to keep out of a PR.
