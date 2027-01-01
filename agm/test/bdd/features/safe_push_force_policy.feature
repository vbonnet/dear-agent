# SPEC: cmd/safe-push/SPEC.md
Feature: safe-push command boundary
  safe-push is the sanctioned wrapper for git push. It rejects malformed
  arguments before git runs and applies the shared force-push destination
  policy, so a protected branch is never force-updated from this command.

  Scenario: Malformed arguments are rejected before git runs
    When AGM runs the safe-push argument regressions
    Then help should succeed and malformed repository or timeout arguments should be rejected

  Scenario: A force-push is judged by its destination
    When AGM runs the safe-push force-push regressions
    Then a force-push to a protected branch should be refused and one to an unprotected branch allowed
