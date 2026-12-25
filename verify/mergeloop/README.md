# verify/mergeloop

<!-- Last audited at: 2026-12-23 -->

A Lean 4 model of the merge loop's classifier and a proof of its carve-out
boundary, MLP-20 in [`internal/mergeloop/SPEC.md`](../../internal/mergeloop/SPEC.md).
See [ADR-040](../../docs/adr/ADR-040-lean-proofs-for-control-surfaces.md).

| File | Owner | What it holds |
| --- | --- | --- |
| `MergeLoop/Glob.lean` | agents | Reference glob semantics for `DefaultSensitiveGlobs` |
| `MergeLoop/Classify.lean` | agents | Model of `Policy.Classify` |
| `MergeLoop/Proofs.lean` | agents | Proofs |
| `MergeLoop/Statements.lean` | a person | The carve-out condition, the main theorem's statement, pinned statements and axiom lists |
| `Main.lean` | agents | `globcheck`, the reference matcher the Go test replays |

## What is proved

- `green_implies_carveOutClear`: a PR the model classifies green has no block
  label, a complete and readable file list, no changed path matching a
  sensitive glob, no changes-requested review, and is not a draft.
- `dir_glob_covers`: a pattern `dir/**` with a literal `dir` matches `dir` and
  every path under it.

## What ties the model to the Go code

- `TestLeanGlobVectors` replays `matchGlob` against `globcheck` on every
  pattern and path up to three segments over a small alphabet, plus every
  default glob against carve-out sample paths.
- `TestClassifyGreenImpliesCarveOutClear` checks MLP-20 on the Go classifier
  with property-based tests. The classifier itself is not replayed against the
  model yet.

## Run it

```bash
cd verify/mergeloop
lake build
MERGELOOP_LEAN_GLOBCHECK=$PWD/.lake/build/bin/globcheck \
  GOWORK=off go test ../../internal/mergeloop/ -run TestLeanGlobVectors -v
```

The toolchain is pinned in `lean-toolchain`; CI installs the same release by
SHA-256 (`.github/workflows/lean-proofs.yml`).
