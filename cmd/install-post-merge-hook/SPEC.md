# Post-merge Hook Installer Specification

<!-- Last audited at: 2026-12-27 -->

## Overview

`cmd/install-post-merge-hook` installs the reviewed repository post-merge hook
into Git's effective hook directory without overwriting foreign or
configuration-managed artifacts.

## EARS Requirements

**PMI-01** When Git defines `core.hooksPath`, the installer shall resolve absolute, home-relative, and repository-relative values according to Git semantics.

**PMI-02** When no custom hook path is configured, the installer shall resolve Git's repository hook path.

**PMI-03** When chezmoi manages the target hook file, or manages the target directory and no version of the hook that this repository shipped is installed there, the installer shall refuse a direct write and print configuration-managed installation guidance.

**PMI-04** When an identical post-merge hook is already installed, the installer shall report that it is current and perform no write.

**PMI-05** When a different post-merge hook exists that is not a version this repository shipped, the installer shall refuse to overwrite it and shall provide composition guidance.

**PMI-06** When a new hook is installed, the installer shall create the target directory and write the reviewed source with executable permissions.

**PMI-07** When repository or source-hook discovery fails, the installer shall return a failure without writing an alternate location.

**PMI-08** When the installed hook is a regular file with exactly the content of a version in the repository's history, and chezmoi is absent or reports that it does not manage that file, the installer shall replace it atomically with the current version.

**PMI-09** Where `--refresh` is given, the installer shall install no hook on a host without one, and shall report a hook that it leaves alone without failing. When `core.hooksPath` is relative, every checkout has hooks of its own, and the installer shall change none of them and name the command that updates one.

**PMI-10** When host artifacts are deployed with `make dear-deploy-sync`, the system shall refresh the installed post-merge hook, so that a merged fix to the hook reaches the host.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_maintenance_command_guardrails.feature`
- Package tests: `cmd/install-post-merge-hook/*_test.go`
