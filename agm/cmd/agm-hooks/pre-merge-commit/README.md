# pre-merge-commit Git Hook

This optional hook evaluates the **target branch** against the
[local policy](../../../../.ci-policy.yaml). It can run workflows through
[act](../../../../internal/ci/act/executor.go) for a `pull_request` event.
A local result cannot establish the status of [hosted CI](../../../../.github/workflows/README.md).
Check the required jobs and CI Gateway for the PR's current head.

## Check the installation

Run from the checkout root. Inspect the configured path before changing
anything. A linked worktree may share hooks with other checkouts.

```bash
git -C "$PWD" rev-parse --git-path hooks/pre-merge-commit
go run ./agm/cmd/agm-hooks/pre-merge-commit --help
```

Check whether the reported file exists and is executable. Leave managed
hooks in place. Building the package does not install it. See the
[configuration guide](../../../../docs/CI_GATES.md#quick-start) for the
checked-in targets and the distinction between local and hosted checks.

## Test the hook

```bash
go test -cover ./agm/cmd/agm-hooks/pre-merge-commit
go test ./internal/ci/...
```

In a disposable checkout with a pending merge, run the following command
with bypass unset to inspect the selected policy without executing jobs.

```bash
go run ./agm/cmd/agm-hooks/pre-merge-commit --dry-run --verbose
```

Look for the expected target branch, loaded file and workflow list. Outside a
merge the hook can exit successfully without validating the configuration.
A fast-forward does not create a merge commit. Check the installed version's
handling of automatic merges and worktrees before relying on it.

## Interpret the result

- Exit zero permits the operation. A skip, dry run, authorized local bypass
  or warning can also produce zero. Preserve the output for diagnosis.
- A policy error or blocking failure returns one. A manual invocation can
  run `git reset --merge` on failure and lose staged conflict resolutions.
  Use an isolated checkout and preserve any work first.

For a real workflow run, verify `act --version`, the runner environment and
the workflow paths relative to `.github/workflows/`. Container jobs also
need a working Docker context. Only execute trusted workflows.

See the [hook contract](./SPEC.md) and
[testing guide](../../../../docs/CI_GATES.md#testing-and-debugging).
