# Claude Sandbox Trust Specification

<!-- Last audited at: 2026-12-07 -->

## Purpose

`claudetrust` lets an unattended Claude Code session start in a new AGM
sandbox without stopping at the "Do you trust this folder?" dialog or the
project MCP approval prompt. Claude Code keys both by exact absolute path in its
global config, and every AGM sandbox is a new path, so AGM records trust for the
one sandbox it just created and removes it when that sandbox is reaped.

## EARS Requirements

**CLAUDE-TRUST-01** When AGM creates a sandboxed Claude Code session, the system shall mark exactly that sandbox's working directory as trusted in Claude Code's global config and shall not add or change trust for any parent directory.

**CLAUDE-TRUST-02** When AGM records sandbox trust, the system shall decline every server named in the sandbox's own `.mcp.json` for that project and remove those names from the project's enabled list, so the repository copy cannot start MCP servers in an unattended session.

**CLAUDE-TRUST-03** When a path to trust is not inside a directory directly under `.agm/sandboxes`, is not an existing directory, or has an unreadable `.mcp.json`, the system shall refuse and leave the config untouched.

**CLAUDE-TRUST-04** When AGM rewrites Claude Code's config, the system shall hold an AGM advisory lock, preserve every unrelated field with exact numbers and the file's mode, write through an atomic rename, and re-read and re-apply instead of renaming if the file changed after it was read.

**CLAUDE-TRUST-05** When Claude Code's config is not valid JSON or has a non-object `projects` field, the system shall refuse to write it.

**CLAUDE-TRUST-06** When AGM starts Claude Code outside a sandbox, the system shall only read whether the directory or an ancestor is trusted and shall never grant trust there.

**CLAUDE-TRUST-07** When AGM resumes a sandboxed Claude Code session, the system shall record the same exact-path trust before launch and report a failure as a resume warning.

**CLAUDE-TRUST-08** When a sandbox is reaped by sandbox GC, archive cleanup, or a failed create, the system shall remove every Claude Code project entry at or below that sandbox root and no other entry.

**CLAUDE-TRUST-09** When code runs under `go test` without `AGM_CLAUDE_CONFIG_FILE`, the system shall refuse to resolve the real Claude Code config.

## Known limits

- Claude Code does not take AGM's lock. The optimistic re-read narrows but
  cannot close the window in which Claude Code and AGM write at the same time.
- That declined `.mcp.json` servers suppress the approval prompt is based on
  Claude Code's `disabledMcpjsonServers` project setting; confirm on the
  installed Claude Code version.

## Traceability

- Package tests: `agm/internal/claudetrust/claudetrust_test.go`
- Create wiring: `agm/cmd/agm/new_session.go` (`prepareClaudeWorkspaceTrust`)
- GC, archive and resume wiring: `agm/internal/ops/sandbox_gc.go`, `session_archive.go`, `session_resume.go`
- BDD: `agm/test/bdd/features/claude_sandbox_trust.feature`
