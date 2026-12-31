# SPEC: cmd/ci-trend/SPEC.md
Feature: CI trend saved reports
  Scenario: CI trend reports a failure at the cutoff
    Given observability package "cmd/ci-trend" is configured
    Then the report should be healthy before the third failure and degraded at that instant
