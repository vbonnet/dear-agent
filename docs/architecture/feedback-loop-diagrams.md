# Feedback-loop architecture diagrams

<!-- Last audited at: 2026-12-26 -->

These diagrams accompany the [proposal](feedback-loop-pipelines.md).
EXISTING marks a current source capability, NEW marks a proposed connection,
and NOT WIRED identifies an unconnected component. See the
[source inventory](feedback-loop-pipelines.md#what-already-exists).

## 1. System Context

The proposed router connects separate processes. The host watchdog stays
independent so it can still detect a failed broker.

```mermaid
C4Context
    title Proposed event routing
    Person(operator, "Operator", "Reviews plans and merge decisions")
    System(router, "Trigger Router", "NEW event routing and workflow dispatch")
    System_Ext(github, "GitHub", "Issues, pull requests and checks")
    System_Ext(feed, "Research feeds", "Paper announcements")
    System_Ext(agents, "VROOM and Wayfinder", "Work and planning")
    System_Ext(beads, "Beads", "Dependency graph and ready work")
    System_Ext(watchdog, "Absence alarm", "EXISTING host watchdog on main")
    Rel(github, router, "NEW issue and PR event adapter")
    Rel(feed, router, "NEW paper adapter")
    Rel(agents, router, "NEW cross-process publication")
    Rel(watchdog, router, "NEW alarm and recovery publication")
    Rel(router, beads, "NEW triage uses the existing bd CLI")
    Rel(agents, beads, "EXISTING polls for ready work")
    Rel(router, operator, "NEW request for a specific revision")
    Rel(operator, router, "NEW revision-bound approval adapter")
    Rel(operator, github, "EXISTING human review")
```

## 2. Container

A `pkg/eventbus.LocalBus` stays in its producer process. Wayfinder must
publish before the CLI exits. VROOM also needs a production emitter.
The proposed adapters live under `agm/` so they can import `agm/internal/bus`.
Broker permissions on a topic and authorization to start a workflow are
separate checks. See [proposals 4–7](feedback-loop-pipelines.md#concrete-proposals).

```mermaid
C4Container
    title Proposed transport and execution boundaries
    Person(operator, "Operator")
    Container_Ext(wayfinder, "Wayfinder", "Go", "EXISTING wayfinder.phase events on a local bus")
    Container_Ext(vroom, "VROOM", "Go", "NOT WIRED decision emitter")
    Container_Ext(mergeloop, "Mergeloop", "Go", "EXISTING bounded PR sample and audit log")
    Container_Ext(watchdog, "Absence alarm", "Go", "EXISTING independent pulse checks")
    Container_Ext(mcp, "MCP workflow_run", "Go", "EXISTING queue-only tool")
    Container_Ext(cli, "workflow-run", "Go", "EXISTING execution command")
    System_Boundary(proposal, "Proposed event routing") {
        Container(sink, "Producer adapters", "agm/", "NEW per-process egress and flush")
        Container(broker, "agm-bus", "agm/internal/bus", "EXISTING session messages. NEW topic protocol and permissions")
        Container(router, "Trigger Router", "agm/ and pkg/trigger", "NEW authorized subscriber and dispatcher")
        Container(policy, "Admission", "pkg/workflow", "NEW atomic capacity reservations")
        Container(workflow, "Workflow engine", "pkg/workflow", "EXISTING execution and persisted state")
    }
    Rel(wayfinder, sink, "NEW forward selected local events")
    Rel(vroom, sink, "NEW wire decision emitter")
    Rel(mergeloop, sink, "NEW pr.backpressure with open_at_least and cap")
    Rel(watchdog, sink, "NEW optional alarm and recovery events")
    Rel(sink, broker, "NEW publish with per-topic permission")
    Rel(broker, router, "NEW subscribe with per-topic read permission")
    Rel(operator, router, "NEW authenticate operator and verify exact revision")
    Rel(router, policy, "NEW request admission after checking action authority")
    Rel(policy, workflow, "NEW start only after reserving a slot")
    Rel(workflow, sink, "NEW publish outcomes")
    Rel(mcp, workflow, "EXISTING insert pending record only")
    Rel(cli, workflow, "EXISTING execute a run")
```

The MCP acknowledgement establishes that a request is pending. It takes
a separate worker or manual CLI invocation to execute it. The existing
session-pair ACL cannot express the proposed topic permissions.

## 3. Flow A (simple): ticket to assigned worker, as a sequence

The ticket adapter and triage action are proposed. The Orchestrator already
dispatches ready work. The Meta-Orchestrator owns prioritization and does
not create worker sessions.

```mermaid
sequenceDiagram
    participant GH as GitHub
    participant RT as Trigger Router
    participant BD as Beads
    participant ORC as VROOM Orchestrator
    participant WK as AGM worker
    GH->>RT: NEW ticket.created
    RT->>BD: NEW triage and create work with acceptance criteria
    ORC->>BD: EXISTING poll bd ready
    BD-->>ORC: Ready work after dependencies close
    ORC->>WK: EXISTING dispatch through vroom-dispatch-direct when capacity permits
    WK->>GH: Open pull request
```

## 4. Flow B (advanced): arXiv paper to a merge decision

The first sequence runs only for a comparative proposal. Candidate
generation is new. Stage 4 can decompose each approved alternative into
several dependent Beads. An individual Bead may be just one part of a
candidate and cannot establish an independent result.

```mermaid
sequenceDiagram
    participant RT as Trigger Router
    participant RP as Research pipeline
    participant HUM as Human reviewer
    participant S4 as Independent Stage 4 reviewer
    participant BD as Beads
    RT->>RP: NEW paper.posted starts research and planning
    RP->>RP: NEW define alternative candidates, shared baseline and independent benchmark
    RP->>HUM: Stage 3 plan for an exact revision
    HUM-->>RP: Explicit approval receipt bound to SHA or digest
    RP->>S4: Submit approved revision for independent review
    alt Blocking finding
        S4-->>RP: Correct the plan, obtain fresh approval and repeat review
    else Approved without blockers
        S4->>BD: Decompose each candidate into dependency-linked implementation work
    end
```

Only completed alternatives enter this proposed comparison. As in Flow A,
the Orchestrator dispatches workers subject to capacity. The benchmark
runner uses a separate admission control. No result grants merge authority.

```mermaid
sequenceDiagram
    participant ORC as VROOM Orchestrator
    participant WK as Workers
    participant RT as Trigger Router
    participant BP as Workflow admission
    participant BM as Benchmark
    participant HUM as Human reviewer
    ORC->>WK: Dispatch ready work for approved alternatives
    WK->>RT: NEW benchmark.requested for a complete candidate PR
    RT->>BP: Check capacity and reserve atomically
    alt Admitted
        BP->>BM: Start benchmark run using the shared benchmark
        BM-->>BP: Release the reservation on every terminal outcome
        BM-->>RT: Report result or failure
        RT->>HUM: Request human review of the evidence and risk
    else Queued
        BP-->>RT: Recheck later without starting a run
    else Rejected
        BP-->>RT: Audit the rejection without starting a run
    end
```
