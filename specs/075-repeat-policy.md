# Spec 075: Repeat Policy

## Status

Implemented.

This spec defines conformance behavior for the step `repeat_policy` repeat
decision and its status effects.

## Scope

This spec covers:

- repeat modes `while` and `until`
- the repeat decision Dagu makes after each step attempt
- met, not-met, and evaluation-error outcomes of `repeat_policy.condition`
- the `limit` bound on the number of executions
- the `on_limit` outcome of an exhausted `until` loop
- step status effects of the repeat decision
- the failed check output that a repeating harness step gets

This spec does not define:

- `repeat_policy` field shapes and normalization, including the legacy
  `repeat` boolean and inferred modes
- `exit_code` repeat matching (`on_limit: fail` covers only the conditioned
  `until` form; the `exit_code` form is not covered here)
- `interval_sec`, `backoff`, and `max_interval_sec` timing
- `retry_policy`, which re-runs a failed attempt and is decided before the
  repeat check
- scheduler, queue, API, UI, or distributed worker behavior

## Goal

Workflow authors can repeat a step with predictable loop semantics where a
broken condition cannot masquerade as a normal loop answer.

## Related Specs

- Preconditions: [Spec 023: Preconditions](023-preconditions.md), which defines
  the condition model a repeat condition uses
- Value resolution: [Spec 003: Value Resolution and Field Evaluation](003-value-resolution.md)
- Harness: [Spec 067: Harness](067-harness.md), whose steps get the failed
  check output

## Terms

A repeat condition is the `repeat_policy.condition` entry of a step.

The repeat decision is the check Dagu makes after a step attempt finishes to
decide whether the step runs again.

## Behavior

### Repeat Decision

Rules:

- Dagu checks the repeat policy after each step attempt finishes.
- `limit` bounds the total number of executions, counting the first attempt.
  Once the count reaches `limit`, the step does not repeat again regardless of
  the repeat decision. `on_limit` decides the status of that final outcome:
  the default (`succeed`, or an unset field) keeps the step's last result,
  while `fail` marks an exhausted `until` loop failed. `on_limit: fail`
  requires `repeat: until`, a condition, and a `limit`.
- An attempt whose sub DAG-run waits has not ended: the step is `waiting` and
  does not repeat yet. Once a person lets the sub DAG-run end, the step takes
  its result, and the policy decides whether another one runs. The attempt
  counts once toward `limit`, however often its sub DAG-run waits. An
  `agent.run` step that waits for an answer counts again when it goes on.
- With `repeat: while`, the step repeats when the repeat condition is met and
  stops when it is not met.
- With `repeat: until`, the step repeats when the repeat condition is not met
  and stops when it is met.
- Without a condition or `exit_code`, `while` repeats while the attempt
  succeeded and `until` repeats until the attempt succeeds.
- Without `limit`, an `until` step whose condition stays not met repeats until
  the run is aborted or times out.

### Policy That Never Repeats

Rules:

- A policy with settings but no `repeat`, `condition`, or `exit_code` never
  repeats the step. `dagu validate` accepts it with a warning that names the
  step and the missing keys.
- Such a policy with `repeat: false` gives no warning, since it asks for no
  repetition. An empty policy gives none either, since it clears the one of
  `defaults`.

### Repeat Condition Checking

Rules:

- `repeat_policy.condition` follows the Spec 023 condition model: with
  `expected` it is a value-match condition, and without `expected` it is a
  command-check condition.
- The repeat condition is checked after each attempt, not before the first
  attempt.
- A met or not-met result is a normal loop answer.
- At `limit` with `on_limit: fail`, the step evaluates the `until` condition
  once more to decide the final outcome. A met condition keeps the step's
  last result; a not-met condition fails the step with a repeat-limit error;
  an evaluation error fails the step with that error. An attempt error is
  retained alongside the repeat-limit error.
- An evaluation error is not a loop answer: the step stops repeating and
  fails unless a matching `continue_on` policy has `mark_success: true`.
  This also holds for the final evaluation at `limit`.
- With a matching `mark_success` policy, the step reaches terminal status
  `succeeded` and its evaluation error does not fail the DAG run. The error
  remains available on the step for diagnosis. A condition that reads an
  output stored masked fails the step regardless, as Spec 069 defines.
- A repeat-condition evaluation error is a step failure for DAG-run status
  calculation, following normal step-failure rules for dependents and
  `continue_on`.
- An aborted or timed-out attempt does not evaluate its repeat condition or
  repeat. Its status and error remain those of the abort or timeout, even
  when `continue_on.mark_success` is configured.
- If workflow abort or timeout interrupts the check, the step follows the
  abort or timeout outcome instead of treating the interrupted check as a loop
  answer. This includes the final evaluation at `limit`: the interruption
  owns the status instead of `on_limit: fail`.

### Failed Check Output

A `harness.run` step that repeats `until` its condition is met is told why
each repetition runs.

Rules:

- These rules apply to the `until` condition of a `harness.run` step. The
  repeat conditions of other steps follow Spec 023, which ignores the output
  of a command check.
- When the condition is not met, Dagu keeps the end of the check's combined
  stdout and stderr, at most 64 KiB, with the run's secrets masked. When the
  check prints nothing, or the condition is a value match, Dagu keeps the
  reason the condition was not met instead, masked and cut the same way.
- Dagu writes the kept text to a file beside the step's log files. Only the
  masked text is written there.
- The prompt of the next execution names its attempt number, the step's
  `limit` when it has one, the condition as written, and the file's path. It
  follows any push-back context. The first execution gets none of these.
- When a later check is met, Dagu removes the file. Removing the run's logs
  removes it too.
- A process the check leaves running holds up the repeat decision for at most
  one second. The check's exit status still decides the outcome.

## Examples

```yaml
steps:
  - id: poll
    run: ./check-ready.sh
    repeat_policy:
      repeat: until
      condition: "ready"
      expected: "ready"
      interval_sec: 5
```

Expected behavior:

- `./check-ready.sh` runs again while its output is not `ready`.
- When the output is `ready`, the step stops and completes.
- If the output can never be evaluated as written, such as a `num:` expected
  value compared against non-numeric output, the step fails instead of
  repeating.

```yaml
steps:
  - id: poll
    run: ./check-ready.sh
    repeat_policy:
      repeat: until
      condition: "ready"
      expected: "ready"
      limit: 10
      on_limit: fail
```

Expected behavior: after the tenth attempt, the condition is checked once
more; if it is still not met, the step fails instead of completing.

```yaml
steps:
  - id: fix
    action: harness.run
    with:
      provider: claude
      prompt: Make the test suite pass.
    repeat_policy:
      repeat: until
      condition: make test
      limit: 5
```

Expected behavior: while `make test` fails, the agent runs again, and its
prompt names the attempt, such as `2 of 5`, and the file holding the end of
the failed run's output.

## Conformance

`conformance/spec075_repeat_policy/` checks the status effects of the repeat
decision, the failed check output a harness step gets, and the warning about
a policy that never repeats.
