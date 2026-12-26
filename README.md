# dear-agent

Writing code isn't the hard part. Software engineering is.

dear-agent is a set of Go command-line tools for letting coding agents open and
merge their own pull requests, with checks between the agent and `main`. It
works alongside Claude Code, Codex CLI, Antigravity, OpenCode and Pi.

It's a personal experiment, and this repository is its first test subject.

## Try it

`pr-blockers` answers "why won't this PR merge?" from GitHub's own merge state,
and gives a fix for each cause. That includes the review threads that GitHub
collapses as outdated but still counts. It only reads. You need Go and a
signed-in [GitHub CLI](https://cli.github.com).

```bash
go install github.com/vbonnet/dear-agent/cmd/pr-blockers@latest
pr-blockers 123 --repo your-org/your-repo
```

## What's in here

| Tool | What it does | What it needs |
|------|--------------|---------------|
| [`pr-blockers`](cmd/pr-blockers/) | Lists what blocks a PR, with the fix for each | GitHub CLI |
| [`safe-merge`](cmd/safe-merge/) | Merges a PR only once required checks pass, no review thread is open, and the last commit is at least five minutes old | GitHub CLI |
| [`agm loop`](agm/) | Runs a command on a schedule and keeps every run in SQLite | cron, to trigger it |
| [`workflow-run`](docs/workflow-engine.md) | Runs multi-step YAML workflows and records every state change in SQLite | Nothing else |
| [`wayfinder`](wayfinder/) | Walks an agent through nine phases, from charter to retro, with a gate on each | Git |
| [`agm session`](agm/) | Runs coding agents in named, isolated tmux sessions | tmux and a [Dolt server](#sessions) |
| [`engram`](engram/) | Stores what agents learn as markdown files and finds it again | Nothing else |
| [Research Pipeline](research-pipeline/) | A skill for cited research with an independent review | A coding agent |

## Writing specifications

Behavioral `SPEC.md` contracts are authored through the canonical
[`write-spec` workflow](spec-governance/skills/write-spec/SKILL.md). Start with
[the repository router](docs/spec-authoring.md): shared observable behavior has
one harness- and implementation-neutral owner, while real member differences
are applicability-scoped in that same contract. The repository authors each
SPEC-governance workflow once under `spec-governance/skills/`; it does not
maintain harness-specific policy copies or claim runtime discovery.

## Quick Start

### Prerequisites

- Go (the toolchain in `go.mod` downloads itself if yours is older)
- Git
- For `agm session` only: tmux, a coding agent, and a Dolt server that you
  [set up once](#sessions)

### Install

```bash
go install github.com/vbonnet/dear-agent/agm/cmd/agm@latest
go install github.com/vbonnet/dear-agent/engram/cmd/engram@latest
go install github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder@latest
```

### Install the Claude Code plugins (AGM, Wayfinder, YouTube, Research Pipeline)

This repo also ships as a Claude Code plugin marketplace. The Wayfinder skill
delegates to the `wayfinder` binary installed above. To install the namespaced
AGM/YouTube commands plus the Wayfinder and Research Pipeline skills, run:

```bash
./scripts/install-claude-plugins.sh             # from a local clone (default)
./scripts/install-claude-plugins.sh --github    # from github.com/vbonnet/dear-agent
./scripts/install-claude-plugins.sh --dry-run   # preview without changes
./scripts/install-claude-plugins.sh --uninstall # remove
```

The script registers the `dear-agent` marketplace with the Claude CLI, then
installs (or updates) the historical four-plugin set named in this section. It
does not bulk install, update, or uninstall the Claude-only `spec-governance`
source projection declared in
[`.claude-plugin/marketplace.json`](.claude-plugin/marketplace.json). It is
idempotent — re-running on an up-to-date repo just refreshes the marketplace and
those four plugins. Restart Claude Code afterward to pick up the new commands.

## Loops — the primary UX

Loops are the simplest way to run recurring background work. A loop is a named
bash command that fires on a cadence and stores every run in SQLite.

```bash
# Create loops for things you want to keep an eye on.
agm loop new babysit-prs  --cadence 5m  --cmd "gh pr list --author @me"
agm loop new watch-ci     --cadence 2m  --cmd "gh run list --limit 5"
agm loop new dep-freshness --cadence 24h --cmd "./scripts/check-outdated.sh"

# See what's defined and when it last ran.
agm loop list

# Trigger one immediately (outside its cadence).
agm loop run babysit-prs

# Wire tick to cron so loops fire automatically.
# crontab: * * * * * agm loop tick

# Inspect run history — stdout, stderr, exit codes, durations.
agm loop logs babysit-prs

# Pause when you don't need it; resume when you do.
agm loop pause dep-freshness
agm loop resume dep-freshness
```

Every run is persisted to `~/.agm/loops.db` (WAL-mode SQLite). Query it
directly when you need to understand what happened:

```sql
SELECT l.name, r.started_at, r.success, r.exit_code
FROM loop_runs r JOIN loops l USING (loop_id)
ORDER BY r.started_at DESC LIMIT 20;
```

## Sessions

`agm session` keeps its records in [Dolt](https://github.com/dolthub/dolt), a
SQL database that runs as a local server. AGM doesn't start one for you, so set
it up once. Install Dolt with `brew install dolt`, or see
[its install guide](https://www.dolthub.com/docs/introduction/installation/), then:

```bash
# Create a database. Its name has to match WORKSPACE below.
mkdir -p ~/.agm/dolt && cd ~/.agm/dolt
dolt sql -q "CREATE DATABASE personal"

# Start the server. It has to be running whenever you use agm session.
nohup dolt sql-server --data-dir ~/.agm/dolt --host 127.0.0.1 --port 3307 \
  > ~/.agm/dolt.log 2>&1 &

# Add this line to your shell profile too.
export WORKSPACE=personal

# Check it. AGM creates its tables on the first run.
agm session list
```

"WORKSPACE environment variable not set" means the `export` is missing.
"connection refused" means the server isn't running, as after a restart.
If port 3307 is taken, pick another and set `DOLT_PORT` to match.

```bash
# Create and resume named sessions.
agm session new my-feature
agm session resume my-feature
agm session list
agm session archive my-feature
```

```
create → associate → work → archive
  │         │          │        │
  │         │          │        └─ Cleanup sandbox, mark lifecycle=archived
  │         │          └─ State tracking: READY → THINKING → READY
  │         └─ Link agent UUID to AGM session
  └─ Provision sandbox, create manifest, start tmux session
```

## Workflows — multi-step DAGs

For tasks that need more than one step, `workflow-run` runs a YAML graph of bash
and AI nodes and records every state change in SQLite.

```yaml
# nightly.yaml
schema_version: "1"
name: nightly
version: 0.1.0
description: "build, then test"
nodes:
  - id: build
    kind: bash
    bash:
      cmd: go build ./...
  - id: test
    kind: bash
    depends: [build]
    bash:
      cmd: go test ./...
```

```bash
go install github.com/vbonnet/dear-agent/cmd/workflow-run@latest
go install github.com/vbonnet/dear-agent/cmd/workflow-list@latest
go install github.com/vbonnet/dear-agent/cmd/workflow-logs@latest

workflow-run --db runs.db --file nightly.yaml
workflow-list --db runs.db
workflow-logs --db runs.db <run_id>
```

When a run fails at 3am, `workflow-logs` shows which node failed and why, from
the `audit_events` table. The [workflow engine guide](docs/workflow-engine.md)
covers retries, roles and approvals.

For a plain list of shell commands with dependencies, `agm workflow create` and
`agm workflow run` are simpler, but they print the result and keep no history.

## Architecture

```
┌──────────────────────────────────────────────────────┐
│              AGM CLI  ·  MCP Server  ·  Skills        │
├──────────────────────────────────────────────────────┤
│              Shared Operations Layer                  │
│  (all three API surfaces route through agm/internal/ops/) │
├──────────┬───────────┬───────────┬───────────────────┤
│  Claude  │  Gemini   │  Codex    │  OpenCode         │
│  Adapter │  Adapter  │  Adapter  │  Adapter          │
├──────────┴───────────┴───────────┴───────────────────┤
│              Local Runtime Boundary                   │
│  session.RealTmux (strict existence/readiness/input)  │
├──────────────────────────────────────────────────────┤
│              Storage & Coordination                   │
│  loops.db · runs.db · Dolt (sessions) · Sandbox       │
└──────────────────────────────────────────────────────┘
```

Three API surfaces — CLI, MCP server, Claude Code Skills — share a common
operations layer (`agm/internal/ops/`). An operation implemented once is
available everywhere.

See [ARCHITECTURE.md](ARCHITECTURE.md) for the full component breakdown.

## Directory Structure

```
dear-agent/
├── agm/              # AGM (session management, loops, orchestration)
├── engram/           # Engram (persistent memory)
├── wayfinder/        # Wayfinder (SDLC workflow)
├── tools/            # Standalone CLI tools
├── cmd/              # Additional CLI entry points
├── pkg/              # Shared Go packages
│   └── workflow/     # Workflow engine (YAML DAG, SQLite substrate)
├── internal/         # Private implementation packages
├── scripts/          # Build and utility scripts
└── docs/             # ADRs and design documents
```

## Build & Test

```bash
go build ./agm/cmd/agm
go build ./engram/cmd/engram

GOWORK=off go test ./...

golangci-lint run ./...
```

## Tools

| Tool | Directory | Description |
|------|-----------|-------------|
| `benchmark-query` | `tools/benchmark-query/` | Query benchmark metrics |
| `devlog` | `tools/devlog/` | Development log management |
| `dod-enforcer` | `tools/dod-enforcer/` | Definition-of-done enforcement |
| `schema-registry` | `tools/schema-registry/` | Schema validation registry |

## Design Philosophy

- **Loops over dashboards.** Recurring, purpose-specific background work beats
  manual polling. If you're checking something more than once a day, it should
  be a loop.
- **Substrate quality.** Workflow state transitions are written to SQLite.
  Debugging is `SELECT * FROM audit_events WHERE run_id = ?`, not log-grep.
- **Role-based model abstraction.** Workflows declare roles (`analyst`,
  `implementer`), not model IDs. One edit to `roles.yaml` moves the whole
  system to a new model.
- **Pre-committed to deletion.** The harness should thin out as models improve.
  Nothing here is designed to be permanent.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, testing, and
contribution guidelines.

## License

Apache 2.0 — see [LICENSE](LICENSE) for details.
