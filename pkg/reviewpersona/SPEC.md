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

**REVIEWPERSONA-04** When review backends are resolved automatically, the system shall prefer the Claude Code subscription login, then the Anthropic API key, then Claude Code on Vertex AI, and shall offer only the backends whose credentials or executable are present.

**REVIEWPERSONA-05** When `DEAR_AGENT_REVIEW_BACKEND` names a backend that is unknown or cannot run on this machine, the system shall return a configuration error instead of a backend list.

**REVIEWPERSONA-06** When the system runs a review on the subscription login, the system shall remove the API key, the Vertex and Bedrock switches, and the nested-session markers from the Claude Code environment.

**REVIEWPERSONA-07** When the system runs the Claude Code CLI for a review, the system shall run one print-mode turn with built-in tools and MCP servers off and without saving the session.

**REVIEWPERSONA-08** When a backend turns down its credentials, the system shall try the next backend, and when every backend has turned them down, the system shall report that no review credentials are available.

**REVIEWPERSONA-09** If a review fails for any reason other than refused credentials, then the system shall return that failure without trying another backend.

**REVIEWPERSONA-10** If a review answer holds no JSON object, is empty, or names an unknown severity, then the system shall report the review as failed.

**REVIEWPERSONA-11** If an artifact exceeds the review size limit, then the system shall refuse the review rather than truncate the artifact.

## Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`, which completes Wayfinder phases through the gate that uses this package
- Package tests: `pkg/reviewpersona/reviewpersona_test.go`
- Registry: `pkg/reviewpersona/personas.yaml`
- Consumer: the Wayfinder multi-persona gate, `wayfinder/cmd/wayfinder-session/internal/validator/multi_persona_gate.go`
- Consumer: the required-persona merge gate, `internal/safegit/persona_review.go`
