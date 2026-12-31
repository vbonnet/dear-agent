# Wayfinder validator architecture

<!-- Last audited at: 2026-07-17 -->

The validator is the deterministic transition boundary for canonical Wayfinder
status. It does not execute a simulated workflow or manufacture successful
review, test, deployment, or monitoring outcomes.

## Start gates

`CanStartPhase` checks:

1. the named phase exists;
2. it is not already active or complete;
3. the nearest preceding non-skipped phase is complete;
4. DESIGN has bounded, substantive RESEARCH evidence.

## Completion gates

`CanCompletePhase` checks, in order:

1. the phase exists and is in progress;
2. a `<PHASE>-*.md` deliverable exists and is substantive;
3. methodology freshness, pending questions, and phase boundaries;
4. git claims, compilation, child projects, and phase-specific gates;
5. document quality and code-deliverable verification where applicable.

SPEC uses a deterministic strict-EARS parser. PLAN uses the architecture review
adapter when configured. Document review removes one canonical leading YAML
frontmatter block before checking the Markdown body; a malformed leading block
fails closed. BUILD rejects placeholder-only evidence and runs bounded
build/test checks for discovered code. For a bugfix session it runs each
declared test in temporary clones of the declared repository, on HEAD and on
the base with HEAD's test files, and accepts only a pass and a fail. Every run
gets a new clone and temporary directory, so none can influence the next. The
deliverable names the test; it is never read as evidence of a result.
Methodology hashing keeps the portable `phase_engram_path` representation in
frontmatter and resolves relative values against the project directory only at
the validation seam; absolute and `~/` values remain compatible. Home-relative
recognition is boundary-aware: exact `~` and `~` followed by a platform path
separator expand to the home directory, while other leading-tilde components
remain project-relative.

## Multi-persona review backends

The SPEC, PLAN, SETUP and BUILD gates collect one vote per required persona.
`WAYFINDER_REVIEW_BACKEND` selects where the votes come from:

- unset or `multi-persona-review`: the external `multi-persona-review` CLI,
  used only when `ANTHROPIC_API_KEY` or Vertex AI is configured; otherwise
  the gate is skipped with a hint naming the opt-in below.
- `claude-cli`: one `claude -p` call per persona through
  `pkg/llm/claudecli`, on the login Claude Code already has, with a JSON
  Schema for the review. `WAYFINDER_REVIEW_MODEL` (default `sonnet`) and
  `WAYFINDER_REVIEW_EFFORT` (default `medium`) tune it.

A missing API key never selects `claude-cli` on its own, because that would
spend subscription quota and turn the blocking PLAN gate on without consent.
Both backends feed `deriveVote`, so an empty or failed review stays a
non-approving vote.

`ValidateGate` prints one line when reviews start and bounds all of a gate's
reviews with a 15-minute context. SIGINT and SIGTERM cancel that context, so
the reviews' CLI processes stop and completion fails instead of passing on
missing votes. A usage-limit error from one persona cancels the rest. An
advisory gate with no completed review prints a CONDITIONAL warning.

The deliverable is written by the agent the gate checks, so the claude-cli
prompt treats it as untrusted: it sits between delimiters carrying a fresh
random nonce (look-alike delimiters in it are replaced, and a deliverable
containing the nonce is refused), and the review schema requires an
`embedded_instructions` answer. `true` adds a CRITICAL finding before
`deriveVote`; a missing answer fails the review. The system prompt starts
with `review.AntiSycophancyClause`.

## Trust boundaries

- Files are size-bounded before parsing.
- Paths are contained inside the project directory. The fail-first proof is the
  exception: run artifacts usually live outside the repository being fixed, so
  it may read another local repository, which it clones and never writes.
- External commands use fixed argument construction and timeouts.
- Provider-backed reviews supplement deterministic checks; they do not replace
  phase ordering or artifact validation.
- Missing or malformed active status is an error, not implicit success.

## Extension rule

Add a gate only for an observable phase invariant. Put its behavior in
`SPEC-solution-requirements.md`, implement it as a focused function, and cover both accept and
reject paths. Do not add prose-only thresholds or a second state machine.

## Verification

```sh
go test ./wayfinder/cmd/wayfinder-session/internal/validator
go test ./agm/test/bdd -run TestFeatures
```
