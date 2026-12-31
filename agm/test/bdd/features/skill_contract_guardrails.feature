# SPEC: pkg/skilllint/SPEC.md
Feature: Skill contract guardrails
  A skill is text that an agent acts on, so its contract covers more than its
  layout. The commands it hands an agent have to do what the skill says.

  Scenario: The package that checks skills owns their contract
    Given plugin and skill package "pkg/skilllint" is configured
    When AGM validates plugin and skill package coverage
    Then plugin and skill package "pkg/skilllint" should have a co-located SPEC
