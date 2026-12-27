# SPEC: internal/reqcoverage/SPEC.md
# RELATED-SPEC: wayfinder/SPEC.md
# SOURCE: internal/reqcoverage/reqcoverage.go
# SOURCE: wayfinder/cmd/wayfinder-session/internal/validator/bdd_coverage_gate.go
Feature: Requirement coverage gate
  Every EARS requirement must be named by a real BDD scenario before BUILD
  starts, so implementation never begins against untested requirements.
  Each scenario below is tagged with the requirement IDs it covers, which is
  the convention this gate enforces.

  Background:
    Given a coverage project whose SPEC is:
      """
      **DEMO-01** When a user saves, the system shall persist the record.

      **DEMO-02** When a user deletes, the system shall remove the record.
      """

  @WAY-20 @RQC-04 @RQC-13
  Scenario: Full coverage lets BUILD start
    Given the coverage project has feature "bdd/demo.feature":
      """
      Feature: Demo
        @DEMO-01
        Scenario: Save
          When a user saves
          Then the record is persisted

        Scenario Outline: Delete
          When a user deletes <n>
          Then the record is removed

          @DEMO-02
          Examples:
            | n |
            | 1 |
      """
    And the coverage config lists "bdd/*.feature"
    When requirement coverage is checked
    Then requirement coverage passes

  @WAY-20 @RQC-07
  Scenario: An uncovered requirement blocks BUILD
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01
        Scenario: Save
          Then the record is persisted
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "uncovered-requirement" finding for "DEMO-02"

  @WAY-20 @RQC-12
  Scenario: A project without a coverage config is not gated
    When requirement coverage is checked
    Then requirement coverage is not configured

  @WAY-20
  Scenario: The start-phase command applies the gate to real BUILD transitions
    When Wayfinder's start-phase command runs the BUILD coverage gate cases
    Then the start-phase case "full coverage" passes
    And the start-phase case "uncovered requirement" passes
    And the start-phase case "invalid YAML" passes
    And the start-phase case "no config" passes
    And the start-phase case "SPEC skipped by profile" passes

  @RQC-05
  Scenario: Feature and Rule tags do not count as coverage
    Given the coverage project has feature "demo.feature":
      """
      @DEMO-01
      Feature: Demo
        @DEMO-02
        Rule: Deletes
          Scenario: Delete
            Then the record is removed
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "uncovered-requirement" finding for "DEMO-01"
    And requirement coverage reports a "uncovered-requirement" finding for "DEMO-02"

  @RQC-06
  Scenario: A tagged scenario without steps does not count
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01 @DEMO-02
        Scenario: Placeholder
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "empty-scenario" finding for "DEMO-01,DEMO-02"
    And requirement coverage reports a "uncovered-requirement" finding for "DEMO-01"

  @RQC-14
  Scenario: Examples blocks without rows do not count
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        Scenario Outline: Save
          When a user saves <n>
          Then the record is persisted

          @DEMO-01
          Examples: with rows
            | n |
            | 1 |

          @DEMO-02
          Examples: without rows
            | n |

        @DEMO-02
        Scenario Outline: Delete
          When a user deletes <n>
          Then the record is removed

          Examples:
            | n |
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "empty-scenario" finding for "DEMO-02"
    And requirement coverage reports a "uncovered-requirement" finding for "DEMO-02"
    And requirement coverage reports 2 findings

  @RQC-18
  Scenario: An outline without Examples does not count
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01
        Scenario: Save
          When a user saves
          Then the record is persisted

        @DEMO-02
        Scenario Outline: Delete
          When a user deletes <n>
          Then the record is removed
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "empty-scenario" finding for "DEMO-02"
    And requirement coverage reports a "uncovered-requirement" finding for "DEMO-02"
    And requirement coverage reports 2 findings

  @RQC-18
  Scenario: A localized outline without Examples does not count
    Given the coverage project has feature "demo.feature":
      """
      # language: fr
      Fonctionnalité: Démo
        @DEMO-01 @DEMO-02
        Plan du scénario: Enregistrer
          Quand un utilisateur enregistre <n>
          Alors la fiche est conservée
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "empty-scenario" finding for "DEMO-01,DEMO-02"
    And requirement coverage reports 3 findings

  @RQC-15
  Scenario: Identifiers without a hyphen are matched
    Given the coverage project SPEC is replaced with:
      """
      **REQ1** When a user saves, the system shall persist the record.
      """
    And the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @REQ1
        Scenario: Save
          When a user saves
          Then the record is persisted
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage passes

  @RQC-08
  Scenario: A tag naming an undefined requirement is stale
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01 @DEMO-02 @DEMO-09 @DEMO9 @OTHER-03
        Scenario: Both
          Then the records change
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "unknown-requirement-tag" finding for "DEMO-09"
    And requirement coverage reports 1 finding

  @RQC-11
  Scenario: A config with a second YAML document stops the check
    Given the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01 @DEMO-02
        Scenario: Both
          Then the records change
      """
    And the coverage config is:
      """
      features:
        - demo.feature
      ---
      featurez: [oops
      """
    When requirement coverage is checked
    Then the requirement coverage check fails with "single YAML document"

  @RQC-17
  Scenario: The project's EARS keyword is honored
    Given the coverage project SPEC is replaced with:
      """
      **REQ-1** The system must persist all state.
      """
    And the coverage project has file ".earslint.yml":
      """
      requirement_keyword: must
      patterns:
        - name: ubiquitous
          description: always
          regex: '(?i)^(?:[A-Z][A-Z0-9-]*\d+\s+)?the\s+.+\s+must\s+.+'
      """
    And the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @REQ-1
        Scenario: Persist
          Then state is persisted
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage passes

  @RQC-16
  Scenario: A misspelled coverage config is an error, not an opt-out
    Given the coverage project has file ".bddcoverage.yaml":
      """
      features:
        - demo.feature
      """
    When requirement coverage is checked
    Then the requirement coverage check fails with "must be named .bddcoverage.yml"

  @RQC-01
  Scenario: A SPEC without requirements has nothing to cover
    Given the coverage project SPEC is replaced with:
      """
      # Nothing to build yet
      """
    And the coverage project has feature "demo.feature":
      """
      Feature: Demo
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "no-requirements" finding

  @RQC-02 @RQC-03
  Scenario: Requirements need unique identifiers
    Given the coverage project SPEC is replaced with:
      """
      **DEMO-01** When a user saves, the system shall persist the record.

      When a user exports, the system shall write a file.

      **DEMO-01** When a user deletes, the system shall remove the record.
      """
    And the coverage project has feature "demo.feature":
      """
      Feature: Demo
        @DEMO-01
        Scenario: Save
          Then the record is persisted
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then requirement coverage reports a "missing-id" finding
    And requirement coverage reports a "duplicate-id" finding for "DEMO-01"

  @RQC-09
  Scenario: Invalid Gherkin stops the check
    Given the coverage project has feature "demo.feature":
      """
      Scenario: outside any feature
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then the requirement coverage check fails with "parse"

  @RQC-09
  Scenario: An oversized SPEC stops the check
    Given the coverage project SPEC is larger than the read limit
    And the coverage project has feature "demo.feature":
      """
      Feature: Demo
      """
    And the coverage config lists "demo.feature"
    When requirement coverage is checked
    Then the requirement coverage check fails with "read limit"

  @RQC-10
  Scenario: A feature entry that matches nothing stops the check
    Given the coverage config lists "missing/*.feature"
    When requirement coverage is checked
    Then the requirement coverage check fails with "matches no .feature file"

  @RQC-11
  Scenario: A config without feature files stops the check
    Given the coverage config is:
      """
      features: []
      """
    When requirement coverage is checked
    Then the requirement coverage check fails with "lists no feature files"
