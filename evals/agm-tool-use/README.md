# AGM tool-use eval

Checks whether a model uses the AGM MCP tools correctly when all it has to go
on is their names, descriptions and argument schemas. Use it when you change
any of those. The server's other tests check that a tool's schema is what we
meant; this one checks that a model understands it.

Each case puts a model in a situation taken from a documented AGM mistake and
grades the calls it makes. The model sees the tools exactly as
`registerMCPTools` compiles them, so the eval cannot drift from the server.
Every answer comes from the case file: no AGM session, store or tmux server is
touched.

## Run it

A run asks a real model through the `claude` CLI and draws on your Claude plan.
It needs the CLI signed in. So that no run is billed per use, it drops
`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and `ANTHROPIC_BASE_URL`, and stops
before the first run unless `claude auth status` reports a plan's sign-in, not
a key helper, Bedrock, Vertex or Foundry. From the repository root:

```bash
go test ./agm/cmd/agm-mcp-server -run '^TestToolEval$' -v -count=1 -timeout 2h -tooleval
```

That makes one model run per case and sample: the number of files in `cases/`
times three. Before it starts, it prints how many runs it will make and where
the results go.

| Flag | Meaning |
|---|---|
| `-tooleval.model` | Model name for the CLI (default `sonnet`) |
| `-tooleval.samples` | Runs per case (default 3) |
| `-tooleval.case` | Comma-separated case ids; default is all |
| `-tooleval.max-runs` | Refuses to start more runs than this |
| `-tooleval.timeout` | Time limit for one run |
| `-tooleval.out` | Results file; default is a new file in your cache directory |
| `-tooleval.baseline` | Earlier results file to compare with, from the same model |

Check the setup with one case and one sample first. The eval never runs in CI:
without `-tooleval` it is skipped, and with `CI` set it refuses. CI does run the
case checks, the grader and the whole path against a scripted model.

Your own `~/.claude/CLAUDE.md` may still reach the model, so compare results
from the same machine.

## Read the results

The results file has one JSON line per run: the calls, the reasons it failed,
the model's answer, and `tool_text`, a fingerprint of the tool definitions.

- A case **fails** when half or more of its graded runs fail.
- A run that broke down, for example because the CLI was signed out, is an
  `error` and is not graded. A case with nothing left to grade has the verdict
  `error`.

## Change a tool description

1. Run the case on the current text and keep the results file. If it passes,
   the wording is not the problem.
2. Change the description.
3. Run the same case with `-tooleval.baseline` pointing at that file.
4. Run every case once more, to see that the controls still pass.
5. Update the case's `verified` text with what the two runs showed.

## Add a case

Copy a file in `cases/`; its name is its `id`. Use invented names and paths,
never data from a real session.

- `kind`: `mistake`, or `control` for ordinary work that a wording fix must not
  discourage.
- `source`: the bead, pull request or document that records the mistake.
- `verified`: whether a model run has shown the case failing.
- `results`: canned answers. The first whose `tool` and `when` match is used.
  `{{ago 5m}}` becomes a timestamp five minutes before the call.
- `checks`: `require` and `forbid` list calls by tool and argument value. Paths
  are dotted (`filters.status`), and `null` stands for an argument left out. Set
  `in_order` when the required calls must come in that order.
- `examples`: one correct and one mistaken run. The tests fail unless the checks
  tell them apart.

The tests also fail when a case names a tool, argument or result field that the
server no longer has.

## How this relates to `evals/cases`

[`pkg/evalcase`](../../pkg/evalcase) turns a failed production trace into a
record of what went wrong. That record has no canned answers and no pass
condition, so nothing can be run against it. When one shows an AGM tool being
misused, write a case here and name the trace in `source`.
