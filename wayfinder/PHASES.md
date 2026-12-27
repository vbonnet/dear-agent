# Wayfinder phases

Wayfinder has one active phase sequence.

| # | Phase | Purpose | Typical artifact |
|---:|---|---|---|
| 1 | CHARTER | Bound the objective, scope, constraints, and success conditions | `CHARTER-charter.md` |
| 2 | PROBLEM | Establish evidence, users, impact, and the problem boundary | `PROBLEM-statement.md` |
| 3 | RESEARCH | Search existing solutions and decide whether to reuse, adapt, build, redirect, or delay | `RESEARCH-existing-solutions.md` |
| 4 | DESIGN | Define architecture, seams, invariants, and trade-offs | `DESIGN-architecture.md` |
| 5 | SPEC | State observable requirements and acceptance criteria | `SPEC-solution-requirements.md` |
| 6 | PLAN | Order implementation and verification work | `PLAN-design.md` |
| 7 | SETUP | Prepare the workspace and task breakdown | `SETUP-plan.md` |
| 8 | BUILD | Implement and record reproducible validation and delivery evidence | `BUILD-evidence.md` |
| 9 | RETRO | Record outcomes, deviations, lessons, and remaining work | `RETRO-retrospective.md` |

RESEARCH ends with a `Decision:` line. `reuse`, `adapt` and `build` continue
the session. `redirect` means another approach fits better (plain code, an
existing tool, no agent) and `delay` means the work is not ready (access,
data, or an owner is missing); both stop the session before DESIGN or BUILD.
Weigh whether the work would survive the next model generation before
choosing `build`.

At risk level L or XL, BUILD evidence must also include a `## Rollback`
section: how to undo the change, and the observable signal that should
trigger it, specific enough to act on without a meeting.

For a `feature`, `bugfix`, `refactor` or `infrastructure` project, BUILD is
checked against the code, not the session folder. Phase documents usually live
in a research repository, so say where the code is in a `## Code change`
section:

- `Repo:` path to the worktree that holds the change (default: the Fail-first
  proof's `Repo:`, then the session's `repository` when it is a local
  directory, then the session folder);
- `Base:` the branch or commit the change starts from (default: origin's
  default branch; with no `origin`, name it).

Completing BUILD requires that worktree, from its top, to have nothing
uncommitted or untracked but documentation and the session's own Wayfinder
files, since the checks run on the worktree and must build what was committed
(an ancestor `go.mod`, a sibling package or a test fixture changes the build as
much as the `Repo:` directory does), and at least one committed
change between HEAD and its merge base with `Base:`; this
session's own Wayfinder documents do not count. The build, test and Gate 9
checks then run in the owning project of each changed code file (defined
below), or in `Repo:` when that project is above it, in each module a changed
`go.work` uses, in the directory of a changed `Makefile` that is a project,
and in `Repo:` when it is a Go module, inside one while a Go project changed,
or a project of a language one of those is built in, for its consumers, each
with the
toolchain its own manifest names, and never as Go where the go command builds
no module (a root that is only a `go.work`, or a directory outside every
module the active `go.work` uses); the
stamp records each directory's result, and the `code-change` entry of the verification stamp
names the worktree and the commit range. A feature, bugfix or refactor change
must also be in a project those checks recognise (Go, JavaScript, TypeScript
including `.jsx` and `.tsx`, Python, Rust or Java) and touch its source, tests or a build file such as
`go.mod` or a lock file; documentation alone is not a code change. Each
changed code file belongs to its owning project: the nearest directory at or
above it with a manifest for its language (`go.mod`, `package.json`,
`Cargo.toml`, `pyproject.toml`, `setup.py`, `setup.cfg` or `requirements*.txt`,
`pom.xml` or `build.gradle`, a `Makefile` or `CMakeLists.txt`; C beside Go
source is Go's, and a file under a `testdata` directory below `Repo:`, in any
language, belongs to the project around that directory). Go never builds a
file under a name beginning with `.` or `_`, or a vendored package that
`vendor/modules.txt` does not list. A file counts as built only when the
checks ran a build of its language in that directory, or in `Repo:` when
`Repo:` is inside it, which the selection above makes the case for every file
some project holds and some toolchain builds. While any changed code file is
not built, such as a C file no `Makefile` holds or a Go file outside every
module the workspace uses, a feature, bugfix or refactor BUILD is rejected
with the file and its project named. An infrastructure BUILD names those files in the stamp instead.
Infrastructure needs a change to something other than documentation. When a
project of these types changes no code, a `No code change: <reason>` line of at
least eight words replaces the others and is recorded as a skip. Research
projects keep the old checks.

For a `bugfix` project, BUILD evidence must also show that the fix fixes
something, in a `## Fail-first proof` section:

- `Repo:` path to the worktree that holds the fix (default: the `## Code change`
  section's `Repo:`, then the session's repository);
- `Base:` a branch or commit without the fix (default: the `## Code change`
  section's `Base:`, then origin's default branch);
- `Test:` a `./package` and a `TestName`, once per test.

The proof and the `## Code change` checks use one repository and one base. If
both sections name a `Repo:` or a `Base:`, they must name the same one, or
BUILD is rejected; naming them once, under `## Code change`, is simplest.

Completing BUILD runs each test itself, on a new copy of the committed code: it
must fail without the fix and pass with it, and the failure is printed. A
`go.work` file or a replaced module outside the commit is not there. A test that
does not build without the fix proves nothing, so reach the bug through code
that already existed, in a test file that uses nothing the fix added. When no Go
test can show the bug, a `Waived: <reason>` line replaces the others.

The generic deliverable rule is `<PHASE>-*.md`. Some gates require the exact
names above. `SETUP` may be skipped only when the session was started with
`--skip-roadmap`.

The phase order is declared in
`wayfinder/cmd/wayfinder-session/internal/status/types_v2.go` and exposed by
`status.AllPhases()`. Normal commands reject missing or unsupported schema
versions; there is no runtime compatibility path.
