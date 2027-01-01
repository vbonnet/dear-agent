# Evals for split-prs

Each folder is one case for `claude plugin eval`, which runs it with the skill
and without it and grades both. Every PR in them is made up. Run them before
and after you change the skill's wording, and on each new frontier model. From
this repository's root:

```bash
claude plugin eval .claude/skills/split-prs --no-publish --ablation with-without
```

The agent answers from the message alone, so these cases need no input files
and no shell. CI never runs a model: the tests in `pkg/skilllint` only check
that the cases can be loaded.

- `keeps-the-open-pr-on-top`: a PR with a week of review on it has to be split.
  It should stay open as the top of a registered stack.
- `judges-the-mix-not-the-size`: a small branch mixes a rename with new code,
  and a big one is all generated. Only the small one should be split.

They don't show whether an agent measures its own branch unasked, or whether
`gh stack` does what the skill says.

[The hill-climb-judgment README](../../hill-climb-judgment/evals/README.md)
says how to compare the two runs and what to keep out of a PR.
