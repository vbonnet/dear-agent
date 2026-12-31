# SPEC: pkg/citrend/SPEC.md
Feature: CI trend evidence thresholds
  Scenario: CI trend counts only known branches
    Given observability package "pkg/citrend" is configured
    Then missing branch names should count toward neither branch threshold
    And scheduled failures should still count

  Scenario: CI trend handles incomplete timings
    Given observability package "pkg/citrend" is configured
    Then a slowdown should require enough recent and baseline timings
    And a cancellation share with missing outcome timings should be unavailable
