# Review persona specification

<!-- Last audited at: 2026-12-26 -->

## Purpose

`pkg/reviewpersona` holds the one list of review personas and the runner that
asks a model to review as one of them. The owner's rule (2026-12-26): what
matters is which persona reviewed and whether it may block, never which model
answered. Subscription logins keep costs down, and the API path stays supported.

## EARS requirements

**REVIEWPERSONA-01** When a review's power to stop work is decided, the system shall take it only from the persona's `can_block` value in the registry, whichever backend or model answered.

**REVIEWPERSONA-02** When a review names no persona in the registry, the system shall treat its findings as advice that cannot block.

**REVIEWPERSONA-03** When the registry is loaded, the system shall reject unknown keys, duplicate or malformed IDs, an unsupported version, a second document, and personas without a name or focus.

**REVIEWPERSONA-04** When review backends are resolved automatically, the system shall select exactly one: Claude Code on Vertex AI when `CLAUDE_CODE_USE_VERTEX` is `1`, otherwise the Claude Code login when the CLI is on PATH, otherwise the Anthropic API key, so a review never moves to a backend that bills differently unless the user named it.

**REVIEWPERSONA-05** When `DEAR_AGENT_REVIEW_BACKEND` names a backend that is unknown or cannot run on this machine, the system shall return a configuration error instead of a backend list.

**REVIEWPERSONA-06** When a review runs through the Claude Code CLI, the system shall remove the API key, bearer token, API base URL override and nested-session markers from its environment, and also the cloud-provider switches for the subscription login or the subscription token for Vertex AI.

**REVIEWPERSONA-07** When a review runs through the Claude Code CLI, the system shall run one print-mode turn with built-in tools and MCP servers off and without saving the session.

**REVIEWPERSONA-08** When a backend turns down its credentials, the system shall try the next one only if `DEAR_AGENT_REVIEW_BACKEND` named the order; it shall report missing review credentials when the automatically selected backend turns them down, and a configured backend failure when every named one does.

**REVIEWPERSONA-09** If a review fails for any reason other than refused credentials, then the system shall return that failure without trying another backend.

**REVIEWPERSONA-10** If a review answer holds no JSON object, is empty, gives a field twice, or names an unknown severity, then the system shall report the review as failed.

**REVIEWPERSONA-11** If an artifact exceeds the review size limit, then the system shall refuse the review rather than truncate the artifact.

**REVIEWPERSONA-12** When a review runs through the Claude Code CLI, the system shall pass the prompt and artifact on standard input, not as a command argument.

**REVIEWPERSONA-13** When the system calls the Anthropic API for a review, the system shall use the API key and the public endpoint explicitly, so a bearer token or base URL set for another tool cannot redirect the call.

**REVIEWPERSONA-17** If the API backend is called with an empty or blank API key, then the system shall report refused credentials without sending a request, or the cancellation if the caller has already given up.

**REVIEWPERSONA-14** If the caller's context is cancelled or past its deadline, then the system shall not start the review and shall report the cancellation, even with no credentials set up.

**REVIEWPERSONA-15** If `CLAUDE_CODE_USE_VERTEX` is `1` during automatic resolution and the Claude Code CLI, the Vertex project or the region is missing, then the system shall return a configuration error instead of selecting another backend.

**REVIEWPERSONA-16** If a review is cancelled or runs out of time, even just as the backend answers, or a CLI review has its output cut short, then the system shall report the review as failed whatever the backend returned, and shall not read it as refused credentials or as an answer.

## BDD Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
- That feature completes Wayfinder phases through the gate that uses this package.
- Package tests: `pkg/reviewpersona/reviewpersona_test.go`
- Registry: `pkg/reviewpersona/personas.yaml`
- Consumer: the Wayfinder multi-persona gate, `wayfinder/cmd/wayfinder-session/internal/validator/multi_persona_gate.go`
- Consumer: the required-persona merge gate, `internal/safegit/persona_review.go`
