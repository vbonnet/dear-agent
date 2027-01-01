# Merge Loop Command Specification

<!-- Last audited at: 2026-07-09 -->

## Overview

`cmd/mergeloop` adapts GitHub, safe-rebase, safe-merge, review-thread, and AGM
session operations to the persistent merge-loop policy engine.

## EARS Requirements

**MLC-01** When `tick` mode is selected, the command shall perform one idempotent policy pass; when `run` mode is selected, it shall repeat until cancellation.

**MLC-02** When pull-request checks are normalized, the command shall consume the shared safegit effective required-check projection and shall exclude advisory rollup history from repair classification.

**MLC-03** When a pull request is behind, the command shall rebase it only through `safe-rebase --pr --repo`, and shall report an error rather than fall back to an unguarded update-branch when `safe-rebase` is not installed.

**MLC-29** When `tick` or `run` is invoked without an update limit, the command shall keep at most two behind pull requests up to date at a time.

**MLC-04** When a green pull request is merged, the command shall delegate irreversible execution to the shared safe-merge library.

**MLC-05** When known bot review threads remain unresolved, the command shall resolve only bot-authored threads and shall never resolve human-authored threads. A thread counts as bot-authored only when every comment in it — not merely the first — is from a known bot; a human reply anywhere in the thread, even after a bot's opening comment, disqualifies it from auto-resolution. In addition, the command shall resolve a bot-authored thread only when every comment in it carries a recognised advisory severity marker; a thread carrying a blocking marker, or any marker the command does not recognise, shall be withheld from auto-resolution.

**MLC-06** When agent spawning is disabled or its selected harness lacks usable credentials, the command shall defer and audit the repair rather than blocking later pull requests.

**MLC-07** When a repair agent is enabled, the command shall pass the selected harness and optional model to `agm session new` without a Claude-specific credential precondition.

**MLC-08** When `--agent-model` names Anthropic, OpenAI, Gemini, GLM, DeepSeek, Nemotron, or Qwen models, the command shall preserve that identifier for AGM's shared model validation.

**MLC-09** When dry-run mode is enabled, the command shall classify and report without rebasing, merging, resolving threads, or spawning sessions.

**MLC-10** When a child command exceeds its operation timeout, the command shall terminate it and return a contextual timeout error.

**MLC-11** When safegit returns a normalized required-check status, the command shall map each known status one-to-one into the merge-loop verdict model and shall reject an unknown status.

**MLC-12** When one pull request's effective required-check projection cannot be produced, the command shall mark only that pull request as pending and shall continue normalizing later independent pull requests.

**MLC-13** When the open pull-request count exceeds the configured cap, the command shall return metadata for backpressure detection without running any per-pull-request required-check projection.

**MLC-14** When the shared effective required-check policy is authoritatively empty, the command shall classify every reported check instead of treating the pull request as green.

**MLC-15** When listing open pull requests, the command shall act only on pull requests whose head branch is in the repository itself and whose author is the repository owner or Dependabot and whose target is the repository's default branch; a pull request from a fork, from any other author, with no reported author, or stacked on another pull request's branch shall be left alone.

**MLC-16** When a bot review thread is withheld from auto-resolution on severity grounds, the command shall record a distinct audit event naming the withheld count, so the withholding is observable rather than silent.

**MLC-17** When a green pull request is about to be merged, the command shall independently re-read that pull request's review threads and shall refuse the merge if any bot thread carries a blocking severity marker and has no human reply, regardless of whether that thread is already marked resolved.

**MLC-18** When the independent review-thread merge gate cannot be evaluated, the command shall refuse the merge and audit the refusal, and shall never treat an unavailable gate as an absence of findings.

**MLC-19** When invoked with the `threads` mode, the command shall report how one pull request's review threads classify and whether the independent review-thread gate would refuse, shall not report a verdict for the state, CI, soak, reviewer or base-freshness gates that safe-merge applies separately, and shall perform no mutation.

**MLC-20** When the repository pause variable is configured, the command shall treat a missing variable as not paused, a value of 1, true, yes, on or paused (case-insensitive) as paused, any other value as not paused, and any other read failure as paused.

**MLC-21** When `tick` or `run` is invoked without cap or kill-switch flags, the command shall cap merges at one per pass, and shall honour the pause file in the dear-agent state directory, the `mergeloop-paused` label and the `MERGELOOP_PAUSED` repository variable.

**MLC-22** When the rebase command exits unsuccessfully with a diagnostic on stderr, the command shall report its exit status and a bounded, single-line UTF-8 excerpt of the diagnostic.

**MLC-23** When safe-merge reports that a merge attempt stopped before the merge request, the command shall treat the merge as not started, so a pull request that fails a late gate on every pass cannot use up each pass's merge; any failure without that report, whatever its wording, shall count as a started merge, since the provider may have accepted the request.

**MLC-24** While the session cannot use the provider's GraphQL interface, the command shall list open pull requests and read each trusted one that is not a draft over REST, shall apply to them every rule of this specification, shall treat a pull request as having changes requested while any reviewer, with write access or not, has requested them and neither approved it later nor had that request dismissed, since REST gives no review decision, and shall keep a pull request pending when it cannot be read in full.

**MLC-25** While the session cannot use the provider's GraphQL interface, the command shall read and resolve review threads through the routes the session offers, shall apply to them every rule of this specification, shall take a comment's update time as its last edit, since REST has no edit history, shall treat a thread that it cannot read whole as truncated, and shall fail the read when a comment has no text or no time.

**MLC-26** When the pause label is configured, the command shall treat the label on any open issue or pull request as paused, and any failure to read it, a name with a comma included, as paused, since the provider reads a comma as two labels.

**MLC-27** While the session cannot read repository variables, when the pause variable is configured, the command shall treat the switch as unreadable, and shall name the switches in use that it can read and the flag with which a person can choose to rely on them, or shall ask for one when none is in use.

**MLC-28** While a job that failed in a workflow run for a push to the repository's default branch in the last 14 days has not been cleared, the command shall treat the loop as paused and shall name the workflow, commit and job, so that nothing merges on top of a break. A failure is cleared when the same job passes in a later run of that workflow on the branch, when a repeat of the failed run passes as a whole, when a later scheduled or hand-started run of the workflow does, or when the workflow is removed or turned off. A later run that skipped or cancelled the job, or has not finished, clears nothing, however many there are, and neither does a repeat of the failed run that was cancelled, has not finished or failed without that job. When the runs or jobs cannot be read in full, or no run for a push has passed in those 14 days, the command shall treat the state as unreadable.

**MLC-30** When `--require-reviews` is set, the command shall require clean latest Codex and Gemini results on the head or an earlier commit with the identical diff against the PR's target branch. Results from before the PR last changed its target branch, or that branch's history was rewritten, do not count. Only the owner or repository workflow may post Gemini's verdict. Missing times and conflicting simultaneous results hold the merge. A completed Codex summary explicitly reporting no findings can establish coverage. A finding on the same commit requires a fresh clean receipt and the separate thread checks still apply. Any active security review must finish cleanly on that commit. Dependabot PRs need neither review. An owner's request for changes holds any PR until dismissal or later owner approval.

## BDD Traceability

- Feature: `agm/test/bdd/features/root_lifecycle_command_guardrails.feature`
- Package tests: `cmd/mergeloop/*_test.go`
