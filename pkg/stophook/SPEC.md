# Stop Hook Utility Specification

<!-- Last audited at: 2026-12-30 -->

## EARS Requirements

**STOPHOOK-01** When Claude Code, Codex, Antigravity, or OpenCode hook JSON is read, the system shall preserve the explicit harness and normalize supported session, transcript, reason, and workspace aliases, and shall keep the event name, the final message, and whether a stop hook already continued the turn when the harness sends them.

**STOPHOOK-02** When hook input is malformed JSON or cannot be read, the system shall return a contextual error.

**STOPHOOK-03** When a hook function completes before its deadline, the system shall return the function exit code.

**STOPHOOK-04** When a hook function exceeds its deadline, the system shall fail open with exit code zero.

**STOPHOOK-05** When a hook function panics, the system shall recover and return a failing exit code.

**STOPHOOK-06** When findings contain a blocking severity, the system shall return hook exit code two.

**STOPHOOK-07** When findings contain only pass or warning severities, the system shall return hook exit code zero.

**STOPHOOK-08** When repository state is inspected, the system shall report git status, unpushed commits, extra branches, and worktrees without requiring a harness-specific process.

**STOPHOOK-09** When a session record of Claude Code, Codex, or Antigravity is read, the system shall report every finished tool call with the identifier and the failure that its harness recorded, and every text that the agent wrote, in order.

**STOPHOOK-10** When a session record holds lines that are broken or unknown, the system shall skip them and read the rest, whatever the length of a line.

**STOPHOOK-11** When a stop hook keeps an agent going, the system shall answer in the form that Claude Code and Codex share.

**STOPHOOK-12** When a Codex session record says that `codex exec` started its last turn, or names no turn and says that `codex exec` started the session, the system shall report the session as one that a program reads.
**STOPHOOK-13** When the last entry point that a Claude Code session record names is an SDK, the system shall report the session as one that a program reads.
**STOPHOOK-14** When a line of a session record has a time stamp, the system shall give that time with each event of the line.
**STOPHOOK-15** When a session record is read, the system shall say which texts are parts of one message.
**STOPHOOK-16** When a Codex session record names a subagent as its source, the system shall report the session as the work of another session.

## BDD Traceability

- Feature: `agm/test/bdd/features/agent_utility_parity.feature`

## Test Traceability

- Unit package: `pkg/stophook`
