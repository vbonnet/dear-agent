# LLM Auth Specification

## Overview

`pkg/llm/auth` selects authentication methods and retrieves API keys for LLM
provider families. It keeps provider-specific credential policy explicit,
prefers managed Google Cloud authentication where supported, supports local
providers without secrets, and redacts keys before they can be logged.

## EARS Requirements

**LLM-AUTH-01** When Anthropic or Claude authentication is detected and `GOOGLE_CLOUD_PROJECT` is set, the system shall select Vertex AI authentication before checking API keys.

**LLM-AUTH-02** When Anthropic or Claude authentication has no Vertex AI project and `ANTHROPIC_API_KEY` is set, the system shall select API-key authentication.

**LLM-AUTH-03** When Gemini or Google authentication is detected and `GOOGLE_CLOUD_PROJECT` is set, the system shall select Vertex AI authentication before checking API keys.

**LLM-AUTH-04** When Gemini or Google authentication has no Vertex AI project and either `GEMINI_API_KEY` or `GOOGLE_API_KEY` is set, the system shall select API-key authentication.

**LLM-AUTH-05** When OpenRouter authentication is detected, the system shall select API-key authentication only when `OPENROUTER_API_KEY` is set.

**LLM-AUTH-06** When OpenAI authentication is detected, the system shall select API-key authentication only when `OPENAI_API_KEY` is set.

**LLM-AUTH-07** When Ollama or local authentication is detected, the system shall select local authentication without requiring any secret.

**LLM-AUTH-08** When an API key is requested, the system shall read only the provider-specific environment variables and shall return a provider-specific missing-key error when none are set.

**LLM-AUTH-09** When an API key is validated, the system shall enforce provider-specific key prefixes for Anthropic, Gemini, OpenRouter, and OpenAI.

**LLM-AUTH-10** When an API key is sanitized, the system shall fully mask short keys and shall preserve only the first eight and last four characters for longer keys.

**LLM-AUTH-14** When a Claude subscription token is resolved for forwarding to Claude Code, the system shall read only the `CLAUDE_CODE_OAUTH_TOKEN` environment variable and shall return an empty value when it is unset.

**LLM-AUTH-15** The system shall not read, refresh, or write Claude Code's own sign-in credentials, including `~/.claude/.credentials.json`, and shall not contact Anthropic's OAuth token endpoint.

## Retired requirement IDs

`LLM-AUTH-11`, `LLM-AUTH-12` and `LLM-AUTH-13`, and every `CTR-*` (`cmd/token-refresher`) and `CRM-*` (`cmd/credential-monitor`) ID, described dear-agent refreshing and monitoring Claude Code's own OAuth credential file. Anthropic does not permit tools to collect, store, or intermediate Claude.ai credentials or session tokens, so that behaviour was removed rather than renamed. A long-lived subscription token from `claude setup-token`, read from `CLAUDE_CODE_OAUTH_TOKEN`, replaces it.

| Retired | Replaced by | Note |
| --- | --- | --- |
| `LLM-AUTH-11`, `LLM-AUTH-12`, `LLM-AUTH-13` | `LLM-AUTH-14`, `LLM-AUTH-15` | Refresh quarantine and refresh-stop markers no longer exist because nothing refreshes. |
| `CTR-01` to `CTR-11` | `LLM-AUTH-15` | `cmd/token-refresher` and its LaunchAgent are removed. |
| `CRM-01` to `CRM-08` | none | `cmd/credential-monitor` is removed; `claude auth status --text` reports when a Claude sign-in ends. |

## BDD Traceability

- Feature: `agm/test/bdd/features/llm_runtime_guardrails.feature`
- Package tests: `pkg/llm/auth/hierarchy_test.go`
- Package tests: `pkg/llm/auth/apikey_test.go`
- Package tests: `pkg/llm/auth/oauth_test.go`
