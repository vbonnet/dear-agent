# Model Pricing Specification

<!-- Last audited at: 2026-09-09 -->

## Purpose

`internal/pricing` is the shared local rate-card lookup used by AGM cost reports,
quota monitoring, and model-family budget decisions. It intentionally provides
truthful approximate relative cost, not invoice-grade billing, and must make
unknown pricing explicit to avoid silently applying Claude-specific defaults to
other model families.

## EARS Requirements

**PRICING-01** When pricing is looked up by exact alias, the system shall match aliases case-insensitively.

**PRICING-02** When pricing is looked up by a full model name containing a known alias, the system shall return the alias price.

**PRICING-03** When pricing is looked up for an empty or unknown model, the system shall return `UnknownModel`.

**PRICING-04** When cost is estimated, the system shall multiply input and output tokens by their per-million-token rates and return the summed USD estimate.

**PRICING-05** When cost is estimated for an unknown model, the system shall return zero cost while allowing callers to detect the unknown model through `Lookup`.

**PRICING-06** When model-family quota policy evaluates known models, the system shall preserve relative cost ordering so higher-tier models remain more expensive than lower-tier defaults.

**PRICING-07** When GLM, DeepSeek, Nemotron, or Qwen default-model pricing is recorded, the system shall store a primary rate-card source and as-of date with positive input and output rates.

**PRICING-08** When OpenRouter model-family defaults are selected, the system shall use the provider's current canonical model slug rather than an unverified shorthand identifier.

**PRICING-09** When a model identifier is registered for fleet routing and shares no substring with any existing rate row, the system shall carry its own row rather than resolving to `UnknownModel`, so a new generation cannot price at zero. An identifier that is not registered remains subject to PRICING-03 and PRICING-05.

**PRICING-10** When a model's rate is recorded, the system shall store the rate-card source and the as-of date the rate was read from that source.

**PRICING-11** When a model prices in bands that a single-rate table cannot express, such as a long-context band or a faster service tier, the system shall record the band the fleet actually launches with and document the remaining bands in `docs/model-registry.md`.

**PRICING-12** When a model generation is priced differently from an earlier generation whose identifier is a substring of it, the system shall return the newer generation's rate rather than letting the substring fallback resolve to the older entry.

**PRICING-13** When a model carries time-limited introductory pricing, the system shall record the rate-card source, the as-of date, and the date the introductory rate ends.

**PRICING-14** When pricing is looked up by an AGY display label such as `Gemini 3.8 Flash (Medium)` that matches no alias directly, the system shall retry the match against the label's slug form (`gemini-3.8-flash`) before returning `UnknownModel`.

## BDD Traceability

- Feature: `agm/test/bdd/features/quota_parity.feature`
- Feature: `agm/test/bdd/features/model_family_parity.feature`

## Package Test Traceability

- `internal/pricing/pricing_test.go`
