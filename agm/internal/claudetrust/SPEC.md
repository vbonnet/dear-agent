# Claude Sandbox Trust Specification

<!-- Last audited at: 2026-12-24 -->

## Purpose

`claudetrust` lets an unattended Claude Code session start in a new AGM
sandbox without stopping at the "Do you trust this folder?" dialog or the
project MCP approval prompt. Claude Code keys both by exact absolute path in its
global config, and every AGM sandbox is a new path, so AGM records trust for the
one sandbox it just created and removes it when that sandbox is reaped.

The path is the one Claude Code looks up, not the one AGM launches it in.
Symlinks are resolved: the APFS provider launches sessions under `merged`, a
symlink to `upper`. Inside a Git repository the project is the repository root,
even when the session starts in a subdirectory.

## EARS Requirements

**CLAUDE-TRUST-01** When AGM creates a sandboxed Claude Code session, the system shall mark exactly the project Claude Code sees for that sandbox's working directory (the enclosing Git repository's root, or the directory itself outside one) as trusted in Claude Code's global config and shall not add or change trust for any other directory.

**CLAUDE-TRUST-10** When AGM records or looks up trust, the system shall key it by the path with symbolic links resolved, and shall refuse to record trust when that path is outside the sandbox it was asked about.

**CLAUDE-TRUST-02** When AGM records sandbox trust, the system shall decline, for that project, every server named in a `.mcp.json` from the working directory up to the sandbox root and remove those names from the project's enabled list, so the repository copy cannot start MCP servers in an unattended session.

**CLAUDE-TRUST-03** When a path to trust is not inside the sandbox AGM recorded for the session, that sandbox is not directly inside an AGM `sandboxes` directory, the path is not an existing directory, or has an unreadable `.mcp.json`, the system shall refuse and leave the config untouched.

**CLAUDE-TRUST-04** When AGM rewrites Claude Code's config, the system shall hold an AGM advisory lock, preserve every unrelated field with exact numbers and the file's mode, write through an atomic rename, and re-read and re-apply instead of renaming if the file changed after it was read.

**CLAUDE-TRUST-05** When Claude Code's config is not exactly one JSON object or has a non-object `projects` field, the system shall refuse to write it.

**CLAUDE-TRUST-06** When AGM starts Claude Code outside a sandbox, the system shall only read whether the directory or an ancestor is trusted and shall never grant trust there.

**CLAUDE-TRUST-07** When AGM resumes a sandboxed Claude Code session, the system shall record the same trust for the directory it resumes Claude Code in and report a failure as a resume warning.

**CLAUDE-TRUST-08** When a sandbox is reaped by sandbox GC, archive cleanup, or a failed create, the system shall remove every Claude Code project entry at or below that sandbox root, by its given or its symlink-resolved path, and no other entry.

**CLAUDE-TRUST-09** When code runs under `go test` without `AGM_CLAUDE_CONFIG_FILE`, the system shall refuse to resolve the real Claude Code config.

## Known limits

- Claude Code does not take AGM's lock. The optimistic re-read narrows but
  cannot close the window in which Claude Code and AGM write at the same time.
- The dialogs are Claude Code's, not an API. Checked on Claude Code 2.1.357 and
  2.1.358: trust keyed by the symlink path still shows the folder dialog;
  servers declined for a subdirectory still prompt, servers declined for the
  repository root do not; and a declined server never starts, even when the
  repository's own settings enable it.
- Claude Code also reads `.mcp.json` above the sandbox, for example in the home
  directory. Those servers are the user's own, so AGM does not decline them,
  and one that is not approved yet can still prompt.

## Traceability

- Package tests: `agm/internal/claudetrust/claudetrust_test.go`
- Create wiring: `agm/cmd/agm/new_session.go` (`prepareClaudeWorkspaceTrust`)
- GC, archive and resume wiring: `agm/internal/ops/sandbox_gc.go`, `session_archive.go`, `session_resume.go`
- BDD: `agm/test/bdd/features/claude_sandbox_trust.feature`
