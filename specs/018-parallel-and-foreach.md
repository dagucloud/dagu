# Spec 018: Parallel and Foreach

A step can do its work once for each item of a list, such as each file of a folder or each customer of a report.
Two keys do this. `parallel` starts a run of another DAG for each item. `foreach` runs a list of steps for each item.

## Scope

This spec defines:

- the keys `parallel` and `foreach` of a step
- where the items come from, and how steps and child runs read them
- how many items run at the same time
- the status of the step when an item fails, and its result for later steps

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| References such as `${params.region}`, and the fields that can hold them | [Spec 003](003-value-resolution.md) |
| The variables that a child run gets, and `pass_env` | [Spec 006](006-value-resolution-env.md#variables-of-a-child-run) |
| References to the outputs of an earlier step, and the dependencies that they add | [Spec 007](007-value-resolution-steps.md) |
| How a step publishes outputs | [Spec 012](012-step-outputs.md) |
| The status of a run, and `continue_on` | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| The working directory of a child run | [Spec 019](019-sub-dag-working-directory.md) |
| Reading the items of a `foreach` step over MCP | [Spec 021](021-mcp-read-tool.md#foreach-items) |
| `nodes`, which runs a step on several hosts | [Spec 089](089-node-targeting.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. A file can hold several DAGs, separated by `---`.
- **Child run**: a run of a DAG that a step of another run starts.
- **Item**: one entry of the list that a step works through.
- **Body**: the steps under `foreach.steps`, which run for each item.
- **Result**: the JSON object that the step writes at its end. It says how each item ended.

## Which one to use

Use `foreach` for a few steps that belong to this workflow. Use `parallel` when the work for an item is a workflow of
its own.

| | `parallel` | `foreach` |
| --- | --- | --- |
| Work for each item | A run of another DAG | Steps that are written in place |
| Logs and history | Each item has its own run | The items are a part of the same run |
| Where it runs | Each child run can go to another worker | On the host of the step |
| The work can wait for a person | Yes | No |
| Some items fail | The step fails | The step is `partially_succeeded`, and later steps run |
| The list is empty | The step fails | The step succeeds |

`parallel` can also just put the child runs into a queue and [not wait for them](#parallel-with-dagenqueue).

With `parallel`, this workflow starts three runs of the DAG `report` and waits for them:

```yaml
steps:
  - id: reports
    action: dag.run
    with:
      dag: report
      params:
        region: ${ITEM}
    parallel: [us, eu, asia]
---
name: report
params:
  - name: region
    type: string
steps:
  - id: build
    run: ./build-report.sh "${params.region}"
```

With `foreach`, this workflow resizes two pictures. It needs no second DAG:

```yaml
steps:
  - id: thumbnails
    foreach:
      items: [cat.png, dog.png]
      steps:
        - id: shrink
          run: ./shrink.sh "${foreach.item}"
```

## How many items run at once

`max_concurrent`, under `parallel` or `foreach`, is the most items that run at the same time. It is an integer from 1
to 1000. A step without it uses `max_concurrent` of `defaults`, and 10 when there is none:

```yaml
defaults:
  max_concurrent: 4
steps:
  - id: thumbnails
    foreach:
      items: [cat.png, dog.png]
      max_concurrent: 1
      steps:
        - id: shrink
          run: ./shrink.sh "${foreach.item}"
```

- The value in `defaults` applies to every `parallel` and `foreach` step of the DAG, also inside a body. Other steps
  ignore it.
- `defaults` of the DAG wins over `defaults` of the [base config](102-namespaces.md#base-config). A DAG that sets
  only other keys of `defaults` keeps the inherited `max_concurrent`.
- The limit counts the items of one step. It does not limit the other steps of the DAG.

Items can start and end in any order. The [result](#terms) always has the order of the list.

## `parallel`

### The key `parallel`

`parallel` belongs to a step with `action: dag.run` or `action: dag.enqueue`. It takes a list, a text or an object:

| Form | Example |
| --- | --- |
| List | `parallel: [us, eu]` |
| Text, usually a reference | `parallel: ${steps.list.outputs.files}` |
| Object | `parallel: { items: [us, eu], max_concurrent: 2 }` |

The object has these keys:

| Key | Meaning |
| --- | --- |
| `items` | Required. The list or the text. |
| `max_concurrent` | [How many items run at once](#how-many-items-run-at-once) |
| `separator` | [How to split a text](#splitting-a-text-into-items) |

These cases are validation errors:

- another action, or another key in the object
- `foreach` on the same step
- `fail_on.output` on the same step, because the step writes only its result. Set it in the child DAG.

### Items for `parallel`

Dagu reads the items when the step starts. The step needs 1 to 1000 items, and fails with any other number. An empty
list in the YAML is a validation error.

**In a list**, an item is a text, a number or a map. The values of a map are texts, numbers or booleans. Any other
item is a validation error, such as a list or a map with another map in it. An item can hold references.

**In a text**, the items usually come from an earlier step. A JSON array is the safest form, because its items can hold
any character:

```yaml
steps:
  - id: list
    run: echo 'files=["a.csv", "b.csv"]' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: files
        type: json
  - id: load
    action: dag.run
    with:
      dag: load-file
      params:
        file: ${ITEM}
    parallel: ${steps.list.outputs.files}
```

The reference `${steps.list.outputs.files}` makes `load` wait for `list` ([Spec
007](007-value-resolution-steps.md#inferred-dependencies)).

### Splitting a text into items

Without `separator`, Dagu decides from the text how to split it. The first row that is true applies:

| The text | Items |
| --- | --- |
| Is empty | None, so the step fails |
| Is a JSON array | Each entry |
| Is a JSON object | The whole object, as one item |
| Has several lines | Each line |
| Has parts in double quotes with spaces between the parts, such as `"New York" Oslo` | Each quoted part, and each word outside the quotes |
| Contains tabs, pipes, semicolons or commas | The parts between the most frequent of these characters |
| Anything else | Each word |

So the text `a|b` gives two items. When an item can contain such a character, name the separator:

```yaml
params:
  - name: rows
    type: string
steps:
  - id: load
    action: dag.run
    with:
      dag: load-row
      params:
        row: ${ITEM}
    parallel:
      items: ${params.rows}
      separator: newline
```

- `separator` is `newline`, `comma`, `semicolon`, `pipe`, `tab` or `space`. `space` splits at every space, tab and
  line break.
- Dagu then splits only at this separator. JSON and quotes have no special meaning.
- `separator` with a list is a validation error.

With or without `separator`, Dagu removes the spaces around an item, and ignores empty items. It keeps the text of a
JSON entry and of a quoted part as it is.

### What a child run gets from its item

Two references read the current item:

| Reference | Value |
| --- | --- |
| `${ITEM}` | The item. A map or a list becomes JSON. |
| `${ITEM.<field>}` | A field at the top level of a map |

They work in these fields of the step, and in no others:

- `with.dag`, so each item can start another DAG
- `with.params`
- `worker_selector`, so each item can go to another worker

**With `with.params`**, the child run gets exactly these parameters. Name each part of the item that it needs. The
variable `ITEM` also has the whole item.

```yaml
steps:
  - id: accounts
    action: dag.run
    with:
      dag: process-account
      params:
        account: ${ITEM.account}
        region: ${ITEM.region}
    parallel:
      - { account: acct_1, region: us-east-1 }
      - { account: acct_2, region: eu-west-1 }
```

**Without `with.params`**, the item itself becomes the parameters:

- A map gives one parameter for each field. The example above works the same without its `params`.
- A text is read like a text in `params`. So `region=us` sets `region`, and `us` is the value of the first parameter.
  A text with a space, such as `New York`, gives two parameters.

`pass_env` gives every child run [the same variables](006-value-resolution-env.md#the-key-pass_env).

### Equal items

Each item gets its own child run, but equal items share one. `parallel: [a, b, a]` starts two child runs. The result
counts child runs, so its total is 2.

### When a child run fails

This section is about `dag.run`. [`parallel` with `dag.enqueue`](#parallel-with-dagenqueue) differs.

A failed child run does not stop the others. When all have ended or wait, the first row that is true gives the status
of the step:

| Child runs | Status of the step |
| --- | --- |
| At least one failed, was aborted or was rejected | `failed` |
| At least one waits for a person | `waiting` |
| At least one partially succeeded | `partially_succeeded` |
| All succeeded | `succeeded` |

- The step also fails when a child DAG does not exist or cannot be loaded.
- A child run that does not start because of the `preconditions` of its DAG is `aborted`, so the step fails. Without
  `parallel`, the step would be [`skipped`](023-preconditions.md#dag-level-status-effects).
- A child run that is [incomplete](013-step-run.md#incomplete-runs) after a retry is an exception. It makes the step
  `aborted`, not `failed`.

### Results of `parallel`

With `output: <NAME>`, later steps read the result from the variable `<NAME>` or from `${<id>.output}`:

```yaml
steps:
  - id: reports
    action: dag.run
    with:
      dag: report
      params:
        region: ${ITEM}
    parallel: [us, eu, asia]
    output: REPORTS
    continue_on: failed
  - id: summary
    depends: reports
    run: echo "${REPORTS.summary.failed} of ${REPORTS.summary.total} reports failed"
```

The key `continue_on` lets `summary` run although a report failed.

Say that a step of `report` has `output: PAGES`, and that the report for `eu` fails before this step. Then `REPORTS`
holds:

```json
{
  "summary": { "total": 3, "succeeded": 2, "failed": 1 },
  "results": [
    { "name": "report", "dagRunId": "...", "params": "region=us", "outputs": { "PAGES": "12" }, "status": "succeeded" },
    { "name": "report", "dagRunId": "...", "params": "region=eu", "outputs": {}, "status": "failed" },
    { "name": "report", "dagRunId": "...", "params": "region=asia", "outputs": { "PAGES": "9" }, "status": "succeeded" }
  ],
  "outputs": [{ "PAGES": "12" }, { "PAGES": "9" }]
}
```

| Field | Meaning |
| --- | --- |
| `summary.total` | The number of child runs |
| `summary.succeeded` | Those that succeeded or partially succeeded |
| `summary.failed` | Those that started and did not succeed. A child run that could not start counts only in `total`. |
| `results` | Each child run that started, in the order of the items. Equal items have one entry, at the place of the first. The entry of a failed child run has the variables that it set before it failed. |
| `results[].outputValues` | The [results of the child DAG](106-dag-outputs.md), and the values that the child run published in other ways, such as with [`outputs.write`](050-outputs.md). It is absent when there are none. |
| `outputs` | The variables that the steps of each succeeded child run set with `output: <NAME>` |

`outputs` has no entry for a failed child run. In the example, `outputs[1]` belongs to `asia`, not to `eu`. To know
which item an entry belongs to, let the child run put the item into its output.

**Only the outputs.** `${<id>.outputs}` is a list of the outputs, also without the key `output` on the step. In `run`,
`${reports.outputs[0].PAGES}` reads one of them.

- The list has one entry for each succeeded child run, as `outputs` above has.
- An entry also holds the [results of the child DAG](106-dag-outputs.md), and the values that the child run publishes
  in other ways, such as with [`outputs.write`](050-outputs.md). It does not hold a value that a step declares under
  [`outputs`](012-step-outputs.md), unless the child DAG names it as a result.
- When no child run succeeds, there is no list, and the reference stays as text.
- Only steps of the same DAG can read the list. It does not become a part of the outputs of the run.

### `parallel` with `dag.enqueue`

`dag.enqueue` puts the child runs into a queue. The step does not wait for them, and never learns how they end:

```yaml
steps:
  - id: accounts
    action: dag.enqueue
    with:
      dag: process-account
      queue: background
      params:
        account: ${ITEM}
    parallel: [acct_1, acct_2]
    output: QUEUED
```

- The step succeeds when every child run is in the queue. It fails when one cannot be queued. The child runs that are
  already in the queue stay there.
- `with.queue` is the queue for all items. It cannot read the item.
- `max_concurrent` limits how many child runs the step queues at once. The settings of the queue decide how many of
  them run.
- A retry of the step finds the child runs that it has already queued, and does not queue them twice.

The result has this form, also with a single child run:

```json
{
  "summary": { "total": 2, "queued": 2 },
  "runs": [
    { "name": "process-account", "dagRunId": "...", "params": "account=\"acct_1\"", "parallelItem": "acct_1", "queue": "background", "status": "queued" },
    { "name": "process-account", "dagRunId": "...", "params": "account=\"acct_2\"", "parallelItem": "acct_2", "queue": "background", "status": "queued" }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `summary.total` | The number of child runs |
| `summary.queued` | Those that this step has added to the queue |
| `runs[].status` | The status right after the step queued or found the child run |
| `runs[].params` | The parameters, when there are any |
| `runs[].parallelItem` | The item, when the step has `with.params`. A map or a list becomes JSON. |
| `runs[].alreadyExists` | `true` when the child run existed before |

The step has no list under `${<id>.outputs}`.

## `foreach`

### The key `foreach`

A step with `foreach` has no work of its own. So `run`, `action`, `parallel` and similar keys on the same step are
validation errors.

| Key | Meaning |
| --- | --- |
| `items` | Required. [The list](#items-for-foreach). |
| `steps` | Required. [The body](#steps-in-the-body), with at least one step. |
| `as` | [The name of the item](#what-a-body-step-reads-from-its-item) in references. The default is `item`. |
| `key` | [A stable name for each item](#item-keys). The default is its place in the list. |
| `max_concurrent` | [How many items run at once](#how-many-items-run-at-once) |
| `collect` | [The values](#collect) that go into the result |

Any other key is a validation error. `fail_on.output` is one too, because the step writes only its result. Set it on
the steps of the body.

This workflow gets the transcript of each podcast episode and summarizes it. The next sections use it as their example:

```yaml
steps:
  - id: list
    run: ./list-episodes.sh
    outputs:
      - name: episodes
        type: json
  - id: summaries
    foreach:
      items: ${steps.list.outputs.episodes}
      as: episode
      key: ${foreach.episode.slug}
      max_concurrent: 3
      steps:
        - id: fetch
          env:
            - URL: ${foreach.episode.url}
          run: ./fetch-transcript.sh "$URL"
          outputs:
            - name: path
        - id: summarize
          depends: fetch
          run: ./summarize.sh "${steps.fetch.outputs.path}"
          outputs:
            - name: text
      collect:
        summary: ${steps.summarize.outputs.text}
    output: SUMMARIES
```

### Items for `foreach`

`items` is a list, or a text that is a JSON array. Dagu reads it when the step starts.

- An item can be any JSON value, also a nested one. Texts in it can hold references.
- Any other text fails the step. `foreach` does not split a text, as `parallel` does.
- An empty list is valid. The step then succeeds, and the body does not run.
- More than 1000 items fail the step.

### Item keys

The key names an item in the result. Without `key`, it is the place of the item in the list: `0`, `1` and so on.

A `key` usually reads a field of the item, as `${foreach.episode.slug}` does. The step fails before any body starts when
the key of an item is empty, has a reference without a value, or is the key of another item too.

Set `key` when a body step starts child runs and the list can change between two attempts. A
[retry](#retries) finds the child runs of an item by its key.

### What a body step reads from its item

| Reference | Value |
| --- | --- |
| `${foreach.item}` | The item. An object or a list becomes JSON on one line. |
| `${foreach.item.<field>}` | A field at the top level of an object |
| `${foreach.index}` | The place in the list, from 0 |
| `${foreach.key}` | [The key](#item-keys) of the item |

With `as: episode`, `episode` stands in place of `item`, as in `${foreach.episode.url}`. The name has letters, digits
and `_`, starts with a letter, and is not `index` or `key`.

- The references work in every field of the body that can hold references, in `key` and in `collect`. `${foreach.key}`
  does not work in `key` itself.
- A field name needs quotes when it starts with a digit, or has characters other than letters, digits and `_`:
  `${foreach.item."order id"}` or `${foreach.item["order id"]}`.
- When the item lacks the field, the text of the reference stays in the field of the body step. In `key`, it fails the
  step, and in `collect`, it fails the item.
- `${ITEM}` belongs to `parallel`. It does not work here.

**A forgotten `foreach.`** The text `${episode.url}` does not read the item. Dagu takes it for a mistake, and the item
fails:

```text
${episode.url} does not reference the foreach item; use ${foreach.episode.url}
```

It is no mistake when something else has the name `episode`: a variable that holds a JSON object with the field, or a
step, as in `${episode.stdout}`. Only a run knows all variables, so `dagu validate` does not report the mistake.

### Steps in the body

**Order.** `depends` can name only steps of the same body. Steps without `depends` start at the same time, also in a
DAG with `type: chain`. A step outside cannot depend on a step of the body.

**IDs and names.** They must be unique in the body, and different from those of the steps beside the `foreach` step.
Two separate `foreach` steps can use the same IDs.

**Defaults.** The body steps take over `defaults` of the DAG. A key of the body step wins over the default. Only `env`
and `preconditions` are added to those of the step.

**What a body step can read**, besides its item:

- the outputs of steps before the `foreach` step. A reference such as `${steps.list.outputs.episodes}` makes the
  `foreach` step wait for `list`.
- the outputs of body steps of the same item that it depends on, but never those of another item
- `env` of the `foreach` step, and the output variables that this step gets. `env` of the body step wins over both.

`working_dir` of the `foreach` step has no effect in the body. Set it on the body steps or on the DAG.

[Spec 103](103-step-secrets.md#step-scope) defines which secrets a body step gets.

**Child runs.** A body step can start child runs, also with `parallel`. Each item gets child runs of its own, even when
the DAG and the parameters are the same.

The steps of a child run are not in the body, so they cannot read the item. They also do not have `env` of the
`foreach` step or the output variables that it gets. To give a child run such a value, pass it as a parameter or with
[`pass_env`](006-value-resolution-env.md#the-key-pass_env). For the item, `pass_env` names a variable in `env` of the
body step.

**A loop in a loop.** A body step can have `foreach` too. The inner body reads only the inner item. To use the outer
item there, put it into `env` of the inner `foreach` step.

### Steps that a body cannot have

These are validation errors in a body:

| Not valid | Spec |
| --- | --- |
| `human.task` | [Spec 031](031-human-task.md#root-dag-boundary) |
| `agent.run` | [Spec 091](091-agent-node.md#where-an-agent-node-can-run) |
| `chat`, `ask_user` and `conversation` on a step that calls a model | [Spec 114](114-agent-conversations.md#supported-providers-and-keys) |
| The key `secrets` | [Spec 103](103-step-secrets.md#the-key) |
| The key `identity` | [Spec 116](116-workload-identity.md#steps-in-a-foreach-body) |
| A step with `nodes` that does not start a child run | [Spec 089](089-node-targeting.md#rules-for-these-steps) |
| The input and output files of a build step | [Spec 033](033-build-workflows.md) |

A body cannot wait for a person. When a body step has an `approval` or runs an `ask`, or its child run waits for a
person, the item fails. Put the approval before or after the `foreach` step, or use `parallel`.

### `collect`

`collect` takes values out of the body and puts them into the result. Steps after the `foreach` step cannot read the
steps of the body in any other way. In the example, `collect` keeps the text of each summary.

- A name has letters, digits and `_`, and starts with a letter.
- A value is a text, which can hold references to the item and to every step of the body.
- To read a variable that a body step set with `output: <NAME>`, write `${<id>.output}`. `${<NAME>}` does not work
  here.
- Dagu collects the values of an item after its body has succeeded. The item fails when a reference to the item or to
  the output of a step has no value, for example because the step was skipped.

### When an item fails

An item succeeds when every step of its body succeeds or is skipped. A failed body step fails the item, also when
`continue_on` lets the body go on. Only `mark_success` in `continue_on` prevents this.

A failed item does not stop the others. When all have ended, the step has one of these statuses:

| Items | Status of the step |
| --- | --- |
| All succeeded, or there are none | `succeeded` |
| Some failed | `partially_succeeded` |
| All failed | `failed` |

After `partially_succeeded`, the later steps run, because they can still use the results of the other items. The run
ends as `partially_succeeded` too. To stop there instead, let the next step check `summary.failed`.

### Results of `foreach`

With `output: <NAME>`, later steps read the result from the variable `<NAME>` or from `${<id>.output}`. The step writes
it also when items fail. In the example, `SUMMARIES` can hold:

```json
{
  "summary": { "total": 2, "succeeded": 1, "failed": 1 },
  "items": [
    { "index": 0, "key": "ep-1", "status": "failed", "error": "exit status 1" },
    { "index": 1, "key": "ep-2", "status": "succeeded", "outputs": { "summary": "All about ants." } }
  ],
  "outputs": [{ "summary": "All about ants." }]
}
```

| Field | Meaning |
| --- | --- |
| `summary` | The number of items, and how many of them succeeded and failed |
| `items` | Every item, in the order of the list |
| `items[].index`, `items[].key` | The place in the list, from 0, and the [key](#item-keys) |
| `items[].status` | `succeeded`, `failed`, or `not_started` when the step ended before the item could start |
| `items[].outputs` | The [collected](#collect) values of an item that succeeded |
| `items[].error` | Why the item failed, when known |
| `outputs` | The collected values of the items that succeeded, in the order of the list. An item without `collect` has `{}`. |

- The result never repeats the items themselves. To see a value of the item in it, collect the value.
- Unlike `parallel`, the step has no list under `${<id>.outputs}`. Read `${summaries.output.outputs}` instead.

## Large results

The result of a step with `output` must fit into the [`max_output_size`](002-yaml-schema.md#root-fields) of the DAG. A
larger one fails the step, although every item has succeeded.

The list `${<id>.outputs}` of `parallel` has the same limit. A larger list is left out, and its references stay as
text. The step does not fail.

For large data, let the items write files and return only the paths.

## Time limits and stops

When the step reaches its `timeout_sec` or is stopped, no new item starts. The child runs and the bodies that are
running are stopped, like any running step. After a timeout, a `parallel` step ends once its child runs have stopped,
so that a retry of the step never runs next to them. It waits for that up to `max_clean_up_time_sec` of the DAG, and a
stop ends the wait. A child run that has not stopped by then keeps the step from a retry.

The step is then `failed` after a timeout, and `aborted` after a stop. It never counts as succeeded, not even
partially. It can end without a result. If there is one, it shows that not every item succeeded.

## Retries

These rules hold for `retry_policy` of the step and for a retry of the whole run.

**`parallel`** keeps the child runs that succeeded. A failed child run goes on from its failed steps
([Spec 013](013-step-run.md#failures-in-child-runs)).

**`foreach`** runs the body again for every item, also for those that had succeeded. The exception is a child run that a
body step starts. Dagu finds it by the [key](#item-keys) of the item, and of each outer item in a loop in a loop. It
then treats the child run as `parallel` does.

- To repeat only the work that failed, set `retry_policy` on the steps of the body.
- `retry_policy` of the `foreach` step does nothing after `partially_succeeded`, because the step has not failed.

After a [push-back](031-human-task.md#push-back-effects), both start with new child runs.
