# Spec 118: Step Holds

## Status

Implemented.

`conformance/spec118_step_hold` checks a hold and its release with the CLI. Integration tests
check child runs, a retry, a stop, a run on a worker, and the REST API.

## Scope

This spec covers:

- holding and releasing a step of a run, with `dagu hold` and `dagu release`
- what a run does while a step is on hold
- which requests are refused

This spec does not define:

- a hold of a whole run, an end time of a hold, or a hold in YAML
- approvals and human tasks. [Spec 031](031-human-task.md) defines human tasks.

## Behavior

### Commands

```sh
dagu hold    --run-id=<id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
dagu release --run-id=<id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
```

- `--sub-run-id` names the child run that has the step, under the root run of `--run-id`.
- A hold applies to a step that has not started, in a run that is running or waiting.
- Holding a held step, or releasing a step that is not on hold, succeeds and changes nothing.
- The last accepted command decides.

### Run

- A held step does not start, and the steps after it wait. Other steps go on.
- The step is `not_started` until the run reaches it, and then `on_hold`, a status that means
  nothing else. Both show who holds it, and since when.
- When nothing else is left to do, the run waits: its status is `waiting`, and its process exits.
  `handler_on.wait` runs, and its `DAG_WAITING_STEPS` names the steps on hold too.
- A release before the run reaches the step leaves no trace. A later one makes the step
  `not_started` again.
- A release in a waiting run continues it when a step can start then, also while other steps still
  wait. Only a retry runs a failed or aborted step again. `dagu release` continues the run in the
  foreground, or leaves it to the scheduler when the queue of the DAG is configured or the run
  goes to a worker. It is refused when the scheduler is needed and none runs.
- The step that called a child run waits while a step of that child run is on hold.
- A step of a child run that waits is held and released at once, also while the root run runs another
  step. A release that lets a step start continues the child run and the steps that called it, and
  nothing else. After any other release, the child run keeps waiting.
- When the run ends all the same, as after a stop or when its process dies, a step that was
  `on_hold` is `aborted`. A step that an earlier step keeps from running is `aborted` or `skipped`,
  held or not. Both keep the hold.
- `overlap_policy` treats the run as any other waiting run.
- A run with a step on hold continues only on a worker that can hold steps, which one of an older
  version cannot. Until one matches, the run stays queued, and its conditions say so. A run that
  is bound to one worker fails when that worker is up and cannot hold steps.
  This does not look at the child runs in the process of the run: when only a step of such a child
  run is on hold, a worker that cannot continue child runs in its process fails the run, and a retry
  on a newer worker keeps the hold.

### Retry

Only a person removes a hold: with a release, or with a retry of that very step. The retry asks for
the step to run, so the hold ends even when a failed step before it still keeps it from running.

- Every other retry keeps the hold, automatic or manual, of the run or of an earlier step. The run
  stops at the step again. A push back keeps it too.
- A retry of a run continues its child runs, and their steps stay on hold. A child run that starts
  anew, because the retry calls it with other parameters or the step repeats, has no holds.
- A new run has no holds.

### Refusals

The command fails with one sentence, and changes nothing, for:

- a hold of a step that has started, or that an earlier step keeps from running
- a run that is queued or has ended, or that is being stopped. The hold of an ended run can only
  be removed by a retry of the step, or by a release once a retry of the run is running
- a handler, and a step of an agent DAG
- a step of a child run that waits while its root run runs another step, if a call above it repeats
  or has `nodes`, if an agent or a handler called it, if the child run or a run above it is on a
  worker, or if a later step has used the result of the call. Once the root run waits too, it is not
  refused
- a run that an older version of Dagu started and that still runs
- a run on a worker, if the worker or a coordinator is of an older version
- a hold in a run that waits and ran on a worker, if no coordinator can be reached

When a running run does not answer within seven seconds, as when the coordinator of its worker
cannot be reached, the command fails and says so. The run can still apply it.

A step on hold has not started, so an approval, a push back, a chat message, and the completion of a
human task are refused for it. Its status cannot be set by hand to `on_hold`.
