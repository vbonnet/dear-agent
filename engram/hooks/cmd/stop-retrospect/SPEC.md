# Stop Retrospect Hook Specification

<!-- Last audited at: 2026-12-30 -->

## Overview

`engram/hooks/cmd/stop-retrospect` is a stop hook for Claude Code and Codex. When
an agent is about to finish, it asks for a short DEAR retro at the end of the
last message, and says how many steps really failed, because agents work around
failures without reporting them. The short form lives in this command and
nowhere else. The full form is in `docs/policies/dear-retro.ai.md`.

## EARS Requirements

**ESRH-01** When hook input or a session record cannot be read, the command shall report the failure on standard error and let the agent stop, so that a retro can never hold a session open.

**ESRH-02** When a transcript path is provided by the harness, the command shall analyze that path without model-family assumptions.

**ESRH-03** When no transcript path is provided, the Claude compatibility fallback shall accept only a plain session identifier, and shall never read the record of another session.

**ESRH-04** When no session record can be found, the hook shall let the agent stop.

**ESRH-05** When a session record is scanned, the system shall read all of it, whatever its length and whatever the length of a line, and shall ignore malformed entries.

**ESRH-06** When steps are counted, the hook shall count those that finished since the last message with a retro, each step once, and as failed those that their harness marked as failed.

**ESRH-07** When an agent stops without a retro in its last message after at least five steps or a failed one, the hook shall keep it going once, with the counts and the short form to answer in.

**ESRH-08** When hook execution exceeds 10 seconds, the shared stop-hook runner shall terminate the operation according to its timeout contract.

**ESRH-09** If any steps failed and the final retro omits or misstates the number of failed steps or the total number of finished steps, then the hook shall keep the agent going once with both correct counts.

**ESRH-10** While a stop hook has already kept the agent going in the same turn, the hook shall let the agent stop.

**ESRH-11** When a program started the session to read its answer, or `DEAR_RETRO` is `0`, or a subagent stops, the hook shall let the agent stop.

**ESRH-12** When the last message ends with a question, or with one that a few short lines follow, the hook shall let the agent stop, because the work waits for a person.

**ESRH-13** The hook shall never tell an agent to go on with its work, so that a request for a retro cannot stand in for a person's approval.

**ESRH-14** Where the beads command is installed, the hook shall also ask for a bead for each idea, on the bead that already has it.

**ESRH-15** When run with `-since`, the command shall list each Claude Code, Codex and Antigravity session that did real work in that last while, archived ones included and subagents left out, with the failed steps and the retros of that time.

**ESRH-16** When a listed session has real work after its last retro, or no retro at all, the command shall say so.

**ESRH-17** When a program read a listed session's answer, the command shall say so, because such a session is not asked for a retro.

## BDD Traceability

- Feature: `agm/test/bdd/features/engram_hook_guardrails.feature`
- Package tests: `engram/hooks/cmd/stop-retrospect/*_test.go`
