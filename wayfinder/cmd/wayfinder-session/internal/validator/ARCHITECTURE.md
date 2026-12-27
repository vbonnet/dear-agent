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
checks where the change is built (`code_change_modules.go`), by the same rule
that decides what counts as built (below): in each changed code file's owning
project, or in the repository when that project is above it, as when `Repo`
is a package inside a module. A nested Go module or Rust crate a change
touches is thus built in its own directory, because `go build ./...` and
`cargo build` from the root do not build it. The repository stays a target
whenever it is a Go module, a directory inside a module when a selected
directory is built with Go, or a project of a language a selected directory is
built in, so a root that uses a changed nested module or crate, through a
replace directive, the workspace or a path dependency, is compiled against it.
A changed `Makefile`, which no one language owns, selects its own directory
when that directory is a project, or under `testdata` the fixture's owning
project, as a fixture's code does. A changed
`go.work` selects the modules it uses, since a root that is only a workspace is
no place `go build ./...` can run, and the members' builds count as building
the `go.work` itself. No directory where the go command builds no module is
ever a Go target (`goWithoutModule`): one with no `go.mod` at or above it, or,
with a `go.work` active there (the file `GOWORK` names, else, with `GOWORK`
unset or `auto`, the nearest `go.work` above),
one in no module that `go.work` uses; a `go.work` the go command cannot
parse excludes nothing, so the build runs and reports it. A deleted `go.work`
belongs to the module around it, whose build shows it is not needed; a deleted
`go.work.sum` beside a `go.work` that stays is built by that workspace's
members. A Go file whose project is such a
directory selects nothing and stays unbuilt, a deleted one of a removed module
needs no build, and a directory that is still a target, for a `Makefile`
change or a `No code change:` line, gets a recorded skip from the build,
tests, and Gate 9 that says why. A feature whose targets are all such
directories is rejected with that reason. Without a manifest, Gate 9's
fallback counts only a directory's own files, not a nested module's, so a
manifest-less root with modules below it is not inferred to be Go. A Cargo
workspace member's artifacts are found in the workspace root's `target/`. A `go.work` is the last project
marker, so a root `package.json` beside one still builds with npm. Feature, bugfix, and refactor BUILDs also need code
those checks recognise, and a change to source, tests, or a build input such as
`go.mod` (`code_change_paths.go`); Gate 9's `codeFileExtensions` is the one
list of source types both use, so `.tsx` and `.jsx` count to both. A commit that touches only a README is not an
implementation, whatever the repository holds. Which toolchain runs is a
question per directory (`code_toolchain.go`): the build and tests gates and
Gate 9 both take the one the directory's manifest names, Gate 9 falling back to
the most common source extension, and each changed file has the language whose
toolchain reads it (a `Makefile` has none; C in a directory with Go source is
Go's, since cgo compiles it). One rule then decides whether a changed file was
checked: its owning project is the nearest directory at or above it, up to the
worktree's top, with a manifest for its language (`owningProject`), a
directory under a `testdata` element below `Repo` being a fixture whose
files, in any language, belong to the project around it; the file is checked only when a build of its language ran
in that directory, or in a directory below it that holds the file, as `Repo`
inside a module is, and a Go build never checks a file under a name beginning
with `.` or `_`, or in a vendored package `vendor/modules.txt` does not list,
which `./...` skips, even inside a `testdata` directory below such a name
(`goIgnores`). `vendor/modules.txt` is itself a Go build input, in the change,
the clean-worktree check and Gate 9's input hash. A deleted file is judged by
the project that held it in the base commit (`code_change_removed.go`): it
counts as built when that project, or, if it is gone, the nearest surviving
one around it, is built, since that build shows the rest works without it; the
worktree alone would call a removed cgo file C++ and a removed vendored
package unlisted. A feature, bugfix, or refactor change with any unchecked
code file is rejected, naming each file, its project, and the builds that did
run; infrastructure names them in the `code-change` stamp. Judging every file
this way replaces the earlier special cases (nested Go modules, cgo, testdata
fixtures, "partly built passes"): a nested module or crate is a project of its
own, and a change beside a built one no longer passes unbuilt. Gate 9 records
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
