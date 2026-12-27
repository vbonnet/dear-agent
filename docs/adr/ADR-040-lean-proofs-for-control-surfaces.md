# ADR-040: Lean proofs for agent control surfaces

Status: Proposed (2026-12-23)

## Context

The merge loop's classifier (`internal/mergeloop.Classify`) is the only code
that keeps a security, governance or control-surface change away from an
autonomous merge. `safe-merge` does not re-check sensitive paths, and branch
protection does not require code-owner review. Tests sample that boundary;
they cannot show it holds for every pull request.

Writing the boundary down as a precise statement found a hole before any
proof did: `gh pr list --json files` reports a renamed file by its new path
alone, so moving a file out of `cmd/safe-merge/` classified green.

Proof assistants have become practical for agents to drive on small, pure
code. The checker is a reviewer an agent cannot talk round, which suits a
repository that wants agents to merge their own routine work.

## Decision

Agent control surfaces may carry a Lean 4 model and proofs under
`verify/<surface>/`, starting with `verify/mergeloop`.

- Go stays the only shipped language. Lean code under `verify/` is never
  built into a binary that runs outside CI.
- The model is tied to the Go code by replaying Go against the Lean
  definitions (`TestLeanGlobVectors`), the approach AWS used for Cedar.
- Each surface's `Statements.lean` defines the claimed condition, states
  the main theorem, and pins what is proved with `#guard_msgs`, including
  `#print axioms`. A pinned name alone is not enough: a weaker definition
  behind the same name would still print the same signature. Those files match
  `verify/**/Statements.lean` in `DefaultSensitiveGlobs`, so a change to a
  claim is a person's merge. Proofs may be rewritten by agents freely.
- A passing proof never loosens a carve-out. It can only block.
- `.github/workflows/lean-proofs.yml` installs a pinned toolchain tarball by
  SHA-256 and is not a required check during the trial.

## Alternatives

- **Property tests only.** Kept as the first rung (gopter is already a
  dependency), but they sample; they do not cover every input.
- **Gobra on the Go code.** Verifies the real code with no model gap, but it
  is research-grade, supports a subset of Go, and needs a Java and Viper
  toolchain. Worth a later trial.
- **Dafny compiled to Go.** Agents do well with Dafny, but the shipped code
  would be generated Go with a Dafny runtime.
- **Rattle.** Anthropic's research preview runs only on x86-64 Linux, has no
  Go interoperability and is not meant for production.

## Consequences

- A reviewer reads two theorem statements, not the proofs.
- The model can drift from the code; the vector replay is what catches it,
  and it covers the glob matcher fully but the classifier only through the
  Go property test.
- Every change under `verify/mergeloop` is a carve-out path, because it sits
  under `**/mergeloop/**`.
- Before the check becomes required, the trial records proof breakage per real
  change and the agent effort to repair it.
