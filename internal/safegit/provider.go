package safegit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

// Safegit reads a pull request through `gh pr ...` and GraphQL. A Claude Code
// cloud session refuses GraphQL, and with it every `gh pr` subcommand, and
// offers GitHub's REST API plus a few routes of its own. This file is the one
// place that chooses between the two: the gates call prViewJSON, allChecksJSON and
// requiredChecksJSON and parse the same JSON either way, so a gate cannot be
// stricter on one transport than on the other. The REST side is in
// provider_rest.go.

// cloudSessionEnv is set to "true" by Claude Code in its cloud sessions.
const cloudSessionEnv = "CLAUDE_CODE_REMOTE"

// RESTOnlySession reports whether this process runs where GitHub's GraphQL API,
// and so every `gh pr` subcommand, is refused.
func RESTOnlySession() bool { return os.Getenv(cloudSessionEnv) == "true" }

// prViewJSON returns the JSON object `gh pr view --json fields` prints.
func prViewJSON(ctx context.Context, prNum int, repo, fields string) ([]byte, error) {
	if RESTOnlySession() {
		return restPRView(ctx, prNum, repo, fields)
	}
	cmd := exec.CommandContext(ctx, "gh", "pr", "view",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", fields)
	cmd.WaitDelay = mergeConfirmationCommandWaitDelay
	return runCommand(cmd)
}

// allChecksJSON returns the name and state of every check on the pull request.
func allChecksJSON(ctx context.Context, prNum int, repo string) ([]byte, error) {
	if RESTOnlySession() {
		return restChecksJSON(ctx, prNum, repo, nil)
	}
	return runCheckCommand(exec.CommandContext(ctx, "gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", "name,state"))
}

// requiredChecksJSON returns the checks the provider holds the pull request to.
// GraphQL answers that itself; REST has no such answer, so it is worked out
// from the discovered policy, and checkProviderAgreement restores the
// provider's own verdict before a merge.
func requiredChecksJSON(ctx context.Context, prNum int, repo string, policy requiredCheckPolicy) ([]byte, error) {
	if RESTOnlySession() {
		return restChecksJSON(ctx, prNum, repo, &policy)
	}
	return runCheckCommand(exec.CommandContext(ctx, "gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--required", "--json", "name,state"))
}

// flakeChecksJSON returns every check with the link the flake valve reruns by.
func flakeChecksJSON(prNum int, repo string) ([]byte, error) {
	if RESTOnlySession() {
		return restChecksJSON(context.Background(), prNum, repo, nil)
	}
	return runCommand(exec.Command("gh", "pr", "checks",
		fmt.Sprintf("%d", prNum), "--repo", repo, "--json", "name,state,link"))
}
