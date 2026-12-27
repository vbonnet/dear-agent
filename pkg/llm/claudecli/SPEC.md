# Claude CLI Runner Specification

<!-- Last audited at: 2026-12-21 -->

## Overview

`pkg/llm/claudecli` runs one-shot, schema-constrained prompts through the
unmodified Claude Code CLI (`claude -p`), so callers can use the login Claude
Code already has (a Claude subscription, or `CLAUDE_CODE_OAUTH_TOKEN` from
`claude setup-token`) instead of an API key. Authentication stays inside the
CLI: the package never calls the Messages API and never reads or forwards
OAuth credentials. The flags and the environment allowlist that implement
these requirements are `Client.args`, `requiredFlags` and `allowedEnv` in
`claudecli.go`.

## EARS Requirements

**CLAUDECLI-01** When a request is run, the system shall keep the user's CLAUDE.md files, memory, hooks, skills, MCP servers, slash commands and user settings out of the CLI session, give the model no tools other than the structured answer, and leave no saved session behind.

**CLAUDECLI-02** When a request is run, the system shall keep the prompt and the system prompt out of the CLI's process arguments.

**CLAUDECLI-03** When a request is run, the system shall start the CLI in an empty working directory that does not remain after the request.

**CLAUDECLI-04** When the CLI is started, the system shall withhold the parent environment's API keys, provider and endpoint selections, request headers, model overrides and parent Claude Code session state, while passing the Claude Code login, proxy and certificate settings.

**CLAUDECLI-05** When a request has a missing or invalid JSON schema, the system shall reject it without starting the CLI.

**CLAUDECLI-06** When the CLI reports an error result, the system shall return a `ResultError` carrying the result text, API status, and exit code.

**CLAUDECLI-07** When the CLI succeeds without a non-null `structured_output`, the system shall return `ErrNoStructuredOutput`.

**CLAUDECLI-08** When the CLI exits non-zero without a parsable result, the system shall return a `ResultError` carrying the exit code and the tail of standard error.

**CLAUDECLI-09** When a call exceeds the configured timeout, the system shall interrupt the CLI and every process it started, kill any that remain after the grace period, and return `ErrTimeout`.

**CLAUDECLI-10** When the CLI reports a short-lived rate-limit or overload error, the system shall classify it as `ErrRateLimited` and retry it with doubling backoff up to the configured retry count.

**CLAUDECLI-11** When more requests than the concurrency limit are run on one client, the system shall run at most that many CLI processes at once.

**CLAUDECLI-12** While a request waits to retry, the system shall not count it toward the concurrency limit.

**CLAUDECLI-13** When the CLI reports a usage limit that resets later, the system shall return `ErrUsageLimit` without retrying.

**CLAUDECLI-14** When the CLI stops at the turn limit without an answer, the system shall return `ErrMaxTurns`.

**CLAUDECLI-15** When the CLI exits with a result while a process it started is still running, the system shall return that result without waiting for the process and shall stop the process.

**CLAUDECLI-16** When availability is checked, the system shall report the CLI as unavailable if it is not on PATH or its help does not list an isolation option the runner uses.

## BDD Traceability

- Package tests: `pkg/llm/claudecli/claudecli_test.go`, `pkg/llm/claudecli/claudecli_unix_test.go`
- Feature: `agm/test/bdd/features/llm_runtime_guardrails.feature`
- CLAUDECLI-01 user settings: `TestLiveCLIIgnoresUserSettings` (opt-in, runs the installed CLI offline)
- Consumer: `wayfinder/cmd/wayfinder-session/internal/validator/persona_backend.go`
