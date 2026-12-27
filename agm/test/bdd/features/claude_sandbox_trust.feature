# SPEC: agm/internal/claudetrust/SPEC.md
Feature: Claude Code trust for AGM sandboxes
  Unattended Claude Code sessions in a new AGM sandbox should not stop at the
  folder trust dialog, and AGM should never widen trust beyond the sandbox it
  created or keep it after the sandbox is gone.

  Scenario: AGM trusts exactly the sandbox it created and declines its repo MCP servers
    Given an AGM sandbox whose repository declares MCP server "repo-tool"
    When AGM records Claude Code trust for the sandbox working directory
    Then Claude Code should trust exactly the sandbox working directory
    And no parent directory should be trusted
    And MCP server "repo-tool" should be declined for the sandbox

  Scenario: AGM trusts the path Claude Code resolves when the sandbox is reached through a symlink
    Given an AGM sandbox laid out like macOS, whose working directory is reached through a symlink
    When AGM records Claude Code trust for the sandbox working directory
    Then Claude Code should trust exactly the symlink-resolved working directory

  Scenario: AGM refuses to trust a directory outside its sandboxes
    Given a directory that is not an AGM sandbox
    When AGM records Claude Code trust for that directory
    Then the trust request should be refused
    And Claude Code's config should be unchanged

  Scenario: Reaping a sandbox forgets its trust
    Given an AGM sandbox whose repository declares MCP server "repo-tool"
    And AGM recorded Claude Code trust for the sandbox working directory
    When the sandbox is reaped
    Then Claude Code should trust nothing inside the sandbox
