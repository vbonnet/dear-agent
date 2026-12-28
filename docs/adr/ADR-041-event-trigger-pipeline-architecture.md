# ADR-041: Event-triggered workflow pipelines

Status: Proposed (2026-09-02)

## Context

A busy pull request queue illustrates the gap. Mergeloop samples at most
one more PR than its cap and audits a skipped tick. A separate intake
process cannot subscribe to that observation. Wayfinder and VROOM also
have local event types without a production path into a shared router.

`pkg/eventbus.LocalBus` dispatches inside one process. The existing
`agm-bus` broker addresses sessions and has no topic protocol. The
`pkg/trigger` matcher cannot import `agm/internal/bus` under Go's
internal-package rule. The bridge in `agm/workflowbus` demonstrates how
a package under `agm/` can connect a public package to the broker.

## Decision

We propose extending `agm-bus` for cross-process delivery and
`pkg/workflow` for execution and admission. Each item below uses the
identifier in the [companion design](../architecture/feedback-loop-pipelines.md#concrete-proposals).
The proposal leaves protocol, implementation and merge authority subject
to separate review.

0. Keep the `wayfinder.phase.*` names adopted on main in #1480. Preserve
   compatibility with older `phase.started` and `phase.completed` history.
1. Derive subscriptions from the trigger registry.
2. Align registry and event-bus wildcard matching.
3. Emit `pr.backpressure(open_at_least, cap)` after 4 and 5. The bounded
   sample cannot report the exact size of a larger queue.
4. Define a versioned envelope with provenance, identity and durability.
5. Extend `agm-bus` with topic delivery. Deny by default and independently
   authorize publishing, subscribing, replay and delivery for each topic.
   A session-pair ACL alone cannot grant these rights.
6. Add producer adapters and a long-lived subscriber under `agm/`.
   Forward local events before producers exit. Authorize each matched
   action separately and verify human approval against its exact revision.
7. Put reusable admission policy in `pkg/workflow`. Reserve capacity
   before starting a benchmark run and release it on failure or completion.
8. Require separate review of any future merge decision. Flow B requests
   human review even when a candidate improves the benchmark.

## Alternatives considered

- A second broker would duplicate session transport and durable queues.
  Extending the existing broker still needs an explicit topic policy.
- A new runtime would duplicate workflow persistence and audit. The CLI
  executes workflows today. MCP `workflow_run` only queues a pending
  request, so a consumer or explicit CLI execution remains necessary.
- Replacing VROOM polling would change supervisor responsibilities.
  The Orchestrator continues to dispatch ready work. Candidate generation
  must be specified independently of Stage 4 decomposition.
- Putting the absence alarm inside the router would make the watchdog
  depend on the component it should monitor. The existing host watchdog
  on main can publish optional notifications while probing independently.

## Consequences

The producer and consumer bridges depend on proposals 4 and 5. Topic
naming alone cannot deliver a workflow. The operator-to-router approval
adapter is new. Reliable publication needs failure reporting and a bounded
flush when the producer exits. The design still needs an ordering, retry,
replay and idempotency contract. A signal becomes feedback only when a
consumer changes a later decision in response.

## References

- [docs/architecture/feedback-loop-pipelines.md](../architecture/feedback-loop-pipelines.md), full design, event taxonomy, LTN analogy, example flows
- [docs/architecture/feedback-loop-diagrams.md](../architecture/feedback-loop-diagrams.md), C4 Context/Container diagrams and flow sequence diagrams
- [ADR-002](ADR-002-vroom-execution-architecture.md), VROOM topology, "Beads are the roadmap"
- [ADR-010](ADR-010-workflow-engine-architecture.md), existing durable workflow engine
- [ADR-029](ADR-029-ralph-wiggum-merge-loop.md), mergeloop's host-tick design
- [ADR-030](ADR-030-dependabot-auto-merge.md), existing narrow, mechanical auto-merge precedent
- [ADR-031](ADR-031-agent-escalation-path.md), [ADR-032](ADR-032-escalate-to-supervisor.md), exception-path discipline and must-reach-human taxonomy
- [ADR-034](ADR-034-squash-only-merge-contract.md), squash merges and the limits of automated PR creation
