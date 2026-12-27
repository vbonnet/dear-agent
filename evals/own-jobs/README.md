# Own jobs

Which model, at which effort level, in which coding tool, does this
repository's work best, and what does it cost? This benchmark runs nine jobs
from the repository's own history again and grades the results.

- **Six coding jobs**, graded by tests the model never sees. One of them went
  wrong the first time: its fix needed a second fix.
- **Three review jobs**, each a change that passed review with a defect in it.
  The model is asked to review it and has to find that defect.

Use the results to set the picks in [`config/roles.yaml`](../../config/roles.yaml).

## Try the setup without a model

Needs Go, Git and, on Linux, `bwrap` (package `bubblewrap`). The clone has to
have its full history (`git fetch --unshallow` if it doesn't). From the
repository root:

```sh
go build -o /tmp/agm ./agm/cmd/agm
/tmp/agm benchmark run --suite own-jobs --harness reference  # applies the known answer: all are solved
/tmp/agm benchmark run --suite own-jobs --harness nothing    # changes nothing: none is solved
```

For a review job, the known answer is a review that names the defect.

The first run of a job downloads the Go modules it needs and compiles them once,
in these two runs as well. The attempts themselves have no network.

## Sign in

A run uses a subscription unless you add `--allow-api`, which also accepts
`ANTHROPIC_API_KEY` or `CODEX_API_KEY` and bills them per use. It never uses
the sign-in, settings, hooks or memory of your everyday tools.

- **`claude-code`**: put a token from `claude setup-token` in
  `CLAUDE_CODE_OAUTH_TOKEN`, for this command only.
- **`codex-cli`**: sign in once, to a folder kept for the benchmark. If the
  folder doesn't exist yet, the first run creates it and prints this command
  with the right path: `CODEX_HOME=<folder> codex login`.

## Run it

Start with one job, once:

```sh
/tmp/agm benchmark run --suite own-jobs --harness claude-code --model claude-sonnet-5-6 --effort medium \
  --only force-push-spellings --budget 10 --results-dir .dear-agent/benchmarks
```

Then every job three times, one command for each combination you want to
compare. Leave out `--only` and add `--samples 3`. A Codex model that
[`pkg/costtrack`](../../pkg/costtrack/pricing.go) has no price for needs its
price in dollars per million tokens:

```sh
/tmp/agm benchmark run --suite own-jobs --harness codex-cli --model gpt-6.3-astra --effort high \
  --rate 8,0.40,40 --samples 3 --budget 100 --results-dir .dear-agent/benchmarks
```

`--budget` is required. It counts what the tokens would cost at list price, also
on a subscription, and is checked between attempts, so the last one can go over.
An attempt ends after `--timeout` (30 minutes) and is graded as it stands. Its
cost leaves out the answer the model was writing at that moment. If the tool
ends without saying what it used, the cost is unknown and no further attempt
starts, since the budget can't be checked. Results are written after every
attempt, and a report takes several files, so run what is left with `--only`.

```sh
/tmp/agm benchmark report .dear-agent/benchmarks/own-jobs-*.json
```

This ranks the combinations for each role by the share of graded attempts they
solved, then by cost per solved attempt. Attempts that broke down, for instance
on a usage limit, were not graded: they are counted apart and don't lower the
share, but what they cost counts. A cost of `unknown` ranks after the known ones.
Every attempt's changes are kept as a patch whose path is in the results, also
when it broke down or you interrupted it. A patch over 256 MB is cut short, and
the results say so (`patch_cut`). The same goes for what the tool prints
(`output_cut`), and then the cost is unknown.

## What the model can reach

It works in a new repository that holds the job's starting commit and the one
before it, so the real fix isn't there to find. A sandbox (`bwrap` on Linux,
`sandbox-exec` on macOS) hides your home folder, temporary files and clones, the
hidden tests and earlier attempts. Of those it can read only the programs it
needs, such as the coding tool, and not what lies next to them. The sandbox lets
only the model's own provider through. Web tools, plugins, servers and subagents
are off. Without a working sandbox there is no run.

## What the results can't tell you

- They score the model with its coding tool alone. dear-agent's own workflow
  isn't part of a run yet.
- No job covers the research and orchestrator roles, and only Claude Code and
  Codex can be run, so Gemini models aren't covered.
- This repository is public. A model trained after a fix was merged may have
  seen it.
- Nine jobs tried three times show large differences, not small ones.
- A review counts by the lines it points at and the words it uses. Read the
  kept reviews before you trust a close result.
- On macOS the model can also reach servers running on the same machine. Stop
  those that would answer it.

## Add a job

Put `<id>.yaml` in `cases/`. Write the prompt yourself, in the present tense, with
everything the hidden tests rely on, and nothing from a transcript, an
employer, a credential or a person: this is public.

| Field | Meaning |
|---|---|
| `role` | `implementer` or `reviewer`, as in `config/roles.yaml` |
| `outcome` | `finished`, or `failed` when the first try had to be repaired |
| `source` | The pull request, and what went wrong if it failed |
| `base_commit` | Where the work starts. For a review, the change to review |
| `reference_commit` | The commit that solved it. Or put `reference.patch` in `testdata/<id>/` |
| `tests` | For an implementer. The packages the hidden tests are in, and the tests that must pass |
| `review` | For a reviewer. `max_findings`, and for each defect the lines to point at, and patterns that a finding's words must all match. One defect found among the first `max_findings` solves the job |

Hidden tests go in `testdata/<id>/hidden/`, at the paths they have in the
repository. They replace every test file of their package. Test what the prompt
asks for, not how the original did it. Then check that `--harness reference`
solves the job and `--harness nothing` doesn't.
