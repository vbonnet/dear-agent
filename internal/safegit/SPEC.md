# Safe Git Specification

<!-- Last audited at: 2026-08-18 -->

**Version:** 1.3
**Status:** Baseline
**Scope:** `internal/safegit`.

## Overview

`internal/safegit` implements the policy core for safe local git operations:
pushes that cannot hang on GUI credential helpers, rebases that avoid protected
branches and audit outcomes, and merges that require CI, review-thread, soak,
and optional reviewer/flake gates. These functions back the sanctioned wrappers
used by agents instead of raw git or raw GitHub merge commands.

## EARS Requirements

**SAFEGIT-01** When a push uses `--mirror`, `--all` or `--tags`, the system shall refuse it before starting `git push`, with or without a force flag. For any other push with a force flag or force refspec, refuse unless read-only local checks establish the remote default branch and identify every affected branch as unprotected. The protected set includes `main`, `master`, the remote default branch and each exact branch name listed in the repeated `safegit.protectedbranch` configuration. Evaluate explicit targets, implicit destinations and named lease refs. An unresolved destination requires refusal. Passing this check does not override other checks or remote branch protection.

**SAFEGIT-02** When building push arguments, the system shall clear inherited credential helpers and install the GitHub CLI helper as the only helper.

**SAFEGIT-03** When a push, or the fetch of a rebase, exceeds its timeout, the system shall stop Git and return an error that states it did not complete, without needing a timeout command on the machine.

**SAFEGIT-04** When a rebase targets a protected branch, the system shall reject the rebase before invoking git.

**SAFEGIT-05** When safe rebase completes or fails, the system shall append an audit entry describing the outcome.

**SAFEGIT-06** When safe merge is invoked without a positive PR number or owner/repo, the system shall reject the request.

**SAFEGIT-07** When safe merge gates run on a branch with required CI checks, the system shall require every provider-effective required check to pass and shall not block on failed informational checks.

**SAFEGIT-08** When unresolved review threads exist and review checks are not skipped, the system shall block the merge.

**SAFEGIT-09** When the PR head commit has not met the minimum soak time, the system shall block the merge.

**SAFEGIT-10** When break-glass merge is requested without an interactive TTY or adequate reason, the system shall refuse the merge.

**SAFEGIT-11** When repo safe-merge configuration is malformed, the system shall fail loudly before running merge gates.

**SAFEGIT-12** When configured flaky checks fail for the first allowed occurrence, the system shall request the sanctioned rerun before treating the check as a hard block.

**SAFEGIT-13** When an exact-head provider merge is confirmed for a local branch, the system shall attempt caller-cancelable, bounded linked-worktree removal before conservative local-branch deletion without depending on the continued existence of the invoking worktree, and shall report cleanup failures as warnings without changing the confirmed provider merge result.

**SAFEGIT-14** When the effective required-check policy cannot be completely discovered, the system shall block the merge before classifying CI results.

**SAFEGIT-15** When the effective base-branch policy is authoritatively known to require no CI checks, the system shall require every reported CI check to pass.

**SAFEGIT-16** When multiple branch policies apply, the system shall enforce the union of their required CI contexts and shall treat an unreported required context as pending.

**SAFEGIT-17** When a required CI context is scoped to a provider integration, the system shall use the provider's integration-aware required-check classification rather than context text alone, and shall block when multiple integration identities sharing one context cannot be proven independently.

**SAFEGIT-18** When an applicable required workflow cannot be proven complete, the system shall block the merge.

**SAFEGIT-19** When the provider's effective required-check projection contains a context absent from the discovered branch policy, the system shall block the merge as an incomplete-policy disagreement.

**SAFEGIT-20** When the provider returns valid check JSON with a documented failed-check or pending-check status exit, the system shall classify the returned checks rather than treating the status exit as a query failure.

**SAFEGIT-21** When classic branch protection repeats an app-scoped required context in both its legacy contexts and canonical checks fields, the system shall preserve only the canonical app-scoped identity.

**SAFEGIT-22** When another repository component needs required-check classification, the system shall expose and reuse one context-aware effective-policy projection with normalized passing, pending, and failing statuses.

**SAFEGIT-23** When the discovered policy is authoritatively empty and the provider reports that no required checks exist, the system shall accept the empty projection and shall preserve conservative validation of every reported check at the merge gate.

**SAFEGIT-24** When a shared required-check consumer classifies a pull request whose effective policy is authoritatively empty, the system shall project every reported check so repair classification and the merge gate apply the same conservative verdict.

**SAFEGIT-25** When a push request contains a bundled short-option cluster whose letters include `f` (`-uf`, `-fu`, `-vfq`), the system shall classify it as a force flag, since git accepts clustered short options and `-f` is `git push`'s only short option spelled with an `f`.

**SAFEGIT-26** When a short-option cluster contains a value-taking option (`-o`), the system shall stop scanning at that letter, since the remainder of the word is the option's value rather than further options.

**SAFEGIT-27** When a push request contains a bare `--` separator, the system shall treat subsequent arguments as repository or refspec operands. A refspec beginning with `+` still requests a forced update, so the destination checks in SAFEGIT-01 apply.

**SAFEGIT-28** When a push request contains any prefix of a history-overwriting long option (`--m`, `--forc`, `--force-w`), the system shall classify it as a force flag, since git's parse-options resolves unambiguous abbreviations; the system shall match by prefix rather than reproduce git's ambiguity rules, because over-blocking an abbreviation git itself rejects is safe while under-blocking overwrites remote history.

**SAFEGIT-29** When a commit that a push would publish contains a Claude Code session identifier or session permalink in its message, the system shall refuse the push and shall report each offending commit with its matched references.

**SAFEGIT-30** When the set of commits a push would publish cannot be determined, the system shall report the skipped scan on the diagnostic stream and shall allow the push to proceed.

**SAFEGIT-31** When a pull request belongs to a stack and clears every merge gate, the system shall complete the merge at the exact gated head, since a pull request that satisfies every gate shall not be left unmergeable by the provider interface the system chose.

**SAFEGIT-57** When the caller supplies an expected head commit or target branch, the system shall refuse before the provider merge command if the observed head or target differs from the corresponding expectation.

**SAFEGIT-32** When the system cannot determine which merge interface a pull request requires, the system shall block the merge rather than assume one, since either assumption can merge through a path the provider refuses.

**SAFEGIT-33** When the system merges a pull request, the base-freshness proof shall be the last provider observation the system makes before the merge, since any intervening round trip lets the target branch advance unobserved for that call's duration and voids the proof.

**SAFEGIT-34** When a merge attempt fails or remains incomplete, the system shall report the interface it actually used, since naming an operation that was never attempted hides the actionable failure.

**SAFEGIT-35** When the system completes a merge through an interface that does not itself delete the merged head branch, the system shall observe whether that branch still exists in the repository holding it and shall report a branch that survives, rather than deleting it, since the provider offers no atomic conditional deletion and a configured auto-deletion setting records an intention rather than an outcome.

**SAFEGIT-36** When a provider merge command exits nonzero while the request may still have been accepted, the system shall poll for the merge at the exact gated head within a bounded window before classifying the attempt as failed, since an out-of-band merge is commonly still pending at the first observation and a lost response would otherwise skip cleanup and invite a retry of a merge that already completed.

**SAFEGIT-37** When the system cannot read a merged head branch and the credential's authority to read that repository's refs is unproven, the system shall report the outcome as unknown rather than as deleted, since the provider answers alike for a ref that is absent and one the credential may not read, and repository metadata access does not establish ref-read access.

**SAFEGIT-38** When caller cancellation races provider acceptance, the system shall still poll for the merge at the exact gated head within the bounded indeterminate window, since a probe that carries the cancellation answers the question with the very condition that made the outcome indeterminate and would report failure on a merge that already completed. This holds whether the provider command exited nonzero or exited zero and the caller was canceled before completion was observed.

**SAFEGIT-39** When the bounded indeterminate probe observes that the pull request merged at a head other than the gated one, the system shall report that exact-head mismatch as the failure, since only a reported mismatch is terminal and substituting the provider command's error downgrades a safety violation into a retryable failure.

**SAFEGIT-40** When a merge-completion read fails because the credential is expired, revoked, or lacks the required access, the system shall report that denial immediately rather than continue polling, since repeating a denied request cannot change its answer and only delays the actionable failure. A bare HTTP 403 or a rate-limit answer shall not count as a denial, and a denial found by the indeterminate probe shall be reported as the failure rather than the provider command's error, and watch mode shall stop on it rather than rerun the gates. When the merge command itself exits with an explicit denial on its diagnostic output, the system shall report that denial without starting the indeterminate probe.

**SAFEGIT-41** When a name-only consumer requests effective required-check contexts for a branch, the system shall return a non-nil complete set after every policy layer resolves and shall fail closed for incomplete discovery, required workflows, or integration-scoped identities.

**SAFEGIT-42** When an expected reviewer has no passing review, the system shall accept that reviewer's own status comment showing a finished review of the pull request's head commit, and shall not accept one that a different account posted, that covers another commit while freshness is required, that is unfinished, that is not exactly one well-formed state marker in its own place, or that is not the only such status, since some review bots post a review only when they have findings and would otherwise never satisfy the gate on a clean pull request.

**SAFEGIT-43** When a merge attempt fails before the provider merge command runs, the system shall mark the error as not requested, keep its original message, and print one line naming the PR and why the attempt stopped; a failure from the merge command or its confirmation shall not carry that mark, since the provider may have accepted the request.

**SAFEGIT-44** When the provider's reply is a pull request object for the requested pull request and its stack field is absent or null, the system shall treat the pull request as not part of a stack and use the ordinary merge interface; when the reply is not such an object, names another pull request, or carries a stack value that is neither an object nor null, the system shall block the merge as undetermined, since the provider sends the stack object only for pull requests in a stack.

**SAFEGIT-45** When watch mode encounters a failed gate before issuing a merge request, the system shall retry eligible gates until cancelled or timed out. Once the provider merge command runs, the system shall return the transaction's confirmation result without issuing another merge request.

**SAFEGIT-46** While the session cannot use the provider's GraphQL interface, the system shall answer every merge gate from the provider's REST interface, and shall block the merge when an answer is refused, incomplete, or about another pull request, since an omission would read as a passing gate.

**SAFEGIT-47** While required checks are worked out over REST, the system shall count only the newest run of a check per app, workflow, and event, shall count an unfinished run as pending, shall ignore a workflow run that a newer run has replaced or that an event GitHub does not evaluate started, and shall accept a context scoped to an integration only from that integration's own check run.

**SAFEGIT-48** While required checks are worked out over REST, when every other gate before base freshness has passed, the system shall block the merge unless the provider itself reports the pull request as mergeable or only behind its base, since REST carries no provider verdict on which checks are required.

**SAFEGIT-49** While the session cannot use the provider's GraphQL interface, when an unstacked pull request is merged, the system shall request one squash merge over REST pinned to the exact gated head.

**SAFEGIT-50** While the session cannot use the provider's GraphQL interface, when open review threads block a merge, the system shall name `resolve-review-threads` as the way to resolve them, as it does elsewhere, and shall not name the provider route that resolves a thread without checking its answer.

**SAFEGIT-51** While the session cannot use the provider's GraphQL interface, when review threads are listed, the system shall join the session's thread list with the pull request's review comments, shall fail when a thread or an opening comment is in only one of them, and shall mark a thread whose replies differ between them, since a decision on its last comment could miss one.

**SAFEGIT-52** While the session cannot use the provider's GraphQL interface, when open pull requests are listed, the system shall read every page of the provider's REST list, shall fail when a page or a pull request is incomplete or listed twice, and shall report a pull request as coming from another repository unless the provider names its head repository as this one.

**SAFEGIT-53** While the session cannot use the provider's GraphQL interface, when a consumer asks for one pull request's author, labels, or origin, the system shall answer from the provider's REST interface in the form its GraphQL client prints, and shall fail when the reply has no list of labels, since a label can hold a merge.

**SAFEGIT-54** When a pull request to merge has open pull requests below it in its stack, the system shall name them and refuse the merge unless the operator asked for the stack, since the provider merges them along with it.

**SAFEGIT-55** When the operator asks for the stack, the system shall check every open pull request below the requested one against the same gates and base freshness before it asks for the merge, shall refuse the merge when one fails, was closed without merging or moved meanwhile, shall end those checks with the comparison of the lowest one with the target branch, and shall write an audit entry for each one merged.

**SAFEGIT-56** When a pull request in a stack does not contain its live base, the system shall report how to rebase the stack and shall not request a branch update, since the merge commit of an update leaves a stack that the provider does not merge.

**SAFEGIT-58** When `.safe-merge.yml` lists required personas, the system shall merge only after each of them has reviewed the diff of the pull request, and of every open one below it that merges along with it, and reported no CRITICAL or HIGH finding, whichever model backend answered. After a new review the system shall check every other gate again, and it shall refuse the merge when a base or head differs at the final freshness proof from what was reviewed.

**SAFEGIT-59** If a required persona's review cannot run for want of a sign-in or a usable backend, breaks, or cannot be recorded, then the system shall block the merge, name the persona or the failure, and stop watching rather than ask again, and shall report a caller's own cancellation or deadline as such.

**SAFEGIT-60** When a persona has already reviewed the same diff in the same repository under the same instructions, the system shall reuse its newest recorded review, and shall ask for a new one when any of those changes, when the record is not a complete review by that persona, or when a later part of the record log cannot be read.

**SAFEGIT-61** If an entry in the list of personas is empty, unknown, repeated, or cannot block, then the system shall reject the configuration.

## BDD Traceability

- Feature: `agm/test/bdd/features/local_development_guardrails.feature`
- Feature: `agm/test/bdd/features/agm_supervision_recovery_guardrails.feature`

## Test Traceability

- Unit package: `internal/safegit`
