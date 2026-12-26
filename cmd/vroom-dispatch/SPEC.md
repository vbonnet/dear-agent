# vroom-dispatch Specification

<!-- Last audited at: 2026-08-28 -->

## Purpose

`cmd/vroom-dispatch` supervises the persistent VROOM control-plane mesh and
bootstraps worker dispatch. It owns the recovery contract for the three
supervisors: Meta-Orchestrator, Orchestrator, and Overseer. Recovery must
preserve provider redundancy, keep detached supervisors executable without
interactive approval prompts, and avoid silently substituting a different
harness when a supervisor is stale.

## EARS Requirements

**VD-01** When `vroom-dispatch` spawns a supervisor, the system shall pass that supervisor's canonical `--harness` and `--model` to `agm session new`.

**VD-02** When a Claude supervisor is spawned and a supervisor model override is configured, the system shall apply the override only to the Claude supervisor.

**VD-03** When a non-Claude supervisor is spawned, the system shall keep the supervisor's canonical model even if a Claude model override is configured.

**VD-04** When a supervisor harness supports startup auto mode, the system shall pass `--mode=auto` to `agm session new` so the detached supervisor can execute its tick without an interactive approval prompt.

**VD-05** When the canonical Overseer is spawned on the `agy` harness, the system shall pass `--mode=auto` so AGM launches AGY with its startup skip-permissions mechanism instead of default prompt-per-command mode.

**VD-06** When a supervisor spawn fails and every AGM failed gate is the recognized recent-spawn stagger or resource-governor pause, the system shall retry within the bounded retry policy instead of permanently dropping that supervisor, waiting until the advertised earliest admission boundary for a governor pause.

**VD-07** When a supervisor spawn fails for an error other than recognized circuit-breaker backpressure, including a refusal that combines transient backpressure with any hard safety gate, the system shall surface the failure and shall not retry blindly.

**VD-08** When supervisor role metadata is present, the system shall pass the matching `--role` flag to `agm session new` so the supervisor receives its RBAC permission profile.

**VD-09** When `vroom-dispatch` invokes `agm session new` for supervisor recovery, the system shall bound the subprocess with an internal timeout so a hung spawn cannot stall the recovery loop indefinitely.

**VD-10** When ready beads remain available while no active workers are reported for the flow-liveness threshold, the system shall raise one `flow_liveness_stall` escalation until flow resumes.

**VD-11** When no ready beads remain or an active worker returns, the system shall reset the flow-liveness timer and duplicate-escalation guard.

**VD-12** When the health monitor queries AGM session health or Beads ready work, the system shall derive a timeout-bounded subprocess context from the monitor context and wrap cancellation, command, and decoding failures.

**VD-13** When `vroom-dispatch` materializes supervisor launch policy, the system shall derive session identity, role, and Primary/Tertiary peers from `pkg/vroom/supervisor` while keeping harness, model, skill, tick interval, and tick prompt policy local to the dispatcher.

**VD-14** When `vroom-dispatch` records a stale supervisor observation, the system shall name the canonical supervisor identity and identify the authoritative AGM supervisor record as the heartbeat source.

**VD-15** When supervisor instructions encounter a permission prompt, the system shall delegate approval only to the typed cross-check classifier and shall not provide a manual approval fallback.

**VD-16** When the Orchestrator selects work, the system shall dispatch directly from Beads through `vroom-dispatch-direct` and shall not consume roadmap, dispatch-ledger, deploy-ledger, or prompt-file projections.

**VD-17** When a supervisor evaluates completion, the system shall require evidence that the change is merged, deployed when applicable, and verified before closing its bead.

**VD-18** When a supervisor session is still registered but its pane shows a provider authentication failure for its configured harness, the system shall archive that broken active session before recreating it through the normal bounded restart path.

**VD-19** When the VROOM-SUP-32 authoritative heartbeat observation is missing, unreadable, or has no timestamp for a registered supervisor session, the system shall classify the supervisor as stale rather than dead or alive.

**VD-20** Where event wakes are not selected, the system shall start each supervisor's recurring `/loop` at that role's tick interval and shall send no wake prompt.

**VD-21** Where event wakes are selected, the system shall send no `/loop`, shall reject a fallback interval shorter than any role's tick interval, and shall reject a run that would exit after booting the sessions.

**VD-22** Where event wakes are selected, when a condition that a supervisor's role acts on appears, changes, or a live worker ends, the system shall prompt that supervisor for one tick and name what changed, using identifiers and states only.

**VD-23** Where event wakes are selected, the system shall leave at least the role's tick interval between two wakes of one supervisor, shall keep at most one wake outstanding, and shall repeat a wake that the supervisor's own heartbeat has not acknowledged only after five minutes, doubling that wait after each repeat up to the fallback interval.

**VD-24** Where event wakes are selected, when no wake was due for the fallback interval, the system shall wake the supervisor anyway.

**VD-25** Where event wakes are selected, while ready work that the Orchestrator can place has no worker session, the system shall wake the Orchestrator again after its tick interval and shall double that wait after each such wake, up to the fallback interval.

**VD-26** Where event wakes are selected, when three consecutive attempts to observe a role's conditions fail, the system shall wake that supervisor at its tick interval until an observation succeeds, and shall never treat a failed observation, including one in which AGM reports a worker's status as unknown, as an unchanged one or as an ended worker.

**VD-27** Where event wakes are selected, while a supervisor has acknowledged its last wake, no wake is due, its harness process is verified alive, and its pane on AGM's tmux socket shows no running turn, the system shall refresh the timestamp of its authoritative heartbeat and shall preserve every other field of the record.

**VD-28** Where event wakes are selected, while a wake is due, undelivered, or unacknowledged, the system shall leave the authoritative heartbeat to the supervisor so that an unresponsive supervisor becomes stale to every reader.

**VD-29** Where event wakes are selected, when a supervisor session is recorded as running its own `/loop`, the system shall leave it on that schedule and shall report that once.

**VD-30** Where event wakes are selected, the system shall record in the dispatch trail each delivered, queued, or unconfirmed wake with its reason, each failed wake with its error, and the start of each run of failed observations.

**VD-31** Where event wakes are selected, while AGM's message queue still holds a prompt from the dispatcher for a supervisor, the system shall send that supervisor no wake, and when it cannot read that queue, it shall hold a due wake back until it can or until three consecutive attempts have failed.

**VD-32** Where event wakes are selected, when AGM reports a wake as queued, fails after reporting its delivery, or is cut off before it answers, the system shall treat that wake as outstanding and not as failed.

**VD-33** Where event wakes are selected, when recreating a recorded supervisor session fails, the system shall keep the record, except that it shall drop a record of a `/loop` when AGM does not report that the session still exists.

**VD-34** Where event wakes are selected, when a live supervisor session is absent from the dispatcher's session state, the system shall leave it alone while its heartbeat advances, and shall start waking it once five minutes of health checks show an idle composer and no new heartbeat.

**VD-35** Where event wakes are selected, when the wall clock is set back, the system shall keep counting wake intervals from the corrected time.

Rationale: a tick costs a model turn, and on the clock the mesh spends 2,880 a
day whether or not anything changed. The source of changes is a diff of the
probes the dispatcher already polls. `pkg/eventbus` is in-process only,
`agm-bus` frames address one session and have no publish or subscribe type, and
nothing publishes bead or host-pressure changes, so an event transport would
still need this poll behind it. Event wakes make the dispatcher a single point
of failure for ticking: while it is down, event-driven supervisors stay idle and
their heartbeats go stale, whereas a `/loop` keeps running without it.

**VD-36** When `vroom-dispatch` reads a supervisor's pane, the system shall ask the tmux server that AGM keeps its sessions on, which is `AGM_TMUX_SOCKET` when set and otherwise `~/.agm/agm.sock`.

**VD-37** When the latest entry above a Claude Code supervisor's composer is a turn that ended because its sign-in is missing, expired, revoked, or refused, the system shall classify that supervisor as auth-failed although the composer is visible, and shall not do so once anything newer is shown.

## BDD traceability

- Feature: `agm/test/bdd/features/harness_parity.feature`
- Feature: `agm/test/bdd/features/stall_detection.feature`
- No BDD change, with reason: the stale-observation payload is a deterministic Dispatch adapter projection pinned by `TestStaleSupervisorTrailDetailsIdentifyAuthoritativeRecord`; no process orchestration or user-visible scenario changes.
- No BDD change, with reason: VD-20 to VD-35 are timing and failure-direction rules of one daemon. They are pinned by a clock-injected decision core and by whole cycles against fake probes; the BDD harness has no seam for advancing the dispatcher's clock.
- No BDD change, with reason: VD-36 and VD-37 read one pane; `TestSignedOutSupervisorIsFoundOnAGMsTmuxServer` does so on a real tmux server, which the BDD harness does not start.
- Package tests: `cmd/vroom-dispatch/main_test.go`, `cmd/vroom-dispatch/coverage_test.go`, `cmd/vroom-dispatch/wake_test.go`, `cmd/vroom-dispatch/wake_probe_test.go`, `cmd/vroom-dispatch/wake_mesh_test.go`, `cmd/vroom-dispatch/signed_out_test.go`
