# Cloud Gemini Review Command Specification

<!-- Last audited at: 2027-01-01 -->

## Overview

`cmd/cloud-gemini-review` lets Gemini review pull requests from a scheduled run
in Google's cloud, on the owner's Google AI plan and with no computer of the
owner switched on. The model in that run reads untrusted text, so this command
picks the pull request and writes the lines that the gates read. The model only
writes the text.

`README.md` in this directory holds the cloud setup, and says what a tricked
model could still do.

## EARS Requirements

**CLOUDREV-01** When asked for the next pull request, the command shall pick at random one of the open pull requests that wait for a Gemini review and that the configured owner opened from a branch of the repository itself, so that one whose review keeps failing does not hold up the others.

**CLOUDREV-02** If the owner has submitted a review whose first line is "Reviewed head:" with the head commit and whose sixth line is "Base SHA:" with the current base commit, and it was not dismissed, then the command shall not pick the pull request.

**CLOUDREV-03** While the head commit is younger than the configured wait, the command shall not pick the pull request, so that a faster reviewer can go first.

**CLOUDREV-04** If GitHub does not give the whole diff because of its size, or the diff is over 750,000 bytes, then the command shall skip the pull request and say so, because a review must cover the complete diff. If GitHub gives no diff for another reason, then the command shall exit non-zero, so that an outage does not read as nothing to review.

**CLOUDREV-05** When the command picks a pull request, the command shall write one input file with the review rules, the repository's rules from the base commit, and the diff marked as untrusted.

**CLOUDREV-06** When no pull request needs a review, the command shall print "NOTHING TO REVIEW", leave no input file, and exit zero.

**CLOUDREV-07** If the review is empty, is over 60,000 characters, has a "Reviewed head:" line, or does not have exactly one line that reads "Gemini verdict: clean" or "Gemini verdict: findings", then the command shall post nothing and exit non-zero.

**CLOUDREV-08** If the head, the base or the state of the pull request changed since it was picked, or it got a Gemini review meanwhile, then the command shall post nothing and say so.

**CLOUDREV-09** When the command posts a review, the command shall write the reviewed commit, the reviewer, the base and the input claim itself, and shall post it as a comment on the picked commit, never as an approval or a request for changes.

**CLOUDREV-10** The command shall send requests to the GitHub API host only and shall not follow redirects.

**CLOUDREV-11** The command shall build from `main.go` alone with Go 1.24 and the standard library, because the cloud machine reaches no module proxy.

**CLOUDREV-12** When a pull request changes this command, the merge loop shall leave the merge to a person, because the cloud builds the command from `main` and hands it a GitHub token.

## BDD Traceability

- Feature: `agm/test/bdd/features/quality_command_guardrails.feature`
- Package tests: `cmd/cloud-gemini-review/main_test.go`
- Merge classification (CLOUDREV-12): `internal/mergeloop/carveout_test.go`
