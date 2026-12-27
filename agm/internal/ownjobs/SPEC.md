# Own Jobs Benchmark Specification

<!-- Last audited at: 2026-12-26 -->

## Overview

`agm/internal/ownjobs` runs jobs from this repository's history again, with a
chosen coding tool, model and effort level, and scores the outcome. The jobs
are in [`evals/own-jobs`](../../../evals/own-jobs/README.md).

## Requirements

**OWNJOBS-01** When job files are loaded, the system shall reject an unknown or missing field, a repeated id, a second document in one file, a job whose role does not match the way it is graded, a job whose hidden tests or known answer are absent, and a named test that no hidden file defines.

**OWNJOBS-02** When an attempt starts, the system shall give the coding tool a workspace that holds the job's base commit, the commit before it, and no later history.

**OWNJOBS-03** While a coding tool or a graded test runs, the system shall hide the person's home folder, the temporary folders, every clone and worktree of the repository, the job files, and the results of earlier attempts, and shall make readable no more of these than the programs the attempt needs and what those run on.

**OWNJOBS-04** While a coding tool runs, the system shall refuse every network destination except the hosts of that tool's model provider, and shall record what it refused.

**OWNJOBS-05** While a graded test runs, the system shall refuse every network destination.

**OWNJOBS-06** If the operating system's sandbox cannot start, then the system shall stop the run and report the cause.

**OWNJOBS-07** When a coding tool starts, the system shall pass it a subscription sign-in and no other credential of the person's.

**OWNJOBS-08** If the only sign-in is a key billed per use and the caller has not allowed one, then the system shall refuse the run before the first attempt.

**OWNJOBS-09** When an attempt starts, the system shall give the coding tool a settings folder that holds nothing left by another attempt except the sign-in.

**OWNJOBS-10** When a coding job is graded, the system shall replace the test files of the packages under test with the hidden ones, and shall count the attempt as solved only when every named hidden test passes.

**OWNJOBS-11** When a review job is graded, the system shall count the attempt as solved only when one of the first findings, up to the job's limit, points at the lines of a known defect and matches all the patterns that name it.

**OWNJOBS-12** When an attempt reaches its time limit, the system shall interrupt the coding tool, so that it can still report what it used, and shall grade what it left behind.

**OWNJOBS-13** If the coding tool fails, or a model other than the one asked for answers, then the system shall record an error and not an unsolved attempt.

**OWNJOBS-14** Where the known answer or no change stands in for a model, the system shall grade it as it grades a model's attempt.

**OWNJOBS-15** When an attempt fails or the run is interrupted, the system shall keep what the attempt changed.

**OWNJOBS-16** If a coding tool ends without an account of what it used, then the system shall record the attempt's cost as unknown and not as zero.

**OWNJOBS-17** When an attempt is graded, the system shall use the programs and settings it started with, and none that the attempt left.

**OWNJOBS-18** If what an attempt prints, writes for the grader, or changes is longer than the system keeps, then the system shall mark it as cut short, shall count nothing in the part it kept as a pass, and shall take a cost it finds there for the least the attempt cost and not for the total. The patch kept for the reader is no part of the grade: the workspace itself is graded, whole.

**OWNJOBS-19** If a run is given tasks from anywhere but the job files, or a task that differs from the job of its name, then the system shall refuse it.

## BDD Traceability

- Feature: `agm/test/bdd/features/agm_diagnostics_package_guardrails.feature`
- Package tests: `agm/internal/ownjobs/*_test.go`
