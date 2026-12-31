# SPEC: pkg/citrend/SPEC.md
Feature: CI trend failure thresholds
  Scenario: CI trend counts only known branches
    Given observability package "pkg/citrend" is configured
    Then missing branch names should count toward neither branch threshold
    And scheduled failures should still count
