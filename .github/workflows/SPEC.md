# GitHub Workflow Configuration Specification

<!-- Last audited at: 2026-08-27 -->

## EARS Requirements

**DECL-WORKFLOW-01** When repository automation is triggered, the system shall execute the versioned CI, security, audit, release, and maintenance workflows for the declared events.

**DECL-WORKFLOW-02** If a required workflow job fails, the system shall preserve the failing conclusion and shall not report the workflow as successful.

**DECL-WORKFLOW-03** When CI runs on a pull request, push, schedule, or manual dispatch, the system shall execute the credential-free active-harness parity contracts and the isolated source-built Codex lifecycle without provider credentials.

**DECL-WORKFLOW-04** When CI runs on its schedule or by manual dispatch, the system shall execute the full credential-free AGM contract and integration test graphs while keeping provider-hosted scenarios explicit opt-in.

**DECL-WORKFLOW-05** When the AGM Codex contract job runs, the system shall enforce the versioned per-package coverage floors for critical lifecycle operations.

**DECL-WORKFLOW-06** When GitHub emits a `labeled` event that adds `full-ci` to a same-repository pull request targeting `main`, the system shall admit the Deepsec credential probe for the exact current pull-request head while rejecting fork pull requests and unrelated label events.

**DECL-WORKFLOW-07** When an eligible same-repository pull request targeting `main` and carrying `full-ci` is opened, synchronized, or reopened, the system shall admit the Deepsec credential probe for the exact current pull-request head.

**DECL-WORKFLOW-08** When the monthly cognitive-complexity audit evaluates the repository, the system shall report bounded findings from a complete trustworthy scan and shall fail without reporting clean whenever the scan is unavailable, invalid, incomplete, or violates its expected result protocol.

**DECL-WORKFLOW-09** When a workflow creates an issue carrying a label, the workflow shall first ensure that the label exists in the repository, so a missing label cannot stop the alert from being filed. It shall leave an existing label as it is, and a failure to create the label shall not stop the step from updating an existing issue.

**DECL-WORKFLOW-10** When a Gemini quota fallback is claimed, the system shall accept only a nonempty review from the configured reviewer on the exact head that attests to the complete diff against the exact base and names the supported web reviewer or an explicitly allowed Gemini model in Agy.

**DECL-WORKFLOW-16** When a version tag is pushed, the system shall publish the programs that `tools/release-build` makes, stamped with the tag's version, their checksums, and the notes at `docs/releases/<tag>.md`. If that file is missing or blank, the system shall stop before it builds or publishes anything.

**DECL-WORKFLOW-17** When a cross-platform clean install starts, the system shall supersede an older run only for the same pull request and keep unrelated pull requests, scheduled runs and manual dispatches independent.

**DECL-WORKFLOW-18** When CI tests a change to a build input, the system shall run every Go package of the module in exactly one test shard per operating system, and shall report the required "Build & Test" contexts as passed only when every shard passed.

**DECL-WORKFLOW-19** While a pull request is a draft, the system shall start no macOS job for it and shall not report the required macOS "Build & Test" context. When the pull request is marked ready for review, the system shall start the macOS tests of its current head.

## BDD Traceability

- Feature: `agm/test/bdd/features/declarative_runtime_guardrails.feature`
- Package test: `agm/test/bdd/steps/deepsec_workflow_contract_test.go`

## Test Traceability

- Monthly cognitive-complexity scanner and workflow contract:
  `tests/bats/monthly-audit-complexity.bats`.
- BDD consequence: No new BDD feature is required because the scheduled GitHub
  Actions runner and external scanner are not exposed by the repository BDD
  harness; deterministic Bats fixtures and workflow-source checks exercise the
  observable result protocol.
- Alert labels (DECL-WORKFLOW-09): `tests/workflows/alert_labels_test.go`.
- Gemini fallback (DECL-WORKFLOW-10): `tests/workflows/gemini_review_test.go` exercises the review step with paginated GitHub responses.
- Release contents and notes (DECL-WORKFLOW-16): `tests/workflows/release_test.go`.
- Test shards (DECL-WORKFLOW-18): `cmd/test-shard/split_test.go` compares the workflow's matrix with the split and runs the reporting step on each outcome.
- Macs for ready pull requests (DECL-WORKFLOW-19): `tests/workflows/mac_runners_test.go` works out each job's systems for a draft, a ready pull request and an event without one.
- Clean-install scheduling (DECL-WORKFLOW-17) is exercised by `tests/workflows/cross_platform_test.go` with the workflow's actual event filters and group expression.
