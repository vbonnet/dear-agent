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
build/test checks for discovered code.

Phase documents usually live in a research repository and the code in
another, so for feature, bugfix, refactor, and infrastructure sessions BUILD
first finds the code repository (`build_code.go`, `code_change_gate.go`): the
`Repo:` under `## Code change` in the BUILD deliverable, else the Fail-first
proof's `Repo:`, else the status's `repository` when it is a local directory,
else the session folder, with symbolic links followed so the checks run in the
directory a link names. `resolveBuildCode` makes that choice once for the
code-change check and the fail-first proof alike, and rejects BUILD evidence
whose two sections name different repositories or bases, so the proof cannot
be about another change than the one BUILD builds. It requires nothing uncommitted in that worktree, from
its top and not only in the `Repo:` directory, but prose and the session's own
Wayfinder files, because the checks run on the worktree and its build reads an
ancestor `go.mod` or `go.work`, sibling packages, fixtures and assets; and a
committed change between HEAD and
its merge base with `Base:` or origin's default branch, without counting the
session's own Wayfinder documents, and then runs the build, test, and Gate 9
checks in that repository (`code_change_modules.go`): in the repository for
most changes, and in each nested Go module a change touches, because `go build
./...` from a module's root skips a module below it even when a `go.work` lists
both. The repository stays a target whenever it is a Go module, so a root that
uses a changed nested module through a replace directive or the workspace is
compiled against it. A changed `go.work` selects the modules it lists, since a
root that is only a workspace is no place `go build ./...` can run, and the
members' builds count as building the `go.work` itself. No Go directory outside
a module is ever a Go target: a Go file whose only module would be such a root
selects nothing (its module was removed, say), and a root that is still a
target, for a `Makefile` change or a `No code change:` line, gets a recorded
skip from the build, tests, and Gate 9 that says why. A feature whose targets
are all such roots is rejected with that reason. Without a manifest, Gate 9's
fallback counts only a directory's own files, not a nested module's, so a
manifest-less root with modules below it is not inferred to be Go. A module
under `testdata` is a fixture the go command ignores; its files, a `go.work`
among them, count as the module's that owns the testdata directory. A `go.work` is the last project
marker, so a root `package.json` beside one still builds with npm. Feature, bugfix, and refactor BUILDs also need code
those checks recognise, and a change to source, tests, or a build input such as
`go.mod` (`code_change_paths.go`); Gate 9's `codeFileExtensions` is the one
list of source types both use, so `.tsx` and `.jsx` count to both. A commit that touches only a README is not an
implementation, whatever the repository holds. Which toolchain runs is a
question per directory (`code_toolchain.go`): the build and tests gates and
Gate 9 both take the one the directory's manifest names, Gate 9 falling back to
the most common source extension, and each changed file has the language whose
toolchain reads it (a `Makefile` has none). A feature, bugfix, or refactor
change none of whose files is in a language those commands build where they
run, such as a `web/app.js` beside a root `go.mod`, is rejected; when some of
it is built, the rest is named in the `code-change` stamp, so a Go change
beside a script or web asset still completes and the stamp says what was not
built. C in a Go package counts as built, since cgo compiles it. A Go file
counts as built only in the build directory whose own module holds it, since
`go build ./...` and `go test ./...` stop at a nested `go.mod`; module
selection makes that directory a target. Gate 9 records
a skip for a language it has no commands for (Java, which the build and tests
gates run Maven or Gradle for). Infrastructure, often OpenTofu,
shell, or CI files, needs a change to something other than documentation, and
the build and test gates record their skips. A
`No code change:` line with a reason is the one recorded way out. Research
BUILDs keep running those checks in the session folder.

For a bugfix session BUILD runs each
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
- Paths are contained inside the project directory, with two exceptions,
  because run artifacts usually live outside the repository being changed. The
  fail-first proof may read another local repository, which it clones and
  never writes. BUILD's code checks run the project's own build and test
  commands in that repository, as its author would; Gate 9 keeps its cache in
  the session folder, binds each pass to the directory it verified, its HEAD
  commit and its toolchain (`gateEvidence`), so a commit that changes only a
  fixture or `go.mod` is verified again, and caches nothing while the worktree
  holds an uncommitted build input or when it changed while the commands ran
  (`gateCheckout`); the Git commands they run there only read.
- A declared `Repo` that starts with a dash and a `Base` that is not a branch or
  commit name are refused before any command runs.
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
