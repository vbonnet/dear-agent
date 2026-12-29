package safegit

import (
	"context"
	"fmt"
	"os/exec"
)

// These are the reads of a pull request the gates share. Each returns the JSON
// gh prints, so how the answer is fetched is decided in this file alone.

// prViewJSON returns the JSON object `gh pr view --json fields` prints.
func prViewJSON(ctx context.Context, prNum int, repo, fields string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "view",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", fields)
	cmd.WaitDelay = mergeConfirmationCommandWaitDelay
	return runCommand(cmd)
}

// allChecksJSON returns the JSON array `gh pr checks --json fields` prints.
func allChecksJSON(ctx context.Context, prNum int, repo, fields string) ([]byte, error) {
	return runCheckCommand(exec.CommandContext(ctx, "gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", fields))
}

// requiredChecksJSON returns the checks the provider holds the pull request to.
func requiredChecksJSON(ctx context.Context, prNum int, repo string) ([]byte, error) {
	return runCheckCommand(exec.CommandContext(ctx, "gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--required", "--json", "name,state"))
}

// flakeChecksJSON returns every check with the link the flake valve reruns by.
func flakeChecksJSON(prNum int, repo string) ([]byte, error) {
	return runCommand(exec.Command("gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", "name,state,link"))
}
