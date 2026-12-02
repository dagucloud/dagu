# RFC 035: Run IDs for Enqueued Runs

- **Status:** Proposed
- **Date:** 2026-12-02
- **Affected areas:** `spec` and `ir` (`run_id`, `if_exists`, and
  `max_attempts` on `dag.enqueue`), `runtime/builtin` (`dag`), `queue`
  (retry admission), `persis` (a retry count on runs), Spec 018,
  `conformance`, and `docs`

## Summary

`dag.enqueue` names the run it creates from the parent run, so a later
parent cannot find a run that an earlier one started. This RFC lets the
author choose the run ID. A step that finds a run under that ID starts
nothing, or retries the run when it failed, up to a limit.

## Problem statement

A dispatcher DAG runs every 15 minutes, lists pull requests, and enqueues
one review per PR head. A review takes up to four hours. Each dispatcher
run must know whether a head was already reviewed, is being reviewed, or
failed and deserves one more try.

`dag.enqueue` derives the child run ID from the parent run's ID, the step,
and the params (`GenerateSubDAGRunIDForTarget`, `internal/runtime/eval.go`).
The next dispatcher run is a different parent, so it derives a different
ID and enqueues a second review. Authors keep the review state elsewhere,
such as GitHub commit statuses counted by a shell script, or run the
dispatcher and the review in one DAG, so a long review blocks the dispatch.

## Goals

1. A step enqueues a run under an ID it chooses.
2. A run that exists under that ID is not enqueued again.
3. A failed run is retried a bounded number of times, and steps that race
   on one ID create one run and admit at most one retry of an attempt.

## Non-goals

- **Author-chosen IDs for `dag.run`.** Its children are sub-runs stored
  under the parent's root run, so an ID there names nothing outside that
  root run.
- **Run identity beyond history retention.**
- **Comparing the params of an existing run with the request.** The run ID
  names the request.

## Design

```yaml
- id: start_review
  action: dag.enqueue
  with:
    dag: pr-review
    params:
      pr: ${steps.pick.outputs.pr}
      head: ${steps.pick.outputs.head}
    run_id: pr-${steps.pick.outputs.pr}-${steps.pick.outputs.head}
    if_exists: retry
    max_attempts: 2
```

### The ID

- `run_id` applies to `dag.enqueue` only. `dag.run` refuses it.
- It follows the rules for dag-run IDs: ASCII letters, digits, `-`, and
  `_`, at most 64 characters. It is resolved when the step starts, and an
  invalid value fails the step before anything is enqueued.
- `if_exists` and `max_attempts` without `run_id` are refused.
- The author builds the ID from every value that defines the request, as
  the example does from the PR number and the head commit. Dagu does not
  compare params.

### `if_exists`

When no run of the target DAG has the ID, the step creates and enqueues
one. When a run has it:

- `skip`, the default, starts nothing. The step succeeds and publishes the
  existing run's status.
- `retry` retries the run when its latest attempt failed or was aborted
  and the run has not reached `max_attempts`. Otherwise it acts as `skip`.

A run is not retried, and `retry` acts as `skip`, when:

- it is queued, running, waiting, succeeded, partially succeeded, rejected,
  or not started;
- its DAG-level preconditions were not met, since the check would fail
  again;
- its retry is disabled.

A run that a person stopped is aborted and is retried too. Dagu does not
record who stopped a run.

A re-execution of the step, by `retry_policy`, a step retry, or a repeat,
applies `if_exists` to the runs it created before, as to any existing run.

### Races

- Of the steps that try to create one ID, one creates the run. The others
  find it and apply `if_exists`.
- A step reports an existing run only after its creation has finished. If
  another step is still creating it, the step waits briefly and looks
  again, and fails if the creation has not finished.
- Of the steps that try to retry one attempt, one is admitted. The others
  act as `skip` and publish the new status. A step also acts as `skip`
  when the previous attempt is still finishing, so a later step retries the
  run. Any other admission error fails the step.

### Counting attempts

- `max_attempts` is required with `retry`, from 2 to 100, and refused with
  `skip`. It counts the first attempt and the retries that `if_exists`
  admitted.
- Retries by a person, by the target DAG's own `retry_policy`, and resumes
  after an approval do not count.
- The run's status gains a retry count, raised when `if_exists` admits a
  retry, in the same atomic step as the admission. A retry admitted by
  `if_exists` does not use the target DAG's own retry budget.

### Outputs

The step's stdout keeps today's fields (`name`, `dagRunId`, `params`,
`parallelItem`, `queue`, `status`, `alreadyExists`) and gains:

- `attempts`: the first attempt plus the retries that `if_exists` admitted;
- `retried`: true when this step admitted a retry;
- `exhausted`: true when the run ended failed or aborted and `if_exists`
  will not retry it again, because it reached `max_attempts`, its retry is
  disabled, or its DAG-level preconditions were not met.

A dispatcher can hand an exhausted run to a person.

### `parallel`

- `run_id` may use the item variable. Items that resolve to one ID are one
  child run, in place of Spec 018's rule that identifies a child by its
  target and params. Items that share an ID but differ in params fail the
  step before anything is enqueued.
- Each item of the aggregate gains the three new fields. Spec 018's
  `summary.queued` counts newly queued runs, which include runs that this
  step retried.
- When one item fails to enqueue, the earlier items stay enqueued, and a
  re-execution finds them.

### Retention

The run is the record only while the target DAG keeps it. Once history
retention removes it, after `hist_retention_days` (30 by default) or once
`hist_retention_runs` later runs exist, the ID is free and a later step
creates a new run under it.

## Security

`run_id` accepts only the dag-run ID character set, so an ID built from PR
numbers and commit hashes cannot reach a path outside the run store.
Creating a run under an ID needs the same permission as starting the
target DAG.

## Failure behavior

- **Invalid `run_id`.** The step fails and enqueues nothing.
- **The run store cannot be read.** The step fails and starts nothing, so
  a read error never causes a duplicate run.
- **The queue refuses a new run.** The run is removed, as `dag.enqueue`
  does today, and the step fails.

## Performance

- Creating a root run already checks the ID against the target DAG's
  stored runs, and `dag.enqueue` already looks up an existing child before
  it creates one. `run_id` changes which ID is looked up, not how many
  lookups run. A step that loses a race looks once more.
- A retry adds one atomic update of the run's latest attempt, and the
  retry count is one integer in the run's status.
- No ticker, watcher, polling, SSE topic, index, or migration is added.
  The cost grows with the steps that use `run_id`, not with stored runs.

## Compatibility

- **New fields.** `run_id`, `if_exists`, and `max_attempts` on
  `dag.enqueue`. A step without them behaves as today.
- **Older binaries.** Strict decoding makes an older binary refuse a DAG
  that uses the new fields. An older binary that retries a run does not
  raise the retry count, so a later `if_exists: retry` may admit one extra
  attempt.
- **Persisted data.** The retry count is a new field in run status. An
  older binary ignores it and reads new runs. A downgrade is safe.
- **Distributed mode.** An older worker that receives a DAG with the new
  fields refuses it at load, so the run fails visibly.
- **Specs amended.** Spec 018 (child identity with `run_id`, the new output
  fields, and `summary.queued`).

## Verification and acceptance criteria

- Each `if_exists` value behaves as described for each run status.
- Concurrent enqueues of one ID create one run, and the losers apply
  `if_exists`.
- Concurrent `retry` steps on one failed attempt admit one retry.
- A run that fails every time is retried until `attempts` reaches
  `max_attempts`, then reports `exhausted`. Retries by a person, by the
  target's `retry_policy`, and resumes do not count.
- A run aborted by its DAG-level preconditions, and a run with retry
  disabled, are not retried and report `exhausted`.
- `parallel` merges items with one ID and refuses one ID with different
  params.
- `dag.run` refuses `run_id`. A read error starts nothing.
- Binary-level conformance tests cover `skip`, `retry`, `max_attempts`, and
  `exhausted`.

## Alternatives considered

- **Commit statuses or another external record.** It works, but the state
  lives outside Dagu, the run page cannot show it, and each workflow
  reimplements the counting.
- **`state.set` with `expected_version`.** It can keep a counter per
  request safely, but nothing ties the entry to the run that owns it.
- **Run IDs on `dag.run`.** They would need root-level runs linked to their
  parent. `dag.enqueue` covers the use.
- **Comparing the params of an existing run.** It needs one canonical form
  of params across defaults and value resolution. An ID built from the
  request avoids that.

## Future enhancements

- **Run identity beyond retention.** A per-DAG index of used run IDs that
  outlives the runs would make `run_id` hold for months.
- **Recording who aborted a run.** With it, `retry` could leave a run that
  a person stopped.

## References

- Spec 018: Parallel Fan-Out and Foreach Iteration
  (`specs/018-parallel-and-foreach.md`)
- Spec 068: State Executor (`specs/068-state.md`)
