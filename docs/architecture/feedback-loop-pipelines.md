# Feedback-Loop Pipelines: Event/Trigger to Pipeline to Transform to Emit

<!-- Last audited at: 2026-12-26 -->

Status: Proposed. [ADR-041](../adr/ADR-041-event-trigger-pipeline-architecture.md)
records the trade-offs. EXISTING identifies a current capability in the source
tree. NOT WIRED means a component exists without the proposed connection.
NEW marks a design change. Deployment on a particular host requires separate
verification.

## The idea in one sentence

An event or trigger starts a pipeline; the pipeline transforms it and emits a new
event; that event can start the next pipeline. Some of these chains close into a
genuine feedback loop, where a later event changes an earlier decision; most, as
designed below, are event-triggered pipelines that do not close a loop on their own.
Both are useful. This document is careful about which is which, because dressing up
one as the other defeats the point of naming it.

## Diagrams

[feedback-loop-diagrams.md](feedback-loop-diagrams.md) has two C4 diagrams
(System Context and Container) and three sequence diagrams, one for Flow A
and two for Flow B. The Mermaid diagrams summarize the design below.

## What makes a loop a feedback loop

A feedback loop closes: some output is observed, that observation changes a future
decision, and the changed decision produces a new output that gets observed again. A
pipeline that only chains forward, event A triggers pipeline B triggers event C
triggers pipeline D, is event-triggered choreography. It is not a feedback loop unless
something eventually loops back and changes an earlier decision.

Two closed feedback loops already exist in this codebase, and they are the right
reference point for what this document is and is not adding:

- The absence-alarm's alarm-then-recovery cycle (`pkg/absencealarm`): a pulse goes
  silent, an alarm fires, a human or process corrects it, the pulse resumes, the alarm
  clears. State observed, correction made, state re-observed. Closed.
- DEAR, the retrospective loop named in this repository's own `CONTEXT.md`: findings
  from finished work feed back into the roadmap through the Meta-Orchestrator, changing
  what gets planned next. Closed.

Neither of the two example flows below closes a loop by itself. Flow A is a ticket
triggering a pipeline that produces a PR; nothing measures the PR's outcome and feeds
it back into how future tickets get triaged. Flow B produces a benchmark delta and
routes it to a merge decision, but nothing in this document feeds that delta back into
which papers get researched next or how future candidates get generated. Both are
named accurately below as event-triggered pipelines, not feedback loops, because that
is what they are.

The one place this document proposes a loop that actually closes is narrower and more
concrete: mergeloop's backpressure signal, once visible outside its own audit log
(see [§ Backpressure](#backpressure-and-throughput) below), is a measurement a future
intake decision could react to. This document proposes making that signal visible; it
does not yet propose the throttling policy that would read it and close the loop. That
gap is named explicitly in the open questions.

## The model

```
  EVENT / TRIGGER  ->  PIPELINE  ->  TRANSFORM(S)  ->  EMIT NEW EVENT  ->  (maybe loops back)
```

- **Event or trigger**: something happened, worth acting on. A ticket was filed. A
  cron tick fired. A paper was posted. An agent raised a process problem. A bead
  became ready. Not every event is externally caused; an agent proposing a process
  improvement is a trigger it raises about itself.
- **Pipeline**: a named, addressable unit of work that a trigger router matches an
  event against and runs. A pipeline is not necessarily code; the research-pipeline
  skill is a pipeline whose stages are run by whichever agent or model the routing
  rule names.
- **Transform**: what the pipeline actually does to the event's payload: triage,
  classify, plan, decompose, benchmark, merge. A pipeline can have one transform stage
  or several in sequence, as the research-pipeline's five stages do.
- **Emit**: the pipeline's output is itself a new event, not just a side effect. A
  pipeline that writes a file and stops is a transform. A pipeline that writes a file
  and emits `plan.approved` so the next pipeline can pick it up is event-triggered
  choreography, and becomes a feedback loop only if something downstream eventually
  changes an earlier decision because of it.

## Event taxonomy

| Trigger class | Examples | Today | Proposed |
|---|---|---|---|
| **External ingress** | GitHub webhook (PR opened, check completed), arXiv/RSS new paper | `cmd/agm-webhook-receiver` writes a bespoke JSONL file; its broker integration is NOT WIRED | Generalize: any external source lands as a typed event on the trigger router, not a bespoke file per source |
| **Scheduled tick** | launchd cron: mergeloop, absence-alarm, disk-watchdog, sandbox-gc | Each tool polls on its own interval, independently (EXISTING) | Ticks stay ticks; they are triggers too. But a tick's findings (a PR queue backed up) become an emitted event other pipelines can react to, not just a log line |
| **State transition** | Bead becomes ready, blocked, or closed; PR merged; escalation resolved | Polled, not emitted (confirmed gap, see [§ What already exists](#what-already-exists)) | State transitions become emitted events (`bead.ready`, `pr.merged`, `escalation.resolved`) alongside the existing state write, not instead of it |
| **Agent-raised** | Worker raises a process problem, an agent proposes a process improvement | `agm escalate` (EXISTING, for blocking questions and decisions; routed through `pkg/vroom/escalation`'s classifier, ADR-031, ADR-032) | Extend to non-blocking "I noticed X" events that do not require a human answer to proceed. Today escalation assumes something is blocked; a proposal is not |
| **Absence** | Expected event did not arrive: a merge, a heartbeat, a sweep | `pkg/absencealarm` (a periodic host state probe: file mtime, launchd job presence, command exit; not itself event-driven, see [§ Absence-alarm](#absence-alarm-is-a-closed-loop-already-not-an-event-consumer)) | Wire its alarm and recovery transitions onto `agm-bus`, once it has a durable publish path, so "the mergeloop went dark" is the same kind of signal as "a PR merged," searchable in the same place |
| **Pipeline output** | A pipeline's own emitted event | Ad hoc per pipeline (Wayfinder's phase events are the clearest real example, and even they land in a short-lived, unsubscribed, non-durable channel today) | Standardize the envelope so any pipeline's output can trigger any other pipeline, not only the one it was written for |

## The Factorio Logistics Train Network analogy

Valentin's reference point, made explicit because it is a genuinely good structural
match, not just a fun comparison, and because getting the mechanics right matters more
than the analogy being memorable.

In Factorio's LTN mod, stations declare what they have (provide) or need (request) as
item and quantity thresholds. The mod does not move anything itself; it watches the
declared requests and provides, and when a request can be matched to a provider with
enough stock and a free train, it dispatches a train to carry that specific cargo
between those two specific stations. A request that cannot be matched, because no
provider clears its threshold or no train is free, does not disappear silently: LTN
logs a line for it (an unmatched request, no train found) at its configured message
level, but that line scrolls past in a console like any other log output unless
something is specifically watching for it.

| LTN concept | This architecture |
|---|---|
| A station's request ("I need 200 iron plates") | An event a pipeline is waiting on, a trigger subscription |
| A station's provide ("I have 500 copper ready") | A pipeline's emitted event, something now available for the next stage |
| The LTN dispatcher matching requests to provides | The trigger router matching emitted events to subscribed pipelines |
| A train carrying cargo between two stations | A worker, an agent session executing one pipeline run |
| Per-station train limit | Concurrency limit on how many pipeline runs can be in flight at once |
| Provide/request stack threshold (minimum cargo per dispatch) | Batching granularity: how large a request has to get before it is worth dispatching a run for, the "fewer, larger requests" relief lever discussed below |
| An unmatched request's log line, present but easy to miss | Our actual, lived problem: mergeloop's backpressure check writes to its own audit log today, present but easy to miss (see [§ Backpressure](#backpressure-and-throughput)) |
| A station that stops requesting or providing and nobody notices | What the absence-alarm exists to catch |

The analogy earns its keep on that last row: an LTN signal that scrolls past in a
console is functionally the same failure mode as mergeloop's backpressure audit log
entry that nobody is tailing. Both are present, both are technically observable, and
both are easy to miss until the failure has compounded for days. Making that signal
land somewhere it can be watched, rather than inventing a signal that does not exist
today, is what this proposal is for.

## Example Flow A: simple, ticket to assigned worker

See the sequence diagram in [feedback-loop-diagrams.md, Flow
A](feedback-loop-diagrams.md#3-flow-a-simple-ticket-to-assigned-worker-as-a-sequence).
This flow is event-triggered choreography, not a feedback loop; see
[§ What makes a loop a feedback loop](#what-makes-a-loop-a-feedback-loop) above.

1. A ticket is filed on GitHub, or by an agent, or by a human in chat.
2. `ticket.created` reaches the trigger router.
3. The router matches it to a triage run: classify severity, assign a priority,
   create a bead with acceptance criteria (`bd create`).
4. Beads exposes ready work when its prerequisites close. The VROOM
   Orchestrator polls `bd ready`. The Meta-Orchestrator prioritizes the
   roadmap and never creates worker sessions.
5. The Orchestrator checks dispatch capacity and uses `vroom-dispatch-direct`
   to start an AGM worker. See `cmd/vroom-dispatch/skills/orchestrator.md`
   and `meta-orchestrator.md` for the role boundary.
6. The worker opens a PR.

The flow deliberately stops there. Mergeloop's existing 10-minute tick discovers the
new PR on its own next pass regardless, so emitting an event here would carry no
information mergeloop's tick does not already get, and ADR-029 already chose a
host-tick design over webhooks for mergeloop for reasons this proposal is not trying to
relitigate. Flow A is the baseline case Flow B is advanced relative to; it is not
itself an argument for anything new.

## Example Flow B: advanced, arXiv paper to a merge decision

See the two sequence diagrams in [feedback-loop-diagrams.md, Flow
B](feedback-loop-diagrams.md#4-flow-b-advanced-arxiv-paper-to-a-merge-decision). Like
Flow A, this is event-triggered choreography; see [§ What makes a loop a feedback
loop](#what-makes-a-loop-a-feedback-loop) above for what it would take to close it.

1. A proposed feed adapter emits `paper.posted`.
2. A new router action initiates the existing research-pipeline skill. Stage 2
   studies the idea. Stage 3 independently checks the claims and grounds a
   plan in the target code.
3. A human approves the exact plan revision. The receipt names a commit SHA
   or content digest. Operator approval delivery to the router is NEW.
4. An independent Stage 4 reviewer examines that revision. A blocker sends
   the plan back for correction, fresh approval and another review. Stage 4
   decomposes approved work into sized, dependency-linked Beads.
5. A NEW candidate-generation step is required for a comparative experiment.
   Before Stage 3 approval, the plan must specify independent alternatives,
   a shared baseline, a common acceptance contract and an independent
   benchmark. Stage 4 retains dependency edges within each alternative.
   A candidate PR must contain a complete alternative. Without independent
   candidates, run the ordinary implementation plan and skip comparison.
   The Orchestrator dispatches ready work through the same path as Flow A.
6. A candidate PR raises `benchmark.requested`. Admission atomically reserves
   capacity before creating a workflow run. Queued requests wait for another
   admission attempt. Rejections are audited. Neither consumes a run slot.
7. The admitted run evaluates the complete candidate against the shared
   benchmark, written independently of the candidate's author. Terminal
   outcomes release the reservation.
8. The benchmark emits `benchmark.completed(pr, delta)`. A failed benchmark
   cannot supply a successful result.
9. A human considers the results, change classification, CI and reviews.
   The proposed workflow has no authority to merge.

## Auto-merge illustration, not a decision

In Flow B's second diagram, the router sends benchmark evidence to a human
reviewer. Queued requests wait for another admission check. Rejected requests
end with an audit record.

ADR-034 keeps creation and merging separate. For routine agent changes,
`safe-pr` opens the PR and does not arm auto-merge. After reviews and
checks pass, `safe-merge` performs the squash merge. A benchmark result
cannot authorize that step.

A decision table for automatic merges would need
separate review to address the following risks.

- Any such table needs to exclude its own thresholds and safety constants from its own
  "auto-merge eligible" class. `internal/mergeloop/driver.go`'s cap, `cmd/vroom-dispatch`'s
  spawn-interval circuit breaker, and the absence-alarm's clock-skew tolerance are all
  single-package constants a benchmark could show "improved" while quietly disabling
  the safety property they exist to enforce.
- The benchmark measuring a change must be independent of the change's own author
  lineage (see Flow B step 7); a table that does not enforce this lets an agent's PR
  and its own measurement come from the same source.
- "Same shape as an already-accepted auto-merge class" cannot be left to agent
  judgment with no expiry or re-audit. ADR-030's actual precedent is a mechanical
  classifier (bot identity, semver bump type, immutable head binding), not a judgment
  call, and a table claiming the same guarantee needs the same mechanical bound.
- A path check for "foundational" (did the diff touch `SPEC.md`, `CONTEXT.md`, an ADR,
  or a public interface) misses a change that contradicts an existing SPEC
  requirement's behavior without editing the SPEC file, which is exactly the shape of
  change worth catching.
- A merge decision needs to compose with `pkg/vroom/escalation`'s existing
  must-reach-human taxonomy (ADR-032: product, pricing, security, destructive, legal,
  spend, people, and external-communication decisions) and with ADR-031's rule that
  repeated use of an exception path is itself a defect signal, not a separate
  taxonomy invented from scratch.

Each of these is a real path by which an agent's own change could ship without a human
catching it. The merge decision needs the same scrutiny ADR-030 got, worked out on its
own, not adopted as a side effect of the plumbing proposed here.

## Backpressure and throughput

Mergeloop asks for at most `cap + 1` open PRs and skips the tick when
the returned count exceeds the cap (`internal/mergeloop/driver.go`,
`Lister.ListOpen`). This observation is a **lower bound**. For a cap of 50,
both 51 and 280 open PRs can yield the same proposed payload,
`pr.backpressure(open_at_least=51, cap=50)`. Consumers needing exact depth
must query an authoritative total. Today the cap check writes an audit entry.
Cross-process delivery requires the envelope and broker work below.

The proposed admission policy belongs to `pkg/workflow`. Mergeloop provides a
precedent for a cap, while atomic reservations, queue fairness, stale requests
and recovery of leaked reservations require design and tests. Workflow creation
and reservation must succeed together or release the slot on failure.

Relief, in LTN terms, is either adding capacity (more trains: more review bandwidth,
more worker slots) or reducing demand (fewer, larger requests: batch tickets, raise the
bar for what auto-triggers a pipeline). This document does not propose which lever to
pull in general; it proposes that the queue depth be visible enough that pulling one is
a decision, not a discovery three weeks later. It also does not yet propose the
throttling policy that would read `pr.backpressure` and change intake behavior
automatically; that is the concrete next step that would turn this signal into a closed
feedback loop, named as an open question below rather than assumed.

## Absence-alarm is a closed loop already, not an event consumer

`pkg/absencealarm` and `cmd/absence-alarm` are on main. This watchdog
alarms when an expected pulse fails to arrive. Its `Pulse` primitive is a periodically probed
host state check (a file's modification time, whether a launchd label appears in the
job listing, whether a command exits zero), each with a maximum silence window. The
probe itself is a poll, not an event consumer. But the full cycle, silence detected,
alarm raised, correction made, pulse resumes, alarm clears, is a genuine closed
feedback loop, and one example in this codebase (another is
DEAR; see [§ What makes a loop a feedback loop](#what-makes-a-loop-a-feedback-loop)
above).

This proposal does not fold absence-alarm into the trigger router's model. It stays a
purpose-built host-level watchdog, deliberately independent of the mesh, by design: its
own SPEC names "the watcher lives inside the thing being watched" as the exact
anti-pattern it exists to avoid, and wiring it as just another subscriber would
reintroduce that failure mode. What this proposal does ask for is narrower:
absence-alarm's alarm and recovery transitions should also land on `agm-bus`
(`pulse.absent`, `pulse.recovered`) once that transport has a durable publish path, so
an operator or another pipeline can see "the mergeloop went dark" as the same kind of
signal as "a PR merged," without absence-alarm depending on that transport being alive
to detect that the transport itself might be the thing that is dark.

## What already exists

Trace these boundaries before turning a proposal into an implementation task.

| Capability | Current behavior and evidence |
|---|---|
| In-process events | EXISTING. `pkg/eventbus/bus.go` defines five channels. `IsDurable` selects notification and audit. A Wayfinder event alone has no durable delivery guarantee. `pkg/eventbus/local_bus.go` dispatches within one process. |
| Cross-process messaging | EXISTING for addressed sessions. `agm/internal/bus/wire.go` defines nine frame types with no topic publish or subscribe. A send needs a target. `Emitter.EmitEvent` in `emitter.go` omits it, so the heartbeat watcher's call cannot establish broadcast delivery. |
| Durable workflow runs | EXISTING. `cmd/workflow-run` executes workflows in `pkg/workflow`. MCP `workflow_run` inserts a pending record and returns a queue acknowledgement. Execution requires a worker or an explicit CLI run. See `cmd/dear-agent-mcp/workflow.go`. |
| Trigger matching | NOT WIRED to production events. `pkg/trigger/subscriber.go` registers `wayfinder.*`, `task.*` and `trigger.evaluate` when started. `pkg/trigger/registry.go` looks up exact event types. The `engram trigger` command can evaluate a supplied event. |
| Bridge precedent | `agm/workflowbus/bridge.go` can signal workflow gates addressed to its pseudo-session. A topic subscriber, workflow dispatcher and operator-to-router approval integration are NEW. |
| VROOM decisions | NOT WIRED. `pkg/vroom/vroom/emitter.go` and `topics.go` define emission and topics. The decision trail in `pkg/vroom/decisiontrail/trail.go` is a separate log. |
| Wayfinder phases | EXISTING. `wayfinder session start-phase` and `complete-phase` emit `wayfinder.phase.started` and `wayfinder.phase.completed` on a fresh local bus. History uses the same names on main. Keep legacy `phase.started` and `phase.completed` readable through the archive compatibility path in `wayfinder/cmd/wayfinder-session/internal/history/archive.go`. |
| Webhook ingress | NOT WIRED to the proposed broker. `cmd/agm-webhook-receiver` writes its own JSONL. |
| Mergeloop | EXISTING. `internal/mergeloop/driver.go` audits cap overflow. A broker event with `open_at_least` is NEW. |
| Absence alarm | EXISTING on main. `pkg/absencealarm` and `cmd/absence-alarm` provide host-level pulse checks and recovery independent of the router. |
| Research and dispatch | EXISTING. The research-pipeline skill produces implementation Beads. VROOM's Orchestrator dispatches ready work. Candidate generation and benchmark admission are NEW. |

## Relationship to VROOM, Wayfinder, Beads, mergeloop

None of these get replaced. Each keeps its current job; this proposal adds a shared
event vocabulary underneath them.

VROOM stays the execution framework: three supervisors, polling for beads, the
Primary/Secondary/Tertiary model from CONTEXT.md. Its supervisors are LLM harness
sessions driven by `/loop` tick prompts, not Go processes with an event loop, so
"VROOM subscribes to an event" is not a small change; a more honest version of that
proposal is delivering a matched event's payload into a supervisor's next tick prompt
as pre-fetched context, which this document lists as a proposal to try and measure, not
a settled design.

Wayfinder's CLI creates a local bus per invocation. A publisher at the
producer must forward selected events before shutdown and report failures.
A long-lived subscriber alone cannot recover events from exited processes.

Beads stays the roadmap and dependency graph, unchanged. ADR-002 is explicit that VROOM
does not own roadmap state, and beads' Dolt-backed store is a separate system this repo
consumes through the `bd` CLI, not one it can emit events from directly. Any bead-state
event this proposal adds is a differ inside dear-agent that watches `bd ready`'s output
change, which is itself a poll with an extra step; naming that honestly here rather
than calling it push-based.

Mergeloop stays the merge driver, unchanged mechanically. The only change is making its
existing backpressure signal visible on `agm-bus` instead of only in its own audit log,
once that transport can carry it.

Hosting the research-pipeline skill as an event-triggered workflow is a
proposal. Existing approval and independent-review requirements still apply.

## Concrete proposals

[ADR-041](../adr/ADR-041-event-trigger-pipeline-architecture.md) uses these
same numbered items. Approval of this proposal would leave implementation
and any change to merge policy for separate review.

0. **Phase naming.** Main adopted `wayfinder.phase.*` in
   #1480. Preserve historical records and test compatibility with older
   unprefixed entries. Naming alone does not deliver cross-process events.
1. **Subscription set.** Derive subscriptions from registered
   event types and refresh them when the registry changes.
2. **Matching.** Define wildcard semantics shared with
   `pkg/eventbus` and test exact, pattern and duplicate matches.
3. **Queue signal.** Emit `pr.backpressure(open_at_least, cap)`
   from the existing cap check after proposals 4 and 5 provide delivery.
4. **Envelope.** Specify a version, event identity, authenticated
   producer, provenance, related IDs and an explicit durability policy.
   A topic prefix alone cannot select reliable delivery.
5. **Topic protocol.** Add publish and subscribe frames and
   durable replay to `agm-bus`. The existing session-pair ACL in
   `agm/internal/bus/acl.go` cannot authorize a topic. Deny by default.
   Check the authenticated sender's publish permission for each topic.
   Check the subscriber's independent read permission on subscription,
   replay and delivery, including each topic matched by a wildcard.
   Revocation must stop delivery. Audit denials without disclosing payloads.
6. **Producer and consumer bridges.** Under `agm/`, expose
   a publisher that Wayfinder and VROOM can use without importing
   `agm/internal/bus` directly. Attach a sink in each producing process.
   Instantiate the VROOM emitter, flush before CLI exit and report failed
   publication. A separate long-lived consumer subscribes, matches using
   `pkg/trigger` and dispatches authorized `pkg/workflow` actions. Specify
   typed input mapping, idempotency, retries and failure ownership. Add a
   NEW approval adapter that binds the operator and receipt to the requested
   action and exact revision. Depends on 4 and 5.
7. **Admission.** Keep reusable policy in `pkg/workflow` and
   enforce the capacity check before starting a run. See
   [Backpressure](#backpressure-and-throughput). Depends on 6.
8. **Merge decision.** Require a separately reviewed design
   measured against ADR-030, ADR-031, ADR-032 and ADR-034. Flow B ends with
   human review. See the [policy discussion](#auto-merge-illustration-not-a-decision).

## Open questions

1. `pkg/eventbus/local_bus.go` gives no ordering guarantee across handlers, even for a
   single event (`dispatchHandlers` fans out to one goroutine per handler); a producer
   using `Emit` gets no signal if every handler failed, since handler errors are
   swallowed; and the durable JSONL sink is write-only, nothing in the package reads it
   back. Any proposal that relies on the in-process bus for anything beyond
   best-effort, fire-and-forget fan-out inside one process needs to account for these
   properties explicitly, not assume them away.
2. Should event-driven pipelines be required to be deterministic (same input, same
   output), or is an LLM-driven transform stage, like Stage 3's plan-writing, fine as
   long as its output event is deterministic in shape?
3. Versioning: how does an event schema change without breaking a subscriber that has
   not been updated yet?
4. Is "deliver a matched event into VROOM's next tick prompt" actually a latency win
   over the current 60 to 180 second poll intervals, or does the poll cadence already
   make the difference immaterial? Measure before treating this as settled.
5. What would it take to close the loop this document identifies but does not build:
   `pr.backpressure` feeding into an actual intake-throttling decision, so a busy queue
   changes future trigger-router admission rather than only becoming visible? Naming
   the controller and the state it would read is the next design step, not this one.

## References

- `pkg/eventbus/bus.go`, `pkg/eventbus/local_bus.go` (in-process event bus)
- `agm/internal/bus`, `agm/cmd/agm-bus`, `agm/internal/bus/wire.go`, `emitter.go`, `heartbeat_watcher.go` (cross-process broker and its current protocol limits)
- `agm/workflowbus/bridge.go` (precedent for a bridge package under `agm/`)
- `pkg/workflow` (durable workflow engine, ADR-010), `cmd/workflow-run`, `cmd/dear-agent-mcp/workflow.go` (CLI execution and queue-only MCP)
- `pkg/trigger/registry.go`, `subscriber.go`, `matcher.go`, `engram/cmd/engram/cmd/trigger.go` (trigger registry, its only production consumer)
- `pkg/vroom/vroom/emitter.go`, `topics.go` (VROOM decision topic constants, unwired)
- `pkg/vroom/decisiontrail/trail.go` (append-only decision log)
- `pkg/vroom/escalation/doc.go`, `types.go` (escalation state machine)
- `wayfinder/cmd/wayfinder-session/internal/tracker/tracker.go`, `wayfinder/internal/analytics/session_tracker.go` (Wayfinder phase events)
- `pkg/engram/trigger.go` (namespaced trigger specification)
- `internal/mergeloop/driver.go` (mergeloop backpressure)
- `cmd/agm-webhook-receiver` (GitHub webhook receiver)
- `pkg/absencealarm/pulse.go`, `state.go` (host watchdog on main)
- `research-pipeline/skills/research-pipeline/SKILL.md` (five-stage cross-model pipeline)
- `docs/adr/ADR-002-vroom-execution-architecture.md` (VROOM topology, "Beads are the roadmap")
- `docs/adr/ADR-010-workflow-engine-architecture.md` (durable workflow engine)
- `docs/adr/ADR-029-ralph-wiggum-merge-loop.md` (mergeloop's host-tick design, why webhooks were rejected for it)
- `docs/adr/ADR-030-dependabot-auto-merge.md` (existing narrow, mechanical auto-merge precedent)
- `docs/adr/ADR-031-agent-escalation-path.md`, `ADR-032-escalate-to-supervisor.md` (must-reach-human taxonomy, exception-path discipline)
- [ADR-034](../adr/ADR-034-squash-only-merge-contract.md), squash merges and the limits of automated PR creation
- `CONTEXT.md` (the DEAR retrospective loop, and the VROOM/AGM/Wayfinder vocabulary this document assumes)
- C4 model: [c4model.com](https://c4model.com/), Context/Container/Component/Code levels
- Factorio Logistics Train Network: mod portal and wiki documentation of provider/requester stations, dispatcher matching, and unmatched-request logging
- Pipes-and-filters architectural style, e.g. Richards and Ford, *Fundamentals of Software Architecture*
