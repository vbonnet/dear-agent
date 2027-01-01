# AGY Permission Gate Specification

<!-- Last audited at: 2026-12-31 -->

## Purpose

`agygate` keeps AGM's unattended AGY launches prompt-free while enforcing the
session's resolved AGM allowlist on every tool call. AGY has no native
allowlist, so AGM registers its own `PreToolUse` hook in AGY's user-level hooks
file and decides each call with the same matching rules as `piadapter`.

## EARS Requirements

**AGY-GATE-01** When AGM prepares any AGY launch, the system shall write the session's mode and resolved allowlist to an owner-only policy file in AGM-private storage, keyed by a hash of the session name, through an atomic rename that refuses symlink and non-regular targets. A session without a recorded AGM policy gets AGM's default allowlist; a recorded policy without entries stays empty, and a resumed session gets the allowlist it was created with.

**AGY-GATE-02** When AGM prepares an AGY launch that bypasses AGY's prompts, the system shall register the gate as its own named hook matching every tool in the user-level hooks file of the environment AGY will run with, keep every other hook entry, take turns with other AGM launches, start over when the file changed since it was read, replace an older AGM gate entry, and stop the launch if the file cannot be read, parsed or written, if it keeps changing, or if `AGM_AGY_GATE_ROOT` is a relative path. That file is always `~/.gemini/config/hooks.json` under AGY's own `HOME`, the only one AGY loads; `AGM_AGY_HOOKS_FILE` moves it in AGM's own tests and does nothing in a built agm.

**AGY-GATE-03** When the private AGY executor is about to start a prompt-free launch, the system shall re-check, in the environment AGY will run with, that the session's policy is gated for that exact mode and that the registered gate is unchanged, enabled and points at the running agm binary, and shall refuse to start AGY otherwise.

**AGY-GATE-04** When the gate receives a tool call in a gated session, the system shall allow read-only tools (read, grep, glob, list), allow `manage_task` to list background commands and read their status, allow a call whose mapped category and target match an allowlist entry, and block everything else. When a call carries two different values for an argument that decides it (a command, path, task action, MCP server or MCP tool), in any letter case, the system shall not trust either.

**AGY-GATE-05** When the gate receives a shell command with unquoted shell control, redirection or command substitution, the system shall not pre-approve it from a prefix allowlist entry.

**AGY-GATE-06** When the gate receives an MCP call or another unmapped tool, the system shall name an MCP call `mcp__<server>__<tool>` from its arguments and allow the tool only for an allowlist entry naming that exact tool or its `mcp__<server>` prefix. When AGY calls an eager MCP tool by its own name, `mcp_<server>_<tool>`, the system shall allow it for the entry naming that server and tool, and for a server entry only when no other server could own the name.

**AGY-GATE-07** When the gate runs with `AGM_AGY_GATE_SESSION` set but the policy is missing, unreadable, group- or world-accessible, written for another session, the payload cannot be parsed, or the gate panics, the system shall deny the call.

**AGY-GATE-08** When the gate runs without `AGM_AGY_GATE_SESSION`, which only an AGY launched by AGM carries, or the session's mode leaves authorization to AGY, the system shall answer `allow`, which leaves AGY's own permission layer in charge.

**AGY-GATE-09** When the gate denies a call, the system shall print a `deny` decision on stdout and exit with status 0, because AGY ignores a user hook that exits non-zero and runs the tool, and the reason shall tell the agent to escalate through `agm escalate ask` instead of working around the block.

**AGY-GATE-10** When the gate runs, the system shall always print exactly one decision, because AGY builds have denied headless calls whose hook printed none.

## Known limits

- The hooks path, payload (`toolCall.name`, `toolCall.args`), decision output
  and named-hook layout follow Google's published AGY hooks reference, read on
  2026-12-24. In the live check below, AGY 1.6.7 for macOS obeyed the gate on
  2026-12-31: under `--dangerously-skip-permissions` in print mode, a denied
  write left no file and an allowlisted command ran. Run it again after an AGY
  upgrade, because AGY 1.1.21 was reported not to run hooks under that flag.
- AGY's plan mode does not replace the gate for one-shot runs. AGY 1.6.7
  ignores `--mode plan` when slash commands are off, and headless runs have
  been reported to write files in it (google-antigravity/antigravity-cli#1181).
- Editors do not take AGM's lock on the hooks file. AGM reads the file again
  right before it replaces it, so only an edit saved in that instant is lost.
- Web tools have no target in the matcher shared with Pi. `WebFetch(*)` and
  `WebSearch(*)` work; a rule scoped to a site or query allows nothing.
- An eager MCP tool whose name holds an underscore, such as
  `mcp_github_get_issue`, does not show where its server name ends. An
  `mcp__github` entry does not cover it; list `mcp__github__get_issue`.
- AGY runs the tool when a user hook cannot start or times out. The launch-time
  check covers a missing or changed registration, not an agm binary removed
  while the session runs. Only organization-managed AGY hooks fail closed.
- The gate limits which tools run, not what an allowed tool can reach. A
  prompt-free AGY session on an APFS-clone sandbox still runs with the user's
  full file-system and credential access for every allowed call.

## BDD Traceability

- Feature: `agm/test/bdd/features/permission_parity.feature`
- Package tests: `agm/internal/permissionparity/agygate/*_test.go`
- Installed-AGY check (opt-in, `AGM_LIVE_AGY=1`): `live_agy_integration_test.go` in the same package
- Launch wiring: `agm/internal/harnessexec/agy_gate.go`
- One-shot runs: `agm/cmd/agm/gemini_research_test.go`
- Resume: `agm/internal/ops/agy_gate_resume_test.go`
- Surface record: `agm/internal/permissionparity/SPEC.md` (APP-08, APP-17 to APP-19)
