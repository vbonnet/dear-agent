#!/usr/bin/env bash
# Validate the checked-in policy using a real pending merge, without running act.
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd -- "$root"
scratch="$(mktemp -d "${TMPDIR:-/tmp}/ci-gates.XXXXXXXX")"
trap 'rm -rf -- "$scratch"' EXIT
scratch="$(cd -- "$scratch" && pwd)"

go test -short -count=1 ./internal/ci/... ./agm/cmd/agm-hooks/pre-merge-commit
go build -o "$scratch/pre-merge-commit" ./agm/cmd/agm-hooks/pre-merge-commit
"$scratch/pre-merge-commit" --help >/dev/null
cp -f .ci-policy.yaml "$scratch/checked-in.yaml"

# Keep caller Git settings, hooks, repository pointers and policy overrides
# out of the fixture. No changes are made to the caller's index or hook path.
env -i HOME="$scratch" PATH="$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 \
    bash -eu -o pipefail <<'CHECK'
repo="$HOME/repo"
mkdir -p "$repo" "$HOME/empty"
fixture_git() {
    git -C "$repo" -c core.hooksPath="$HOME/empty" -c user.name=fixture \
        -c user.email=fixture@example.invalid -c maintenance.auto=false "$@"
}
fixture_git init -q --template="$HOME/empty" --initial-branch=main
fixture_git commit -q --allow-empty -m base
fixture_git switch -q -c topic
fixture_git commit -q --allow-empty -m topic
fixture_git switch -q main
fixture_git merge --no-ff --no-commit topic

cd -- "$repo"
cp -f "$HOME/checked-in.yaml" .ci-policy.yaml
plan="$("$HOME/pre-merge-commit" --dry-run --verbose)"
printf '%s\n' "$plan"
if ! grep -Eq '^  - [^[:space:]]+' <<<"$plan"; then
    echo "No workflow was selected for main" >&2
    exit 1
fi

# A successful no-op outside a merge cannot satisfy this negative control.
printf 'version: [\n' >.ci-policy.yaml
if "$HOME/pre-merge-commit" --dry-run --verbose >"$HOME/invalid.log" 2>&1; then
    echo "Malformed policy was accepted" >&2
    exit 1
fi
if ! grep -Fq 'Failed to load CI policy' "$HOME/invalid.log"; then
    echo "Malformed policy failed for an unexpected reason" >&2
    cat "$HOME/invalid.log" >&2
    exit 1
fi
echo "The target policy selected workflows and rejected invalid YAML."
CHECK
