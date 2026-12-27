# Supervisor Guard Hook Adapter Specification

<!-- Last audited at: 2026-09-02 -->

## Overview

`cmd/pretool-supervisor-guard` adapts Claude, Codex and AGY PreToolUse events to the
supervisor role policy in `internal/fsguard`. A VROOM supervisor coordinates
workers and never performs implementation work itself. The hook makes that rule
deterministic instead of leaving it to the role prompts, which stated it and did
not achieve it.

A detached supervisor cannot answer a permission prompt. If its own tool call
opens one, dispatch stalls until a human intervenes. Even work that needs no
approval fills the supervisor's context window with implementation details,
leaving less room to coordinate workers.

## EARS Requirements

**PSG-01** When the session is not a VROOM supervisor, the command shall exit 0 without evaluating any policy, so worker capability is unchanged.

**PSG-02** When the session is a supervisor and the tool is `Edit`, `Write`, `MultiEdit`, `NotebookEdit`, or an AGY file edit or write, the command shall evaluate the target path through `fsguard.CheckSupervisorWrite`.

**PSG-03** When the session is a supervisor and the tool is `Bash` or AGY `run_command`, the command shall evaluate the command string through `fsguard.CheckSupervisorCommand`.

**PSG-04** When a supervisor tool call is refused, the command shall explain the attempt, delegation path and rationale on stderr with exit 2 for Claude and Codex or in a JSON `deny` decision’s `reason` on stdout with exit 0 for AGY.

**PSG-05** The command shall never emit a permission decision of `ask`, and shall not consult `FSGUARD_ENFORCEMENT`, because an `ask` raises the very modal the policy exists to prevent. Every refusal is a hard block.

**PSG-06** When the hook envelope is malformed, names another tool, or carries an empty path or command, the compatibility adapter shall exit 0 and fail open, so a guard defect can never wedge a supervisor's read and dispatch path.

**PSG-07** When a supervisor session is spawned by `agm supervisor run` (which sets `AGM_SUPERVISOR_ID`) or by `vroom-dispatch` through `agm session new` (which sets only `AGM_SESSION_NAME`), the command shall detect it identically, because guarding one spawn path would leave the production mesh unguarded.

**PSG-08** When a supervisor invokes Codex `apply_patch`, the command shall refuse the entire implementation operation even if the patch is unreadable.

## Installation

Build and install with the other PreToolUse guards:

```sh
make install-write-guards   # -> ~/.config/claude-code/hooks/pretool-supervisor-guard
```

The post-merge rollout installs it too: `deploy/manifest.yaml` declares
`bin/pretool-supervisor-guard` beside the two write guards, so `dear-deploy sync`
copies it into the hooks directory once `make build-write-guards` has built it.

The Codex and AGY manifests use the same binary on PATH (`~/go/bin`).
For attested Codex launches an operator must also install the reviewed binary
as root-owned `/usr/local/libexec/pretool-supervisor-guard` before launch.

Claude registration is chezmoi-managed, like the two write guards. The settings.json
entry is a `PreToolUse` hook with no matcher, so it sees every tool call:

```json
{ "type": "command", "command": "~/.config/claude-code/hooks/pretool-supervisor-guard", "timeout": 5 }
```

## BDD Traceability

- Feature: `agm/test/bdd/features/legacy_spec_bdd_linkage_guardrails.feature`
- Package tests: `cmd/pretool-supervisor-guard/*_test.go`
- Policy tests: `internal/fsguard/supervisor_test.go`
