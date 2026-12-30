# Test Shard Command Specification

<!-- Last audited at: 2026-12-29 -->

## Overview

`cmd/test-shard` splits the Go packages of the module over several CI machines
and prints the ones that one machine tests.

## Requirements

**TEST-SHARD-01** When a shard number and a shard count are given, the system shall print the packages of that shard from `go list ./...`, one per line.

**TEST-SHARD-02** The system shall place every listed package in exactly one shard, and shall compute the same split for the same packages whatever their order.

**TEST-SHARD-03** When recorded timings are missing or out of date for a package, the system shall still place that package in a shard.

**TEST-SHARD-04** When `-other-work` is given, the system shall give the last shard less testing by that many package seconds.

**TEST-SHARD-05** If a shard is empty, or the packages cannot be listed, the system shall exit nonzero and print no package.

**TEST-SHARD-06** If the shard number is outside the shard count, the system shall return a usage error.

## BDD Traceability

- `agm/test/bdd/features/quality_command_guardrails.feature` enforces that this command keeps co-located SPEC coverage.
- `cmd/test-shard/split_test.go` checks the split and the workflow that uses it.
