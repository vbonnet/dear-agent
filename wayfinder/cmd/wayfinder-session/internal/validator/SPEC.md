# Wayfinder validator requirements specification

<!-- Last audited at: 2026-07-17 -->

**Status:** Active
**Scope:** Deterministic start and completion gates.

## EARS requirements

**WFVALID-01** When a phase start is requested, the system shall accept only a named phase and require the nearest preceding non-skipped phase to be complete.

**WFVALID-02** When DESIGN is started, the system shall require bounded `RESEARCH-existing-solutions.md` content with a visible overlap analysis between 0% and 100%, a visible search methodology Markdown heading when reuse is incomplete, and at least 200 words outside comments and code blocks.

**WFVALID-03** When phase completion is requested, the system shall require that phase to be in progress and a substantive canonical deliverable to exist.

**WFVALID-04** When SPEC is completed, the system shall validate strict EARS requirements without a model provider.

**WFVALID-05** When required design or plan review is configured, the system shall apply it to the canonical artifact and preserve deterministic gates.

**WFVALID-06** When a pre-BUILD phase contains modified source code, the system shall reject completion as a phase-boundary violation.

**WFVALID-07** When BUILD is completed, the system shall require implementation evidence and reject placeholder-only claims.

**WFVALID-08** When code verification runs, the system shall contain paths, bound file sizes and execution time, and require successful applicable commands.

**WFVALID-21** When a gate runs an external command, the system shall detach standard input, bound the wall-clock duration such that the bound holds even when a descendant process keeps the output pipes open, and report progress while the command runs.

**WFVALID-22** When a gate's external command ends, the system shall distinguish a command that exceeded its wall-clock bound from one that failed on its own, and shall report an ordinary failure with its own exit status and the end of its captured output.

**WFVALID-23** When a gate's external command exceeds its wall-clock bound on a platform that provides process groups, the system shall terminate the command's descendant processes as well as the process it started; where the platform provides no process groups, the system shall terminate only the direct child and shall not claim descendant termination.

**WFVALID-24** When an interrupt or termination signal reaches the system while a gate's external command runs or is being torn down, the system shall terminate the command and then end with that signal rather than continuing the phase transition.

**WFVALID-25** When a phase produces no code deliverables, the system shall not run the project build and test commands for that phase.

**WFVALID-09** When unresolved clarification markers, required unchecked assumptions, or pending questions exist, the system shall reject completion.

**WFVALID-10** When a skipped phase precedes the requested phase, the system shall gate on the nearest preceding non-skipped phase.

**WFVALID-11** When a provider review is unavailable, the system shall report that boundary without manufacturing a passing result.

**WFVALID-12** When a project without a completed lifecycle state is evaluated for parent completion, the system shall require every canonical non-skipped waypoint to be present and completed.

**WFVALID-13** When BUILD or RETRO completion validates Git state, the system shall allow the current phase artifact to reach the scoped completion commit while rejecting untracked artifacts from earlier phases and untracked BUILD source code.

**WFVALID-14** When `phase_engram_path` is relative, the system shall resolve it against the Wayfinder project directory before hashing while continuing to accept absolute and home-relative paths.

Only exact `~` and `~` followed by a platform path separator are home-relative. Other leading-tilde path components are project-relative.

**WFVALID-15** When a phase after SPEC is completed and the latest SPEC completion recorded a snapshot, the system shall reject completion if any `SPEC-*.md` deliverable was added, removed, or edited since that snapshot.

**WFVALID-16** When a build, test, code-verification, or review gate does not run its command or provider, the system shall record the gate as skipped with a reason instead of counting it as passed, and when a build, test, or code-verification gate runs in a directory other than the repository or in more than one directory, it shall record each directory's outcome, the reason for any directory it skipped, and the number of tests each directory ran.

**WFVALID-17** When an advisory review gate lets a completion through with a result other than PASSED, the system shall record the review as not passed with that result instead of counting it as passed.

**WFVALID-18** When RESEARCH is completed, the system shall apply the RESEARCH content checks and require a `Decision:` line naming reuse, adapt, build, redirect, or delay.

**WFVALID-19** When a phase after RESEARCH is started and the RESEARCH deliverable names a redirect or delay decision, the system shall reject the start.

**WFVALID-20** When BUILD is completed at risk level L or XL, the system shall require a `Rollback` heading in a `BUILD-*.md` deliverable with at least 15 words under it, including its subsections and fenced code blocks, and shall not treat lines inside fenced code blocks as headings.

**WFVALID-26** When BUILD is completed for a bugfix session, the system shall run each test declared under a `Fail-first proof` heading in a `BUILD-*.md` deliverable, and require it and its package to pass on HEAD and the test to fail on the merge base of HEAD and the declared base once HEAD's Go test files are laid over that base.

**WFVALID-27** When HEAD's Go test files stop a declared test's package from building on the base, the system shall retry with only the file that declares the test and changed `testdata` laid over the base.

**WFVALID-28** When a declared test still does not build, is skipped, does not run, or does not finish on the base, the system shall reject completion rather than count that as the test failing.

**WFVALID-29** When a bugfix BUILD waives the fail-first proof, the system shall require a reason of at least eight words, print that reason to standard error, and record the gate as skipped with that reason.

**WFVALID-30** When the fail-first proof runs, the system shall test committed code in a temporary copy of the repository, and leave the declared repository's files, index, refs, and worktree list unchanged, also when that copy lies inside the repository.

**WFVALID-31** When the fail-first proof runs a declared test, the system shall give that run a new copy of the repository, with a clean Git status and no remote, its own temporary directory, and no `go.work` file from outside the copy that the environment names.

**WFVALID-32** When a declared test passes on the base but its package then fails and no other test does, as with a leak check in `TestMain`, the system shall count that as the test failing.

**WFVALID-33** When a declared test fails on the base, the system shall print that run's output, shortened to a fixed limit, to standard error.

**WFVALID-34** When a fail-first test run ends, reaches its time limit, or is interrupted, the system shall stop the processes left in its process group on Unix systems, and remove the temporary copy when the proof ends.

**WFVALID-39** When BUILD is completed for a feature, bugfix, refactor, or infrastructure session, the system shall run the code-change check, the build, test, and code-verification gates, and the fail-first proof in one repository from one base: the repository named by the `Repo` line under a `Code change` heading in a `BUILD-*.md` deliverable, else by the `Repo` line under its `Fail-first proof` heading, else the session's repository when that is a local directory, else the session folder, followed through any symbolic link to the directory it names, and the `Base` either heading names, and shall reject completion when the two headings name different directories as `Repo` or different values as `Base`; the system shall run the build, test, and code-verification gates in the owning project directory, as WFVALID-41 defines it, of each changed code file when that directory is the repository or below it, in the repository when that directory is above it, in each module inside the repository that a changed `go.work` outside any `testdata` directory uses, in the directory of each changed build script no one language owns, such as a `Makefile`, when that directory is in the repository, outside any `testdata` directory below it, and holds a project manifest, and for such a script under a `testdata` directory in that fixture's owning project as WFVALID-41 defines it, and in the repository itself when it is a Go module, is inside a module the go command builds there while another selected directory is built with Go, or holds a manifest for a language another selected directory is built in, never selecting for a Go file a directory in which the go command builds no module, and running in the repository alone when nothing is selected; in a build directory whose language is Go and in which the go command builds no module, because neither it nor a directory above it holds a `go.mod`, as for a root that is only a `go.work`, or because a `go.work` is active there, the one `GOWORK` names when it is set to neither `off` nor `auto`, or else, unless it is `off`, the nearest at or above it, and parses but uses no module that holds it, the build, test, and code-verification gates shall record a skip naming that reason instead of running the go command; in each directory the code-verification gate shall use the toolchain the directory's project manifest names, as the build and test gates do, before falling back to the most common source extension among the directory's own files, not counting those in a Go module nested below it.

**WFVALID-40** When BUILD is completed for a feature, bugfix, refactor, or infrastructure session, the system shall reject completion unless that repository is in a Git worktree in which no path anywhere from the top of the worktree is modified, staged, deleted, or untracked and not ignored, other than documentation outside a `testdata` directory, where a `vendor/modules.txt` is never documentation, and the Wayfinder files of the session folder, and unless at least one path changed between HEAD and its merge base with the declared `Base`, or with origin's default branch when none is declared, not counting the Wayfinder documents in the session folder, whether that folder is given as a relative path or through a symbolic link.

**WFVALID-41** When BUILD is completed for a feature, bugfix, or refactor session none of whose build directories, as WFVALID-39 selects them, holds code that the build and test gates or the code-verification gate run a command for, a Go directory in which the go command builds no module not counting, or whose changed paths include no source or test file those gates recognise and no build input such as `go.mod`, `vendor/modules.txt`, a lock file, or a `Makefile`, or any of whose changed code files is unbuilt, or for an infrastructure session whose changed paths are all documentation, where a file under a `testdata` directory is never documentation, the system shall reject completion instead of recording those gates as skipped, naming for each unbuilt file its owning project directory, or that none holds it, and the builds that ran. A changed code file's owning project directory is the nearest directory at or above it, up to the top of the worktree, that holds a manifest for its language (`go.mod` for Go, a `go.work` or `go.work.sum` belonging to its own directory; `package.json`; `Cargo.toml`; `pyproject.toml`, `setup.py`, `setup.cfg` or a `requirements*.txt`; `pom.xml`, `build.gradle` or `build.gradle.kts`; a `Makefile` or `CMakeLists.txt`), where a C or C++ file in a directory that holds Go source is Go, and a directory with a `testdata` element on its path below the repository WFVALID-39 picks never owns a file, so a file there, in any language, belongs to the nearest project of any language around that `testdata` directory and is checked by that project's language; the file is unbuilt unless the build and test gates or the code-verification gate run a command for its checking language in its owning project directory, or in a directory below it that holds the file, where a Go build does not check a file whose path below that directory, up to any `testdata` directory on it, has a directory or file name beginning with `.` or `_`, which the go command ignores, or a file of a package under a `vendor` directory that its `vendor/modules.txt` does not list, and does check that `vendor/modules.txt`, and except that a `go.work` that still exists outside any `testdata` directory, or a `go.work.sum` beside one, is built only where a Go command runs in a module that `go.work` uses. Any other deleted file is judged by the base commit: its language and owning project directory are those the base commit gives it, and it is unbuilt unless the build and test gates or the code-verification gate run a command for that project's language in that directory, or in a directory below it that held the file, with no exception for names the go command ignores or unlisted vendored packages, since that build shows the rest works without it; when that directory no longer holds a manifest for the language, the nearest directory around the file that holds one now answers for it the same way, and a deleted file that no directory owns any more is not unbuilt.

**WFVALID-42** When BUILD is completed for a research session, or for a session with no project type, the system shall run the build, test, and code-verification gates in the session folder and record any of them that finds nothing to run as skipped.

**WFVALID-43** When a `Code change` section has a `No code change` line, the system shall require a reason of at least eight words and no `Repo` or `Base` line, print that reason to standard error, record the code-change gate as skipped with that reason, and still run the build, test, and code-verification gates in the repository WFVALID-39 picks.

**WFVALID-44** When the code-change check passes, the system shall record the repository, the commit range, the number of changed paths it checked, and, for an infrastructure session, each changed code file that is unbuilt as WFVALID-41 defines it, in the verification stamp.

**WFVALID-45** When a declared `Repo` starts with a dash, or a declared `Base` starts with a character other than a letter, digit, or underscore, the system shall reject completion without running a command with that value.

**WFVALID-46** When the code-verification gate runs in a repository other than the session folder, the system shall keep its cache in the session folder, and shall reuse a cached pass only when the pass was recorded for the same directory, followed through any symbolic link, the same HEAD commit, and the same build directories with the same toolchain in each, shall record a reused pass with each directory's outcome and skip reason as WFVALID-16 records them, and shall neither reuse nor store a pass while the worktree holds an uncommitted path that WFVALID-40 would count, or when that state or HEAD changed while its commands ran.

## Traceability

- Feature: `agm/test/bdd/features/wayfinder_v2_command_guardrails.feature`
- Package tests: `wayfinder/cmd/wayfinder-session/internal/validator/*_test.go`
- Bounded execution (WFVALID-21 to WFVALID-24): `wayfinder/cmd/wayfinder-session/internal/boundedexec/*_test.go`, which declares this SPEC as its owner through `SPEC.owner`
- BUILD code change (WFVALID-39 to WFVALID-46): `code_change_build_test.go` completes BUILD through `CanCompletePhase` with the phase documents and the code in separate temporary Git repositories, and `code_change_gate_test.go` and `code_change_scope_test.go` cover each way the check rejects or records a skip. No BDD change, with reason: the check adds no command or flag, and those tests run the real gates through `git`, `go build`, and `go test`.
- Fail-first proof (WFVALID-26 to WFVALID-34): `fail_first_gate_test.go` and `fail_first_isolation_test.go` run the real gate against temporary Git repositories, and `fail_first_interrupt_test.go` covers WFVALID-21 and WFVALID-24 for it. No BDD change, with reason: the gate adds no command or flag, and those tests already exercise each outcome through `git` and `go test`.
