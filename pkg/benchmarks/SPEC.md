# Coding Benchmark Suite Specification

<!-- Last audited at: 2026-12-26 -->

## EARS Requirements

**BENCHMARKS-01** When a suite is registered, the system shall reject duplicate suite identity and provide deterministic lookup and listing.

**BENCHMARKS-02** When the default registry initializes, the system shall expose SWE-bench Lite, SWE-bench Verified, SWE-Atlas, VibeBench, and own-jobs suites.

**BENCHMARKS-03** When benchmark tasks are loaded from JSON arrays or NDJSON, the system shall validate shape, suite filtering, limits, and line-addressable malformed input.

**BENCHMARKS-04** When a run executes, the system shall preserve the supplied model identifier and execution mode without restricting the model family.

**BENCHMARKS-05** When cost reaches the configured budget, the system shall stop scheduling additional tasks, and shall record each planned attempt that it did not start as not started, with the reason, and not as an attempt.

**BENCHMARKS-06** When no real executor is configured, the system shall mark tasks errored instead of reporting false solved results.

**BENCHMARKS-07** When results are summarized or compared, the system shall compute solve, cost, token, and regression deltas and reject mismatched suites.

**BENCHMARKS-08** When results are persisted, the system shall round-trip their schema and encode non-finite cost-per-solved safely, and when they are read, the system shall sum their tasks up again instead of trusting the stored summary.

**BENCHMARKS-09** While any supported harness runs Anthropic, OpenAI, Gemini, GLM, DeepSeek, Nemotron, or Qwen models, the system shall preserve identical suite and result semantics.

**BENCHMARKS-10** When a run asks for several samples, the system shall attempt every task once before it attempts any task again.

**BENCHMARKS-11** When a results directory is configured, the system shall write the results before the first attempt and after each one, so that an interrupted run keeps what it finished, and shall never leave a partly written file or replace another run's results.

**BENCHMARKS-12** When runs of several samples are compared, the system shall treat a task as solved only when more than half of its attempts solved it, counting an attempt that ended in an error as one that did not, and one that was not started as none.

**BENCHMARKS-13** When results are ranked, the system shall group attempts by role, coding tool, model, effort level, and mode, order each role by solve rate and then by cost per solved attempt, and leave attempts that ended in an error out of the solve rate.

**BENCHMARKS-14** If the cost of an attempt is unknown, then the system shall start no further attempt under a budget, and shall report no cost per solved attempt and no cost difference for the runs it is part of.

**BENCHMARKS-15** When two runs are compared, the system shall compare the tasks that both tried, giving each the same weight in the solve rate, and shall name the tasks that only one of them tried.

**BENCHMARKS-16** If a run cannot write its results, then the system shall start no further attempt, shall report the attempts it finished, and shall end with an error.

## BDD Traceability

- Feature: `agm/test/bdd/features/evaluation_control_parity.feature`

## Test Traceability

- Unit package: `pkg/benchmarks`
