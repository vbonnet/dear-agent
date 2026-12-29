# Cloud sessions

A cloud session starts without this repository's safe commands, whichever agent
runs in it.

## Set up

1. Build the commands from the repository root:

   ```bash
   go install ./cmd/safe-push ./cmd/safe-pr ./cmd/safe-merge ./cmd/pr-blockers ./cmd/resolve-review-threads ./wayfinder/cmd/wayfinder
   ```

2. Add `~/go/bin` to `PATH`.
3. Work in a linked worktree, as `safe-pr` requires.

## Claude Code

GitHub refuses GraphQL calls from a Claude Code cloud session.
`CLAUDE_CODE_REMOTE=true` marks one.

- The commands use GitHub's REST API and keep the same checks. A raw `gh api`
  call skips those checks.
- `safe-pr` runs `make preflight` and `make test-affected`, because the full
  preflight does not pass there yet. It opens drafts only, and CI runs the rest.
- `resolve-review-threads` names threads by IDs that start with `rest/`, which
  work only in a cloud session. REST has no edit history, so a comment's update
  time stands in for it.

## Codex, Gemini, and others

The commands use GraphQL there, as on a laptop, so the session needs:

- `gh`, and network access to `api.github.com` that allows `POST`.
- `GH_TOKEN` with write access to pull requests and contents. GitHub asks for
  both before it lets a token resolve a review thread.

`resolve-review-threads list <owner> <repo> <pr>` shows whether GitHub answers.
