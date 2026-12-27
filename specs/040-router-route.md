# Spec 040: Router Route Action

A router is a step that decides which steps run next. It compares a value, such as the output of an earlier step, with
patterns. Each pattern names the steps that run when it matches. In YAML, a router is a step with
`action: router.route`.

## Scope

This spec defines:

- the keys of a router, and the patterns
- which steps run when one pattern, several patterns or no pattern matches
- what happens to the steps that are not chosen, and to the steps after them
- when to use a router, and when to use `preconditions`

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `preconditions`, and the exact rules for comparing a value with a pattern | [Spec 023](023-preconditions.md) |
| References such as `${params.status}` | [Spec 003](003-value-resolution.md) |
| The status of steps and runs, retries, and runs of selected steps | [Spec 013](013-step-run.md) |
| `decision.evaluate`, which asks a model for a decision that a router can use as its value | [Spec 071](071-decision-evaluate.md) |
| Testing the branches of a DAG | [Spec 101](101-workflow-tests.md#side-effect-free-actions) |

## Running one step or another

This DAG publishes a report or alerts the team, depending on the parameter `status`:

```yaml
params:
  - name: status
    type: string
    default: ok
steps:
  - id: route
    action: router.route
    with:
      value: ${params.status}
      routes:
        ok: [publish]
        error: [alert]
  - id: publish
    run: ./publish.sh
  - id: alert
    run: ./alert.sh
```

- When `status` is `ok`, `publish` runs, and `alert` gets the status `skipped`.
- When `status` is `error`, `alert` runs, and `publish` gets the status `skipped`.

In both cases, the run is `succeeded` when the step that runs succeeds.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Route**: one entry of `routes`. It has a pattern and a list of steps.
- **Chosen step**: a step that a router lets run, because the pattern of its route matches the value.

## The action

The step has `action: router.route`. Its `with` takes two keys, and both are required:

| Key | Type | Meaning |
| --- | --- | --- |
| `value` | string | The text to compare with the patterns. It can hold references, such as `${steps.plan.outputs.risk}`. |
| `routes` | map | The routes. Each key is a [pattern](#how-to-write-a-pattern). Its value is a list of steps, also for a single step. |

- **Naming a step.** A route names a step by its `id` or its `name`.
- **Order.** The steps of a route wait for the router, so they need no `depends` for it. A step with a `depends` of its
  own waits for those steps too.
- **A reference without a value** stays in the text as it is ([Spec 003](003-value-resolution.md#unresolved-references)).
  The router compares this text like any other, so a pattern such as `re:.*` matches it.
- **Older form.** A step can have `type: router`, with `value` and `routes` directly on the step. This form is
  deprecated. It chooses steps in the same way.

## How to write a pattern

| Pattern | It matches when | Example |
| --- | --- | --- |
| Plain text | The value is exactly this text. `Error` does not match `error`. | `error` |
| `re:` and a regular expression | The expression fits any part of the value. Use `^` and `$` to fit the whole value. | `re:^5\d\d$` |
| `num:` and a comparison | The value is a number, and the comparison is true. The operators are `>`, `>=`, `<` and `<=`. | `num:>=0.9` |

When the value has several lines, plain text and `re:` match when they match one of the lines.
[Spec 023](023-preconditions.md#value-match-conditions) defines all details of the three forms.

Put a pattern in single quotes. YAML then keeps it as you wrote it. Without quotes, YAML reads a version such as
`1.10` as the number 1.1, and the pattern no longer matches.

```yaml
routes:
  '200': [save]
  're:^5\d\d$': [alert]
```

The number of a `num:` pattern can be a reference, such as `num:>=${params.limit}`. In every other place of a pattern,
a reference is plain text.

### Values that are not numbers

When a router has a `num:` pattern, its value must be a number. An empty value is not a number. With any other value,
the router fails, so that a wrong value does not pass unnoticed:

- The router and the run get the status `failed`.
- No step of its routes runs. This also holds for a route whose pattern matches the value, such as `re:.*`.

The same happens when the number of the pattern is a reference that does not give a number.

## When several patterns match

A router does not stop at the first match, and the order of the routes has no meaning. Every pattern that matches
chooses its steps:

```yaml
routes:
  '500': [page]
  're:^5': [log]
  're:.*': [archive]
```

| Value | Steps that run |
| --- | --- |
| `500` | `page`, `log`, `archive` |
| `503` | `log`, `archive` |
| `200` | `archive` |

So `re:.*` is not a default for the values that no other pattern matches. Its steps always run.

## When no pattern matches

No step of a route runs. This is not an error: the router succeeds, and the run can succeed too. A step that depends on
the router itself still runs.

A router has no key for a default. To run a step for all other values, leave it out of the routes. Give it a
precondition that excludes the values with a route:

```yaml
steps:
  - id: other
    depends: route
    preconditions:
      - condition: ${params.status}
        expected: re:^(ok|error)$
        negate: true
    run: ./other.sh
```

In the DAG of the first example, `other` runs when `status` is neither `ok` nor `error`.

## Several steps in one route

A route can name several steps. All of them run when the pattern matches:

```yaml
routes:
  error: [alert, rollback]
```

They run at the same time, unless one depends on another.

## One step in several routes

| The step is in | It runs when |
| --- | --- |
| Several routes of one router | At least one of the patterns matches. The step runs once. |
| Routes of several routers | Each of these routers chooses it. |

Here, `review` runs for a score below 0.1 and for a score above 0.9:

```yaml
routes:
  'num:<0.1': [review]
  'num:>0.9': [review]
```

## Steps that are not chosen

A step that is not chosen gets the status `skipped`. This is not a failure, so the run can still succeed. The step does
not check its own `preconditions`, publishes no outputs, and is not retried or repeated.

A chosen step checks its own `preconditions` before it runs. They can still skip it.

## Steps after a step that is not chosen

A step that depends on a step that was not chosen is skipped too, and so are the steps after it. The exception is a step
that also depends on one of these:

- the router itself
- a step that ran after the router

Such a step **joins** the branches. For it, the branch that was not chosen counts as finished. Its other dependencies
decide as usual whether it runs.

```yaml
steps:
  - id: load
    run: ./load.sh
  - id: route
    action: router.route
    with:
      value: ${params.status}
      routes:
        ok: [publish]
        error: [alert]
  - id: publish
    run: ./publish.sh
  - id: alert
    run: ./alert.sh
  - id: ticket
    depends: alert
    run: ./ticket.sh
  - id: notify
    depends: [ticket, load]
    run: ./notify.sh
  - id: report
    depends: [publish, alert]
    run: ./report.sh
  - id: audit
    depends: [route, alert]
    run: ./audit.sh
```

When `status` is `ok`, `alert` is not chosen. The steps after it do this:

| Step | Result | Reason |
| --- | --- | --- |
| `ticket` | Skipped | It depends only on `alert`. |
| `notify` | Skipped | `load` ran, but it does not come after the router. |
| `report` | Runs | It also depends on `publish`, which was chosen. |
| `audit` | Runs | It also depends on the router itself. |

When no pattern matches, `report` is skipped as well, because neither branch ran. `audit` still runs.

Three cases have rules of their own:

- **A router in a branch.** A router that is not chosen chooses no steps. The steps of its routes are skipped, even
  when they join branches.
- **`continue_on: skipped`.** When a step with this key is not chosen, it is skipped, but the steps after it run as if
  it had been chosen.
- **A skip for another reason.** A router or a chosen step can be skipped by its own `preconditions`. Then the steps
  after it are skipped, even when they join branches ([Spec 023](023-preconditions.md#step-level-status-effects)).

## Router or `preconditions`

Use a router in these cases:

- One value decides between several steps.
- A later step must run whichever branch ran. With `preconditions`, the skipped branch would skip that step too.

Use `preconditions` in these cases:

- A single step is optional.
- A command decides, such as `test -f ready.flag`.
- Several conditions must be true together.

The last case includes a range. The patterns of one router are alternatives, so they cannot express "above 0.1 and below
0.9". Two preconditions can:

```yaml
steps:
  - id: review
    preconditions:
      - condition: ${params.score}
        expected: num:>0.1
      - condition: ${params.score}
        expected: num:<0.9
    run: ./review.sh
```

## Retries and selected steps

The value is compared again each time a step of a route is about to start:

- **Retry of a step that was not chosen.** The step is skipped again. With `--bypass-preconditions`, it runs
  ([Spec 013](013-step-run.md#retrying-from-a-step)).
- **Retry with a new value.** Retry the step that gives the value, together with the steps after it. The router then
  chooses again.
- **Run of selected steps.** A step of a route still runs only when its pattern matches, even when the router is not
  selected. When the value is the output of a step, take it from an earlier run
  ([Spec 013](013-step-run.md#values-that-the-selected-steps-get)).

## What the log shows

A router writes its value and its routes to its standard output, also when it fails:

```text
Router evaluating: ok
  error -> [alert]
  ok -> [publish]
```

A step appears with its `name`, and a pattern as it is in the DAG file. The log does not mark the patterns that matched.
The status of each step shows whether it was chosen.

## Routers that are not valid

These are validation errors:

- a router in a DAG with `type: chain` or `type: agent` ([Spec 032](032-agent-dag.md#steps-that-are-not-valid))
- a missing or empty `value`, or missing or empty `routes`
- any other key in `with`
- an empty pattern
- a `re:` pattern without a valid regular expression
- a `num:` pattern that is not one of the four operators, followed by a number or by a single reference
- a route with no steps, or with an empty step name
- a route that names a step that the DAG does not have
