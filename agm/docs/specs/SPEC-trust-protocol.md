# SPEC: Trust Protocol

> Component: `internal/ops/trust.go`, `cmd/agm/trust.go`

## Purpose

Tracks agent session reliability through a numerical trust score (0-100). Trust events are recorded for each session to build a history of successes and failures. Trust data is stored in per-session JSONL files under `~/.agm/trust/`.

The score is shown to operators (`agm trust`, `agm session list --trust`, session summaries) and raises a session-health warning when it falls below `session_health.trust_score_warning`. No scheduler, delegation or recovery path reads it.

## Interface Contract

### Record Event (`ops.TrustRecord`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `SessionName` | `string` | yes | Target session name |
| `EventType` | `string` | yes | One of the valid event types |
| `Detail` | `string` | no | Optional detail message |

**Output:** `TrustRecordResult` containing the recorded `TrustEvent`.

**Event types and score deltas:**

| Event Type | Delta | Description |
|------------|-------|-------------|
| `success` | +5 | Commits found, quality gates passed, or success recorded manually |
| `false_completion` | -15 | Missing branch or no commits during ordinary verification, no commits found during archive, or a manual report |
| `stall` | -5 | Session stalled |
| `error_loop` | -3 | Stuck in error loop |
| `permission_churn` | -1 | Excessive permission prompts |
| `quality_gate_failure` | -10 | Quality gate check failed |
| `gc_archived` | 0 | Informational: collected by GC (no score impact) |
| `escaped_failure` | 0 | Evidence: a pull request the session opened turned `main` red (no score impact) |

**Error conditions:**
- Empty `SessionName` -> `ErrInvalidInput`
- Invalid `EventType` -> `ErrInvalidInput` with list of valid types
- File I/O failure -> `ErrStorageError`

### Compute Score (`ops.TrustScore`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `SessionName` | `string` | yes | Target session name |

**Output:** `TrustScoreResult`

| Field | Type | Description |
|-------|------|-------------|
| `SessionName` | `string` | Session name |
| `Score` | `int` | Trust score (0-100) |
| `Breakdown` | `[]TrustScoreBreakdown` | Per-event-type counts and deltas |
| `TotalEvents` | `int` | Total events recorded |

**Score computation:** `score = 50 (base) + sum(event_delta * event_count)`, clamped to [0, 100].

### Query History (`ops.TrustHistory`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `SessionName` | `string` | yes | Target session name |

**Output:** `TrustHistoryResult` with ordered list of all `TrustEvent` entries.

### Leaderboard (`ops.TrustLeaderboard`)

**Input:** None.

**Output:** `TrustLeaderboardResult` — all sessions ranked by trust score (descending).

### By Subject (`ops.TrustBySubject`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `By` | `string` | no | `harness`, `model` or `harness-model` (default) |
| `Since` | `time.Time` | no | Keep only events at or after this time |

**Output:** `TrustBySubjectResult` — one entry per subject with the number of sessions, the total events and a count per event type, sorted by total events (descending). It reports counts, not a score. Sessions are counted by the session ID on each event; events from before IDs were recorded count as one session per log. Events without a harness or model are grouped as `unknown`. A session log that cannot be read in full is listed under `Incomplete` with its error; the events read before the failure still count, so the counts are a lower bound. CLI: `agm trust subjects --by <group> [--since <duration>] [--markdown]`. `--since` must not be negative (0 means all events; an event exactly at the cutoff counts). `--markdown` prints Markdown whatever the output mode, including the agent-mode JSON default when stdout is not a terminal: a table of sessions and `success`, `false_completion`, `quality_gate_failure` and `escaped_failure` counts per subject, ready for a DEAR retrospective, with a lower-bound note when any log was incomplete.

Each `TrustEvent` carries optional `harness` and `model` fields, stamped from the session manifest. `model` is the model ID the session's statusline file reports, when there is one, and the requested model otherwise, resolved to its full ID with `agent.ResolveModelFullName` so an alias and its full ID count as one model. Archive and GC stamp them directly; `ops.TrustRecord` resolves the session by `session_id` when the caller gives one (as `agm verify` and its quality gates do, since they hold the manifest), otherwise by ID, name or UUID, when an `OpContext` with storage is given, and records the event without them otherwise. Its result's `attribution` says which: `resolved`, `no_storage`, `not_found` (storage has no such session), `lookup_failed` (storage could not answer, with `attribution_error`) or `model_unverified` (the session's statusline file exists but could not be read, so the event has the harness but no model; also with `attribution_error`); the CLI warns on the last three, for `agm verify --quality-gate` too, whose result carries the recorded event and its attribution as `trust`, or why nothing was recorded as `trust_error`. Archive and GC log the same statusline failure as a warning. Events also carry the session's ID, because an archived session's name can be reused and one log can then hold two sessions; an ID the caller supplies is kept even when the lookup cannot confirm it. `agm trust record` and `agm verify` pass storage; if `agm trust record` cannot open it, it warns and records the event without a subject.

### Record Escapes (`ops.TrustRecordEscapes`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `Repo` | `string` | yes | GitHub repository, `owner/name` |
| `Escapes` | `[]EscapeRef` | yes | Pull request number, `main` commit and classification for each escape |
| `DryRun` | `bool` | no | Report without writing |

**Output:** `TrustRecordEscapesResult` — the `escaped_failure` events recorded, how many were already recorded, and the pull requests no session named.

Before importing or simulating a batch, `TrustRecordEscapes` checks every entry. The pull request number must be positive and the main commit must be a nonempty hexadecimal string. An invalid key rejects the entire batch before any events are recorded.

Each escape is attributed to the earliest session whose trust events name the same repository (compared without regard to case, as GitHub does) and pull request. On archive, a session with a confirmed open pull request records its number and the repository that `gh` resolved it in (so `GH_REPO` and a fork's upstream are respected, not `origin`) on the archive event. If that repository cannot be determined, no pull request is recorded. Later sessions on the same pull request (for example a merge-loop fix-up) are not blamed. An escape already recorded for that session, pull request and `main` commit is skipped, so the operation is idempotent. Imports hold a lock file in the trust directory across reading, checking and appending, so overlapping imports cannot record the same escape twice. If any trust log cannot be read in full, the operation fails and records nothing, because the missing events could hide the opening session or an escape already recorded.

Escapes come from the `<!-- ci-escape: pr=N sha=S class=C -->` marker that `pkg/cihealth` writes into the main-health watchdog's incident briefs whenever the introducing pull request is known. Post-merge-only detections get no marker. CLI: `agm trust escapes --repo owner/name [--watchdog-author login] [--dry-run]` reads those briefs with `gh`. It reads only issues opened by the watchdog's login (`github-actions[bot]` by default), and only their body and that login's comments, since anyone can open an issue with a matching title. `--repo` must be a canonical `owner/name`. If GitHub's search returns partial results, more briefs than it can return, or an issue has more comments than the command will page through, it fails instead of importing part of the evidence.

### Internal: `RecordTrustEventForSession`

Low-level helper that records events without requiring an `OpContext`; `RecordTrustEventForManifest` does the same and stamps the subject. Archive and GC use the manifest form. Called automatically:
- On archive: `success` (if commits exist) or `false_completion` (if no commits)
- On GC collection: `gc_archived` (informational, score impact = 0)

### Verification and quality gates

`agm verify` records trust by default. Set `--record-trust=false` to disable recording for the verification itself. The two modes use `ops.TrustRecord` for different signals.

| Mode | Condition | Event |
|------|-----------|-------|
| Ordinary `agm verify` | Branch has commits relative to main | `success` |
| Ordinary `agm verify` | Branch is missing or has no commits relative to main | `false_completion` |
| `agm verify --quality-gate` | All configured gates pass | `success` |
| `agm verify --quality-gate` | Branch is missing or a gate fails | `quality_gate_failure` |

A configuration or Git error can stop verification before it records an event. Direct callers of `ops.RunQualityGates` opt into recording gate results with `RecordTrust`.

`stall`, `error_loop` and `permission_churn` are recorded only through `agm trust record`; no detector writes them today.

## SLOs

| Metric | Target | Source |
|--------|--------|--------|
| Base trust score | 50 | `trustBaseScore = 50` |
| Min trust score | 0 | `trustMinScore = 0` |
| Max trust score | 100 | `trustMaxScore = 100` |
| Score delta range | -15 to +5 | `trustEventDeltas` map |

## Dependencies

### Depends on
- Filesystem — JSONL files at `~/.agm/trust/<session-name>.jsonl`
- `encoding/json` — event serialization

### Depended on by
- Session archive (`ops.ArchiveSession`) — records `success`/`false_completion` on archive
- Session GC (`ops.GC`) — records `gc_archived` on collection
- Ordinary `agm verify` records `success` or `false_completion`
- Quality gates (`ops.RunQualityGates`, including `agm verify --quality-gate`) report `success` or `quality_gate_failure`
- `cmd/agm/trust.go` — CLI subcommands (score, history, record, leaderboard, subjects, escapes)
- `agm session list --trust`, session summaries and session health — read the score for display and warnings

## Failure Modes

| Scenario | Expected Behavior |
|----------|-------------------|
| Trust directory doesn't exist | Auto-created on first write (`os.MkdirAll`) |
| Session has no trust file | `TrustScore` returns base score (50), `TrustHistory` returns empty list |
| Malformed JSONL line or missing event type | Score, history and leaderboard skip the row silently. The subjects report counts valid events on both sides of a bad row, lists the log in `incomplete` in JSON and warns in text output that the counts are lower bounds. |
| Escape import encounters a malformed event or a read error | Both a dry run and an import fail before recording any escapes. A missing event could change attribution or hide an earlier import. |
| Concurrent writes to same file | Safe: append-only with per-write file open/close (no shared file handle) |
| Trust recording fails during archive | Warning logged, archive continues (best-effort) |
| Trust recording fails during a quality-gate run | Run result unchanged; `trust_error` says why and `agm verify --quality-gate` warns |
| Invalid event type via CLI | Error with list of valid types |

## Invariants

1. **Score is always in [0, 100]** — clamped after computation regardless of event history.
2. **Base score is 50** — new sessions with no events start at 50/100.
3. **Events are append-only** — the JSONL file is only appended to, never rewritten or truncated.
4. **`gc_archived` and `escaped_failure` have zero score impact** — they are audit and evidence markers, not automatic quality judgements.
5. **`false_completion` is the heaviest penalty (-15)** — claiming completion without commits is the most penalized behavior.
6. **Automatic recording is best-effort.** A failure to write a trust event does not change the result of archive, GC, `agm verify` or `ops.RunQualityGates`.
7. **Leaderboard includes all sessions with trust data** — no filtering by lifecycle state; archived sessions remain in rankings.

## Known Limitations

- **Per-session subject.** Scores are keyed by session name. A previously unused session name starts at the base score even when another session ran the same model. `agm trust subjects` pools the same events by harness and model instead.
- **Commits stand in for outcomes.** Archive and ordinary `agm verify` use branch commits as evidence. A `success` entry from either path cannot establish that the change held up after merge. `escaped_failure` adds the post-merge signal, but only for pull requests a session had open at archive.
