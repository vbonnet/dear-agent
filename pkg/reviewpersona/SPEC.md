# Review persona specification

<!-- Last audited at: 2026-12-26 -->

## Purpose

`pkg/reviewpersona` is the one list of review personas and the runner that
asks a model to review an artifact as one of them. The owner's rule
(2026-12-26): which model reviewed must not matter; what matters is which
persona did the review and whether that persona has the ability to block.
Subscription logins keep review costs down, and the API path stays supported.

## EARS requirements

**REVIEWPERSONA-01** When a review's power to stop work is decided, the system shall take it only from the reviewing persona's `can_block` value in the registry, and the backend or model that answered shall not change it.

**REVIEWPERSONA-02** When a review names no persona in the registry, the system shall treat its findings as advice that cannot block.

**REVIEWPERSONA-03** When the registry is loaded, the system shall reject unknown keys, duplicate or malformed IDs, an unsupported version, and personas without a name or focus.

**REVIEWPERSONA-04** When review backends are resolved automatically, the system shall select exactly one backend: Claude Code on Vertex AI when `CLAUDE_CODE_USE_VERTEX` is `1`, otherwise the Claude Code subscription login when the CLI is on PATH, otherwise the Anthropic API key, so a review never moves to a backend that bills differently unless the user named it.

**REVIEWPERSONA-05** When `DEAR_AGENT_REVIEW_BACKEND` names a backend that is unknown or cannot run on this machine, the system shall return a configuration error instead of a backend list.

**REVIEWPERSONA-06** When the system runs a review through the Claude Code CLI, the system shall remove the API key, the bearer token, the API base URL override and the nested-session markers from its environment, and shall also remove the cloud-provider switches for the subscription login and the subscription token for Vertex AI.

**REVIEWPERSONA-07** When the system runs the Claude Code CLI for a review, the system shall run one print-mode turn with built-in tools and MCP servers off and without saving the session.

**REVIEWPERSONA-08** When a backend turns down its credentials, the system shall try the next backend only if `DEAR_AGENT_REVIEW_BACKEND` named the order; when the automatically selected backend turns them down, the system shall report that no review credentials are available, and when every named backend turns them down, the system shall report a configured backend failure.

**REVIEWPERSONA-09** If a review fails for any reason other than refused credentials, then the system shall return that failure without trying another backend.

**REVIEWPERSONA-10** If a review answer holds no JSON object, is empty, or names an unknown severity, then the system shall report the review as failed.

**REVIEWPERSONA-11** If an artifact exceeds the review size limit, then the system shall refuse the review rather than truncate the artifact.

**REVIEWPERSONA-12** When the system runs a review through the Claude Code CLI, the system shall pass the prompt and artifact on standard input rather than as a command argument.

**REVIEWPERSONA-13** When the system calls the Anthropic API for a review, the system shall use the API key and the public API endpoint explicitly, so a bearer token or base URL set for another tool cannot redirect the call.

**REVIEWPERSONA-17** If the API backend is called directly while its API key is empty or blank, then the system shall report refused credentials without sending a request, unless the caller has already given up, in which case it shall report the cancellation.

**REVIEWPERSONA-14** If the caller's context is cancelled or past its deadline, then the system shall not start the review and shall report the cancellation.

**REVIEWPERSONA-15** If `CLAUDE_CODE_USE_VERTEX` is `1` during automatic resolution and the Claude Code CLI, the Vertex project or the region is missing, then the system shall return a configuration error instead of selecting another backend.

**REVIEWPERSONA-16** If a review on either backend is cancelled or runs out of time, including when the caller gives up just as the backend answers, or a CLI review has its output cut short, then the system shall report the review as failed whatever the backend returned, and shall not read it as refused credentials or as an answer.

## BDD Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
- That feature completes Wayfinder phases through the gate that uses this package.
- Package tests: `pkg/reviewpersona/reviewpersona_test.go`
- Registry: `pkg/reviewpersona/personas.yaml`
- Consumer: the Wayfinder multi-persona gate, `wayfinder/cmd/wayfinder-session/internal/validator/multi_persona_gate.go`
- Consumer: the required-persona merge gate, `internal/safegit/persona_review.go`
