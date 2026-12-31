---
name: code-health-budget
description: Use BEFORE opening a pull request that adds or changes Go functions, and whenever you are about to ship a new package, a branchy function, or code you have not written a test for. Gives the repository's complexity-against-coverage budget and which gate already owns which check, so you do not duplicate one or skip one. Trigger on "open a PR", "ready to push this up", "add a new package", "this function is getting complicated", "do I need a test for this", or any diff that adds control flow.
---

# Complexity you do not test is the debt

Measure the branch before opening the PR:

```bash
go run ./tools/crap-lint -base origin/main -head HEAD
```

It scores every function your diff changed and prints a one-line summary:
`clean: ...` when nothing is flagged, or `not measured: ...` when it could not
measure anything. Run it from a checkout that is at your head commit with no
uncommitted or untracked changes; it refuses to score otherwise rather than
report coverage from one tree against line numbers from another.

## The budget

**CRAP = complexity^2 * (1 - coverage)^3 + complexity.**

At full coverage the score is just the complexity, so a score of 6 means six
fully-tested paths. Two numbers matter:

- **6 is the target** for agent-written code (Uncle Bob's figure: 4 for humans,
  raised to 6 for agents because they hold more branching context reliably).
- **30 is where CI starts naming your function individually.** That is Crap4j's
  own default and exists to keep the comment short enough to read. It is a
  ceiling, not a target. A function at 29 is five times over budget and one
  point under the alarm.

For intuition: a function with complexity 8 and no tests scores 72. The same
function at 70% coverage scores 9.7. At full coverage, 8. Most of the drop
comes from the first tests you write, because the uncovered fraction is cubed.

## What each gate already owns

Do not hand-roll a check that already has an owner. One rule, one home.

| Concern | Owner | Posture |
|---|---|---|
| Discarded error returns | `errcheck` in `.golangci.yml`, `check-blank: true` | Hard fail on new occurrences |
| Raw cyclomatic complexity over 15 | `gocyclo` in `.golangci.yml` | Hard fail on new occurrences |
| Result of `append` never used | `staticcheck` SA4010 | Hard fail; enabled in the active `.golangci.yml` configuration |
| Packages shipping no `_test.go` at all | `zero-test` scan in `cmd/structural-health` | Baselined ratchet |
| Complexity that no test exercises | `tools/crap-lint` | Advisory comment only |

Both golangci-lint checks run with `new-from-merge-base: origin/main`, so they
are already scoped to your diff — for a PR against `main`. This workflow also
runs against `develop` (`.github/workflows/pr-size-scope.yml`), and the lint
base does not follow the PR's actual target, so a `develop`-targeted PR sees
every finding `develop` already differs from `main` by, not just this PR's own
changes.

## Why this is not cosmetic

Evidence this budget exists, from the CRAP audit in engram-research PR #354:

`agm/cmd/agm-bus` measured **0.0% coverage** with `cmdServe` at **CRAP 2162**,
more than seven times the next-worst function in the repository. The package
was not untested. It had four tests. They built the binary and exec'd it, so
every statement they exercised ran in a subprocess and counted for nothing, and
the zero-test scan saw test files and stayed quiet. Nothing in CI could see it.

The same audit found `staticcheck` SA4010 disabled in `.golangci.yml` behind the
comment "Disable unused append check", suppressed years earlier while trimming
the linter set "to a passing baseline". That suppression has since been removed
and SA4010 is an active gate. The violation it was hiding was a real bug: an
adapter parsed an imported conversation and dropped it.

Both are the same failure. A gate that cannot see a thing reports safety that
does not exist, and that reads exactly like safety that does.

## Reading the CI comment

The signal posts into the existing size-and-scope comment. Its CRAP verdict is
**advisory**: it never fails a check and never blocks a merge. The workflow's
separate gocyclo parity verification is a hard gate.

When it names a function, you have three honest answers:

1. **Add tests for the uncovered branches.** Usually right, usually cheap.
2. **Split the function** until each part is simple enough to be obviously
   right. Right when the complexity is the actual problem.
3. **Say the code is covered by a harness the signal cannot run** and move on.
   Legitimate here: packages needing a live tmux socket, a Dolt server, or a
   container runtime genuinely cannot be measured in that job.

Answer 3 is legitimate and also the easy way out. If you reach for it, say
which harness covers the code. If nothing does, it is answer 1.

## Making a subprocess-tested command countable

If your command's only tests exec the built binary, coverage will read 0% no
matter how thorough they are. Split the entry point so the work is reachable
in-process:

- Parse flags into an options struct.
- Build the object graph in one function that starts nothing.
- Take a `context.Context` for the run loop instead of installing signal
  handlers inside it.
- Keep the subprocess tests. They are the only cover for `main`'s dispatch and
  for real signal delivery.

`agm/cmd/agm-bus` went 0.0% to 75.3% this way, with the entry point's
complexity dropping from 46 to 4 and no behavior change.

## Put state checks where they can prove something

Start with the invalid call or state combination and name the package that
owns the rule. If the package controls the order, prefer a transition that
returns a different type over a flag the caller must remember to check. For
example, a function that requires a `VerifiedResult` should not accept an
`Attempt`. Keep the representation private and account for the zero value;
Go allows callers to create a zero value of an exported type. Verify a small
valid example compiles and that substituting the wrong-stage value fails to
compile. Do not add stage types when the caller has no ordering decision to
make.

A named string or number distinguishes domains, not valid values. Parse CLI,
provider, and persisted data at the seam using the owning package's parser.
[Session outcomes](../../../agm/internal/manifest/lifecycle.go) reject
unknown nonempty values but preserve the legacy empty value.
[Workflow run states](../../../pkg/workflow/run_state.go) reject empty
persisted states while allowing an empty query filter. Test both a rejected
value and any supported legacy or transport-specific value.

A typed snapshot does not make the world stop changing.
[Sandbox path resolution](../../../agm/cmd/agm/new_sandbox.go) requires a
[runtime authority](../../../agm/internal/config/runtime_authority.go), not
a raw config or path. The zero authority is unusable, and projecting a
retained path still revalidates it. Test that runtime check separately from
what the compiler can prove.

## Verify before you open the PR

1. Run the lens from a checkout at your head commit:

   ```bash
   go run ./tools/crap-lint -base origin/main -head HEAD
   ```

2. If it prints `clean:` with nothing after it, you are done. Check the second
   number it reports: how many of your changed functions are at or under 6.
   Raising it is the goal even when nothing is over 30.

   If it prints `clean: ...; N package(s) unmeasured (...)`, you are not done.
   Part of your diff was scored and part was not measured at all, and step 4
   applies to the unmeasured part.

   If it prints `not measured:`, nothing was checked; fix what it names and
   re-run.

3. If it names a function, pick one of the three answers above and act on it.
   Re-run until it is clean, or until the remaining entries are ones you can
   name a covering harness for.

4. If it says coverage could not be collected for a package, that is a
   measurement gap and not a pass. Say in the PR description which harness
   covers that code.

5. For anything you newly covered, confirm the test actually bites: gut the
   function body, re-run the package tests, and check they fail. A test that
   passes against an empty body raised the coverage number and nothing else.
   Restore the body afterwards.

The signal is advisory and cannot block a merge, so nothing forces step 5.
That is exactly why it is on you.

## References

- `internal/craplens`: the analysis, and `internal/craplens/SPEC.md` for its contract.
- `tools/crap-lint`: the command wrapper, and `--help` for its flags.
- `.github/workflows/pr-size-scope.yml`: the job that runs it and posts the comment.
- `REVIEW.md` section 3: why this is advisory and not an escalation trigger.
- `.golangci.yml`: the `errcheck`, `gocyclo`, and `staticcheck` settings this
  skill defers to.
- Alberto Savoia, Crap4j (2007): the origin of the formula and the default of 30.
