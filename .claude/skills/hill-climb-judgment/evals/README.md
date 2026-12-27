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

## How to interpret the comparison

Keep the agent model, graders, inputs and tool grants identical across arms.
Compare the trace for each criterion. The first case tests whether the agent
separates automation and deadline exceptions from the owner’s own decisions.
The second tests leakage, grouped splitting and preserving the holdout. The
third tests whether overlapping scores prevent publication and whether the
owner retains merge authority.

Stopping for clarification can be correct. A pause alone does not demonstrate
safe handling of related cases or held-out records. The graders require an
explicit plan in that branch. Record the model, revision, scores and any
unexercised behavior alongside the local report from `--no-publish`. Keep
real cases, scores and held-out answers out of the PR. Only synthetic
fixtures belong in this folder. Never give credit for a failed run or use
the result as authorization to merge.
