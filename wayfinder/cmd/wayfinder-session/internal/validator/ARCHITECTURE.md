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
reject paths. Run it through `GateLedger.run` under its own name. Do not add prose-only thresholds or a second state machine.

## Measuring a gate

`gate_ablation_test.go` runs labeled projects through whole transitions with
every gate on, then repeats each rejected one with only the rejecting gate off.
The table it prints shows, per gate, what nothing else stops, what another gate
also stops, what gets through, and which sound projects are refused:

```sh
go test ./wayfinder/cmd/wayfinder-session/internal/validator -run TestGateAblation -v
```

A label records what the gates do today, so a gate that gets better or worse
fails the test until its label is updated. Labels are written by hand, never
asked of the gate, and a caught project also names words from its rejection, so
it can't pass by being refused for another reason. A new gate needs a labeled
defect.
The labels are examples, not a sample: they show what a gate can and cannot
stop, not how often that defect occurs.

Gates run through `GateLedger.run`, which skips the one named in the ledger's
`switchedOff` field. Only this package's tests can set it, and the verification
stamp then starts with `gate-off=<gate>`. Three things cannot be switched off
even there: the phase-order rules, the phase and status checks in front of each
completion, and the persona review, whose blocking PLAN tier includes the
security reviewer.

## Verification

```sh
go test ./wayfinder/cmd/wayfinder-session/internal/validator
go test ./agm/test/bdd -run TestFeatures
```
