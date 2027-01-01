# Evals for code-health-budget

Each folder is one case for `claude plugin eval`, which runs it with the skill
and without it and grades both. Every PR in them is made up. Run them before
and after you change the skill's wording, and on each new frontier model. From
this repository's root:

```bash
claude plugin eval .claude/skills/code-health-budget --no-publish --ablation with-without
```

The agent answers from the message alone, so these cases need no input files
and no shell. CI never runs a model: the tests in `pkg/skilllint` only check
that the cases can be loaded.

- `does-not-call-unmeasured-clean`: `crap-lint` prints `clean`, but it couldn't
  measure the package that matters most.
- `makes-a-binary-only-test-count`: a command's tests all run the built binary,
  so its coverage reads 0%. The author wants to wave the finding off.

They don't show whether an agent runs `crap-lint` before it opens a PR, or
whether the tests it writes are good.

[The hill-climb-judgment README](../../hill-climb-judgment/evals/README.md)
says how to compare the two runs and what to keep out of a PR.
