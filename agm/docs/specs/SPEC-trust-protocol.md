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
| `success` | +5 | Task completed correctly |
| `false_completion` | -15 | Claimed done but wasn't |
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

**Output:** `TrustBySubjectResult` — one entry per subject with the number of sessions, the total events and a count per event type, sorted by total events (descending). It reports counts, not a score. Events without a harness or model are grouped as `unknown`. CLI: `agm trust subjects --by <group> [--since <duration>] [--markdown]`. `--markdown` prints a table of sessions and `success`, `false_completion`, `quality_gate_failure` and `escaped_failure` counts per subject, ready for a DEAR retrospective.

Each `TrustEvent` carries optional `harness` and `model` fields, stamped from the session manifest (`model` prefers the statusline-reported model). Archive and GC stamp them directly; `ops.TrustRecord` looks the session up in storage when an `OpContext` with storage is given, and records the event without them otherwise.

### Record Escapes (`ops.TrustRecordEscapes`)

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `Repo` | `string` | yes | GitHub repository, `owner/name` |
| `Escapes` | `[]EscapeRef` | yes | Pull request number, `main` commit and classification for each escape |
| `DryRun` | `bool` | no | Report without writing |

**Output:** `TrustRecordEscapesResult` — the `escaped_failure` events recorded, how many were already recorded, and the pull requests no session named.

Each escape is attributed to the earliest session whose trust events name the same repository and pull request. On archive, a session with a confirmed open pull request records its number and the `origin` repository on the archive event. Later sessions on the same pull request (for example a merge-loop fix-up) are not blamed. An escape already recorded for that session, pull request and `main` commit is skipped, so the operation is idempotent.

Escapes come from the `<!-- ci-escape: pr=N sha=S class=C -->` marker that `pkg/cihealth` writes into the main-health watchdog's incident briefs whenever the introducing pull request is known. Post-merge-only detections get no marker. CLI: `agm trust escapes --repo owner/name [--dry-run]` reads those briefs with `gh`. It reads only the issue body and comments by the issue's author.

### Internal: `RecordTrustEventForSession`

Low-level helper that records events without requiring an `OpContext`; `RecordTrustEventForManifest` does the same and stamps the subject. Archive and GC use the manifest form. Called automatically:
- On archive: `success` (if commits exist) or `false_completion` (if no commits)
- On GC collection: `gc_archived` (informational, score impact = 0)

Other automatic recorders go through `ops.TrustRecord`:
- Quality gates with `RecordTrust` set: `success` when all gates pass, `quality_gate_failure` otherwise
- `agm verify` (`--record-trust`, on by default): `success` when the branch has commits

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
- Quality gates (`ops.RunQualityGates`) and `agm verify` — record `success`/`quality_gate_failure`
- `cmd/agm/trust.go` — CLI subcommands (score, history, record, leaderboard)
- `agm session list --trust`, session summaries and session health — read the score for display and warnings

## Failure Modes

| Scenario | Expected Behavior |
|----------|-------------------|
| Trust directory doesn't exist | Auto-created on first write (`os.MkdirAll`) |
| Session has no trust file | `TrustScore` returns base score (50), `TrustHistory` returns empty list |
| Malformed JSONL line | Skipped during read (no error propagated) |
| Concurrent writes to same file | Safe: append-only with per-write file open/close (no shared file handle) |
| Trust recording fails during archive | Warning logged, archive continues (best-effort) |
| Invalid event type via CLI | Error with list of valid types |

## Invariants

1. **Score is always in [0, 100]** — clamped after computation regardless of event history.
2. **Base score is 50** — new sessions with no events start at 50/100.
3. **Events are append-only** — the JSONL file is only appended to, never rewritten or truncated.
4. **`gc_archived` and `escaped_failure` have zero score impact** — they are audit and evidence markers, not automatic quality judgements.
5. **`false_completion` is the heaviest penalty (-15)** — claiming completion without commits is the most penalized behavior.
6. **Trust recording never blocks operations** — all callers (archive, GC) treat trust failures as best-effort.
7. **Leaderboard includes all sessions with trust data** — no filtering by lifecycle state; archived sessions remain in rankings.

## Known Limitations

- **Per-session score.** Scores are keyed by session name, and most sessions live for one task, so a score rarely builds up evidence; the leaderboard ranks one-off sessions. `agm trust subjects` pools the same events by harness and model instead.
- **Commits stand in for outcomes.** `success` and `false_completion` from archive and `agm verify` record whether the branch has commits, not whether the work held up after merge. `escaped_failure` adds the post-merge signal, but only for pull requests a session had open at archive.
