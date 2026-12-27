# CI/CD Gate Configuration Guide

This guide explains how to configure and use the enhanced CI/CD gate system for the AGM sandbox.

## Table of Contents

- [Overview](#overview)
- [Quick Start](#quick-start)
- [Configuration File](#configuration-file)
- [Policy Options](#policy-options)
- [Branch-Specific Policies](#branch-specific-policies)
- [Workflow Dependencies](#workflow-dependencies)
- [Emergency Bypass](#emergency-bypass)
- [Testing and Debugging](#testing-and-debugging)
- [Troubleshooting](#troubleshooting)
- [Best Practices](#best-practices)

## Overview

The local `pre-merge-commit` hook selects a policy for the current target
branch and can run workflows through `act` with a `pull_request` event.
[Hosted CI](../.github/workflows/README.md) runs separately. Before merging a
PR, check the current head SHA, required job logs and final CI Gateway result.
A local exit code cannot establish that GitHub ran a test.

## Quick Start

From the checkout root, inspect the effective hook location and check the
implementation without changing any hooks or starting a merge.

```bash
git -C "$PWD" rev-parse --git-path hooks/pre-merge-commit
git -C "$PWD" config --show-origin --get core.hooksPath
go run ./agm/cmd/agm-hooks/pre-merge-commit --help
go test ./internal/ci/... ./agm/cmd/agm-hooks/pre-merge-commit
```

The first command prints a candidate path even if no hook exists.
The second exits 1 when no override is set. Check that the file exists and is
executable. A linked worktree can share hooks and have a file at `.git`.
Leave hook installation to the repository's hook manager.

### Policy in this checkout

The [checked-in policy](../.ci-policy.yaml) selects the following local gates.
Later configuration examples use illustrative filenames.

| Target | Required | Optional | Minutes | Failure | Bypass |
| --- | --- | --- | ---: | --- | --- |
| `main` | `ci.yml`, `codeql.yml` | None | 60 | Block unless both pass | Disabled |
| `feature/*` | `ci.yml` | `codeql.yml` | 20 | Warn and allow | Permitted by policy |
| `release/*` | `ci.yml`, `codeql.yml`, `agm-e2e-install.yml` | None | 120 | Block unless all pass | Disabled |
| Default | `ci.yml` | None | 30 | Block on failure | Disabled |

A fast-forward creates no merge commit. A manual invocation with no merge
in progress skips the gates. In either case, look for actual workflow results
before claiming coverage. See [Testing and Debugging](#testing-and-debugging).

## Configuration File

### File Location

The [loader](../internal/ci/policy.go) looks for `.ci-policy.yaml` in the
working directory and walks up to the filesystem root. Verify the selected
path in verbose output. If no file exists, the built-in policy has no
required workflows and the hook skips execution.

### File Structure

```yaml
version: v1          # Policy schema version (defaults to v1)

default:             # Default policy for all branches
  required_workflows: []
  optional_workflows: []
  allow_bypass: false
  timeout_minutes: 30
  failure_behavior: block
  parallel_execution: false
  require_all_passing: true
  workflow_dependencies: {}

branch_policies:     # Branch-specific overrides
  main:
    # ... policy for main branch
  feature/*:
    # ... policy for feature branches
```

## Policy Options

### `required_workflows` (array of strings)

The hook scores required workflows according to `require_all_passing` and applies `failure_behavior` to the result.

```yaml
required_workflows:
  - test.yml
  - lint.yml
  - security.yml
```

**Notes:**
- Paths are relative to `.github/workflows/`
- Absolute paths are supported: `/path/to/workflow.yml`
- An empty required list skips execution, including optional jobs.

### `optional_workflows` (array of strings)

Workflows that run but don't block merges on failure. Useful for:
- Informational checks (coverage reports)
- Experimental workflows
- Non-critical validations

```yaml
optional_workflows:
  - coverage.yml
  - performance-benchmark.yml
```

### `allow_bypass` (boolean)

Enable/disable emergency bypass mechanism.

```yaml
allow_bypass: true   # Allow bypass via SKIP_CI_GATES=true
allow_bypass: false  # Never allow bypass (recommended for main)
```

See [Bypass Audit Log](#bypass-audit-log) for the fallback when file logging fails.

### `timeout_minutes` (integer)

Maximum time to wait for all workflows to complete.

```yaml
timeout_minutes: 30   # 30 minutes
timeout_minutes: 120  # 2 hours
timeout_minutes: 0    # The file loader substitutes 30 minutes
```

Use 1–1440 minutes. Zero and omitted values both select 30 minutes when loading YAML.

### `failure_behavior` (string)

What to do when required workflows fail.

```yaml
failure_behavior: block  # Prevent merge (recommended)
failure_behavior: warn   # Show warning but allow merge
failure_behavior: allow  # Allow after reporting results
```

**Options:**
- `block`: Return a failure and show errors
- `warn`: Exit zero, allow merge, show warnings
- `allow`: Exit zero, allow merge, minimal output

### `parallel_execution` (boolean)

Run workflows concurrently or sequentially.

```yaml
parallel_execution: true   # Run all workflows at once (faster)
parallel_execution: false  # Run one at a time (safer, stops on first failure)
```

**Trade-offs:**
- **Parallel**: Faster, but uses more resources
- **Sequential**: Slower, but fails fast and saves resources

### `require_all_passing` (boolean)

Set this explicitly. In a policy loaded from YAML, an omitted boolean is false.

```yaml
require_all_passing: true   # ALL must pass (recommended)
require_all_passing: false  # ANY can pass
```

### `workflow_dependencies` (map)

Define execution order for workflows (only with `parallel_execution: true`).

```yaml
workflow_dependencies:
  deploy.yml:
    - test.yml
    - lint.yml
  e2e.yml:
    - deploy.yml
```

**Behavior:**
- `deploy.yml` waits for `test.yml` and `lint.yml` to pass
- `e2e.yml` waits for `deploy.yml` to pass
- If a dependency fails, dependent workflows are skipped
- Circular dependencies are detected and rejected

## Branch-Specific Policies

Override the default policy for specific branches or patterns.

### Exact Branch Match

```yaml
branch_policies:
  main:
    required_workflows:
      - test.yml
      - lint.yml
      - security.yml
    failure_behavior: block
    allow_bypass: false
```

### Wildcard Patterns

**Prefix Match:**
```yaml
branch_policies:
  feature/*:
    required_workflows:
      - test.yml
    failure_behavior: warn
    allow_bypass: true
```

Matches: `feature/auth`, `feature/api`, `feature/payments`

**Suffix Match:**
```yaml
branch_policies:
  "*/stable":
    required_workflows:
      - test.yml
      - security.yml
    failure_behavior: block
```

Matches: `v1/stable`, `v2/stable`, `production/stable`

### Matching Precedence

1. Exact match (e.g., `main`)
2. Pattern match (e.g., `feature/*`)
3. Default policy

Avoid overlapping wildcard policies. The loader iterates a map and does not guarantee which matching wildcard wins. A matching branch policy replaces the default policy as a whole.

## Workflow Dependencies

### Simple Dependencies

```yaml
parallel_execution: true
workflow_dependencies:
  security.yml:
    - test.yml
```

**Execution Order:**
1. `test.yml` runs first
2. `security.yml` runs after `test.yml` passes

### Complex Dependencies

```yaml
parallel_execution: true
required_workflows:
  - test.yml
  - lint.yml
  - security.yml
  - deploy.yml
  - e2e.yml

workflow_dependencies:
  security.yml:
    - test.yml
    - lint.yml
  deploy.yml:
    - test.yml
    - lint.yml
    - security.yml
  e2e.yml:
    - deploy.yml
```

**Execution Plan:**
1. **Phase 1** (parallel): `test.yml`, `lint.yml`
2. **Phase 2** (after Phase 1): `security.yml`
3. **Phase 3** (after Phase 2): `deploy.yml`
4. **Phase 4** (after Phase 3): `e2e.yml`

### Dependency Validation

Parallel policies check for cycles during loading. Verify separately that
each dependency names an included workflow and that each file exists under
`.github/workflows/`. The dry run lists policy names without executing the
graph or checking the files. Confirm ordering and skips from executor results.

## Emergency Bypass

### When to Use

Use bypass **only** in critical situations:
- Production outage requiring immediate fix
- CI infrastructure failure
- Critical security patch

**Do NOT use for:**
- Skipping broken tests (fix the tests!)
- Rushing features to meet deadlines
- Avoiding code review

### Policy and authorization

The hook recognizes `SKIP_CI_GATES` values `true`, `1` and `yes` only
when the selected policy permits a bypass. Follow the repository's approval
rules. Keep bypass disabled during testing. An allowed local bypass neither
changes hosted requirements nor records a passing CI run.

### Bypass Audit Log

The hook attempts to append the timestamp, user and target branch to
`.git/ci-gate-bypass.log`. If opening that file fails, including when
`.git` is a worktree pointer file, inspect standard error. Preserve the
audit trail. File logging is best effort.

## Testing and Debugging

### Dry run during a pending merge

Use a disposable checkout with a pending merge. Inspect its state first.
Do not start a merge in a working checkout just to exercise the hook.

```bash
git -C "$PWD" rev-parse --verify MERGE_HEAD
go run ./agm/cmd/agm-hooks/pre-merge-commit --dry-run --verbose
```

Check the target, selected policy path and workflow list. A skip message
or an empty required list does not validate the intended gates. Git can
invoke its automatic merge hook before writing `MERGE_HEAD`. A version
that checks only `.git/MERGE_HEAD` can miss that callback and linked
worktrees. Verify what the installed version actually did.

### Running workflows

Use only trusted workflows in an isolated checkout. A real run needs
`act` and the runtime required by those workflows. A blocking failure
in a manual run can invoke `git reset --merge` and discard staged
resolutions. Preserve work before running anything that changes the index.

## Troubleshooting

### Common Issues

#### "CI executor binary not found: act"

Check `act --version` and the hook's executable search path. Use a reviewed
release of [act](https://github.com/nektos/act) if installation is needed.

#### "Docker daemon not available"

For container jobs, verify the intended Docker context with `docker context show`
and check `docker version` in the same environment as the hook.

#### "workflow file not found"

**Problem:** Workflow path is incorrect.

**Solution:**
- Verify workflow exists: `ls .github/workflows/`
- Check path in `.ci-policy.yaml`
- Use relative paths: `test.yml` not `.github/workflows/test.yml`

#### "circular dependency detected"

**Problem:** Workflow dependencies form a cycle.

**Solution:**
```yaml
# ❌ Bad: circular dependency
workflow_dependencies:
  a.yml: [b.yml]
  b.yml: [c.yml]
  c.yml: [a.yml]  # cycle!

# ✅ Good: linear dependency
workflow_dependencies:
  c.yml: [b.yml]
  b.yml: [a.yml]
```

#### "timeout_minutes exceeds maximum"

**Problem:** Timeout is set too high.

**Solution:**
```yaml
# Maximum is 1440 (24 hours)
timeout_minutes: 60  # Use reasonable value
```

### Getting Help

1. **Check configuration**: `--dry-run -v`
2. **Review logs**: Look for error messages
3. Run the policy tests locally. Keep private configuration in the checkout.
4. **Check workflow files**: Ensure workflows are valid
5. **Test workflows directly**: `act -W .github/workflows/test.yml`

## Best Practices

### General Recommendations

1. **Start Simple**
   ```yaml
   # Begin with minimal configuration
   default:
     required_workflows:
       - test.yml
     failure_behavior: block
   ```

2. **Use Strict Policies for Main**
   ```yaml
   branch_policies:
     main:
       required_workflows:
         - test.yml
         - lint.yml
         - security.yml
       require_all_passing: true
       allow_bypass: false
       failure_behavior: block
   ```

3. **Relax for Feature Branches**
   ```yaml
   branch_policies:
     feature/*:
       required_workflows:
         - test.yml
       failure_behavior: warn
       allow_bypass: true
   ```

4. **Set Reasonable Timeouts**
   ```yaml
   # Consider workflow duration + buffer
   timeout_minutes: 30  # Most projects
   timeout_minutes: 60  # Complex test suites
   timeout_minutes: 120 # Integration tests
   ```

5. **Use Dependencies Wisely**
   ```yaml
   # Only add dependencies when order matters
   workflow_dependencies:
     e2e.yml:
       - test.yml  # E2E needs unit tests to pass first
   ```

### Security Best Practices

1. **Disable Bypass for Protected Branches**
   ```yaml
   branch_policies:
     main:
       allow_bypass: false
     production:
       allow_bypass: false
   ```

2. Preserve log files and captured standard error as described in the
   [audit section](#bypass-audit-log).

3. **Require All Checks for Releases**
   ```yaml
   branch_policies:
     release/*:
       required_workflows:
         - test.yml
         - lint.yml
         - security.yml
         - integration.yml
       require_all_passing: true
       failure_behavior: block
   ```

### Performance Optimization

1. **Use Parallel Execution**
   ```yaml
   parallel_execution: true
   ```
   Reduces total execution time when workflows are independent.

2. **Optimize Workflow Order**
   ```yaml
   # Fast workflows first (sequential mode)
   required_workflows:
     - lint.yml      # Fast (seconds)
     - test.yml      # Medium (minutes)
     - integration.yml  # Slow (minutes)
   ```

3. **Use Optional for Non-Critical**
   ```yaml
   optional_workflows:
     - coverage.yml      # Informational only
     - benchmark.yml     # Nice to have
   ```

## Examples

### Example 1: Simple Configuration

**Use Case:** Small project, basic checks

```yaml
version: v1

default:
  required_workflows:
    - test.yml
  timeout_minutes: 15
  failure_behavior: block
  allow_bypass: false
```

### Example 2: Multi-Branch Strategy

**Use Case:** Different requirements for different branches

```yaml
version: v1

default:
  required_workflows:
    - test.yml
  failure_behavior: warn
  allow_bypass: true

branch_policies:
  main:
    required_workflows:
      - test.yml
      - lint.yml
      - security.yml
    failure_behavior: block
    allow_bypass: false

  release/*:
    required_workflows:
      - test.yml
      - lint.yml
      - security.yml
      - e2e.yml
    timeout_minutes: 120
    failure_behavior: block
    allow_bypass: false
```

### Example 3: Complex Dependencies

**Use Case:** Workflows with specific execution order

```yaml
version: v1

default:
  required_workflows:
    - test.yml
    - lint.yml
    - security.yml
    - build.yml
    - e2e.yml
  parallel_execution: true
  timeout_minutes: 60
  failure_behavior: block
  workflow_dependencies:
    # Security scans after basic checks
    security.yml:
      - test.yml
      - lint.yml
    # Build after all checks pass
    build.yml:
      - test.yml
      - lint.yml
      - security.yml
    # E2E tests after build
    e2e.yml:
      - build.yml
```

### Example 4: Gradual Rollout

**Use Case:** Testing new checks without blocking merges

```yaml
version: v1

default:
  required_workflows:
    - test.yml
  optional_workflows:
    - new-experimental-check.yml  # Run but don't block
  failure_behavior: block

# After validation, move to required:
# default:
#   required_workflows:
#     - test.yml
#     - new-experimental-check.yml
```

## Command Reference

Use `go run ./agm/cmd/agm-hooks/pre-merge-commit --help` from the checkout
root. The [hook README](../agm/cmd/agm-hooks/pre-merge-commit/README.md)
covers testing and interpreting the result.

## Migration Guide

Compare the installed executable and policy with the current checkout.
Check for shared hook paths before changing configuration. Exercise policy
selection in a disposable merge and confirm a malformed policy fails there.
Use [the hosted checks](../.github/workflows/ci.yml) to verify coverage on
the actual pull request.

## Reference

### Configuration Schema

Complete YAML schema for `.ci-policy.yaml`:

```yaml
version: string  # defaults to "v1"

default: Policy  # Fallback when no branch matches

branch_policies: map[string]Policy  # Branch overrides (optional)

# Policy structure:
Policy:
  required_workflows: []string
  optional_workflows: []string
  allow_bypass: boolean
  timeout_minutes: integer
  failure_behavior: "block" | "warn" | "allow"
  parallel_execution: boolean
  require_all_passing: boolean
  workflow_dependencies: map[string][]string
```

### Exit Codes

- `0` allows the local operation. This includes skips, dry runs, authorized bypasses and warning policies.
- `1` reports a policy load error or a blocking failure. Inspect diagnostics before retrying.

### File Locations

- [Active policy](../.ci-policy.yaml)
- [Hook implementation](../agm/cmd/agm-hooks/pre-merge-commit/main.go)
- [Workflow executor](../internal/ci/act/executor.go)
- [Hosted workflow guide](../.github/workflows/README.md)
