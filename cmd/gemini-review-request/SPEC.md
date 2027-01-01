# Gemini Review Request Command Specification

<!-- Last audited at: 2026-12-30 -->

## Overview

`cmd/gemini-review-request` sends one prepared review request to the Gemini
API for `.github/workflows/gemini-review.yml`, which posts the file that the
command writes. Its job is to never let a refusal pass as a review, and to say
what Google refused.

## EARS Requirements

**GEMREQ-01** When Gemini answers with a complete review, the command shall write its text to the output file and exit zero.

**GEMREQ-02** If there is no complete review for any reason, then the command shall write no output file, print one error titled "Not reviewed by Gemini" that states the reason, and exit non-zero.

**GEMREQ-03** When Google refuses a request and names quotas, the command shall log the name, limit, and region of each one.

**GEMREQ-04** If a quota that refused the request has a limit of zero, then the command shall not send the request again.

**GEMREQ-05** While fewer than four requests were sent, when Google answers with HTTP 429 or a server error and no named limit is zero, the command shall wait one minute and send the request again.

**GEMREQ-06** If a request ends without an answer, then the command shall not send it again, because Google may already have done the work.

**GEMREQ-07** The command shall send the API key only to the Gemini API host, shall not follow redirects, and shall never print the key.

**GEMREQ-08** When the command prints text that Google sent, the command shall print it on one line, so that it cannot start a workflow command.

## BDD Traceability

- Feature: `agm/test/bdd/features/quality_command_guardrails.feature`
- Workflow: `.github/workflows/gemini-review.yml`
- Package tests: `cmd/gemini-review-request/main_test.go`
