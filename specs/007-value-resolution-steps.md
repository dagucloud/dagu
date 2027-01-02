# Spec 007: References to Step Outputs

A step can publish outputs, which are values with a name for later steps. A later step reads one with a reference such
as `${steps.build.outputs.image}`. This spec defines which text the reference gives, and how it decides the order of
the steps.

```yaml
steps:
  - id: build
    run: |
      ./build.sh
      echo "image=shop:v1.2.3" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    env:
      - IMAGE: ${steps.build.outputs.image}
    run: ./deploy.sh "$IMAGE"
```

`build` publishes the output `image`. `deploy` reads it, so Dagu starts `deploy` after `build`, although `deploy` has no
`depends`. The script `deploy.sh` gets `shop:v1.2.3`.

## Scope

This spec defines:

- how to write a reference to an output of a step
- the text that a field gets for each kind of value, and how to read a part of a value
- which steps wait for each other because of a reference
- what happens when the output has no value
- where the reference does not work, and what to use there

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| All kinds of references, which fields can hold them, and the notices about references without a value | [Spec 003](003-value-resolution.md) |
| How a step publishes outputs | [Spec 012](012-step-outputs.md), [Spec 050](050-outputs.md) |
| The ID of a step, and the key `depends` | [Spec 009](009-step-reference.md) |
| The status of a step, and runs that [take over outputs](013-step-run.md#values-that-the-selected-steps-get) of another run | [Spec 013](013-step-run.md) |
| `parallel` and `foreach` | [Spec 018](018-parallel-and-foreach.md) |
| Outputs that hold a secret | [Spec 069](069-secrets-providers.md#outputs-that-hold-a-secret) |
| The results of a DAG, and what a parent DAG gets from a child run | [Spec 106](106-dag-outputs.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. Its **root** is the top level of the file.
- **Output**: a value that a step publishes under a name, for later steps.
- **Reference**: text in a field that Dagu replaces with a value, such as `${steps.build.outputs.image}`.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as the
  failure of the run.
- **Child run**: a run of a DAG that a step of another run starts.

## Writing the reference

The reference names a step and one of its outputs: `${steps.<id>.outputs.<name>}`.

- `<id>` is the `id` of a step in the same DAG. The `name` of a step does not work here.
- `<name>` is the name of an output of this step.
- Both start with a letter and contain only letters, digits and `_`. Upper and lower case matter.

After `<name>`, the reference can [read a part of the value](#reading-a-part-of-a-value), such as
`${steps.build.outputs.meta.tags[0]}`.

Text with other parts, such as `${steps.build.exit_code}`, is not a reference. It stays as it is, and Dagu does not warn
about it.

[Spec 003](003-value-resolution.md#escaped-dagu-references) defines how to write text that only looks like a reference.

### Which outputs it can read

The reference works in the same way for every kind of output:

- an output that the step writes to `$DAGU_OUTPUT_FILE`, with or without `outputs` ([Spec 012](012-step-outputs.md))
- a value of the action `outputs.write` ([Spec 050](050-outputs.md))
- a value from `output` in the form of a map, from `stdout.outputs` or from `output_schema`
- an output that an action has by itself, such as those of `mail.search`
  ([Spec 073](073-mailbox-actions.md#outputs-of-mailsearch)) and `human.task`
  ([Spec 031](031-human-task.md#what-later-steps-get))
- an output of the child run that the step starts ([Spec 106](106-dag-outputs.md#what-each-caller-gets))
- the output file of a build step. The value is the path of the file ([Spec 033](033-build-workflows.md)).

It cannot read these:

- **The variable that `output: NAME` sets.** Read the variable, such as `$NAME`
  ([Spec 006](006-value-resolution-env.md#output-variables)).
- **The result of a step with `parallel` or `foreach`.** Spec 018 defines how to read the results of
  [`parallel`](018-parallel-and-foreach.md#results-of-parallel) and
  [`foreach`](018-parallel-and-foreach.md#results-of-foreach).

## The text that a field gets

A field holds text, so Dagu turns the value into text:

| Value | Text |
| --- | --- |
| Text | The text as it is, also with several lines |
| Number or boolean | As in every field ([Spec 003](003-value-resolution.md#string-insertion)). `1.50` becomes `1.5`. |
| List or object | JSON on one line, such as `["a.csv","b.csv"]`. The names in an object can get another order. |
| Null | `null` |

**Outputs in `$DAGU_OUTPUT_FILE`** are different. The field gets exactly the text that the step wrote, also for an
output with `type: json`. So `1.50` stays `1.50`, and `"api"` keeps its quotes. When the file holds a JSON object,
[Spec 012](012-step-outputs.md#output-values) defines the text of a declared output. A step without `outputs`
publishes the values of the object, and the table above applies to them.

**In `run`**, the text becomes a part of the command, and the shell interprets it. Put a value that you do not control
into `env`, as `deploy` does in the first example ([Spec 003](003-value-resolution.md#shell-commands)).

**Lists of items.** `parallel`, and `items` of a `foreach`, take the JSON of a list and work through its entries
([Spec 018](018-parallel-and-foreach.md)).

### Reading a part of a value

After the name of the output, `.<field>` reads a field of an object, and `[<n>]` reads an entry of a list. The
entries of a list count from 0. The parts can follow each other:

```yaml
steps:
  - id: inspect
    run: |
      echo 'meta={"image":"api","tags":["v1","latest"]}' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: meta
        type: json
  - id: deploy
    env:
      - IMAGE: ${steps.inspect.outputs.meta.image}
      - TAG: ${steps.inspect.outputs.meta.tags[0]}
    run: ./deploy.sh "$IMAGE" "$TAG"
```

The script gets `api` and `v1`. The part becomes text as the table above shows.

To find the part, Dagu reads the text of an output in `$DAGU_OUTPUT_FILE` as JSON, also without `type: json`. When the
value has no such part, the step [fails](#outputs-without-a-value).

## Inferred dependencies

A step with a reference to an output waits for the other step, as if `depends` named it. This is called an inferred
dependency. So the step does not need `depends` for the reference to work.

- **Together with `depends`.** The step waits for the steps in `depends` and for those that it refers to. An empty
  `depends: []` does not change this.
- **Other references** add no dependency. Examples are the [short form](#the-short-form) `${build.outputs.image}` and
  the variable that `output: NAME` sets. For these, name the other step in `depends`.
- **Cycles.** Two steps that read each other are an error when Dagu loads the DAG. The error names both steps. In a DAG
  with `type: chain`, a reference to a later step is such an error too.
- **Agent DAGs.** In a DAG with `type: agent`, the agent decides the order, and references add no dependency. An action
  can read the [outputs of earlier actions](032-agent-dag.md#outputs-of-earlier-actions).

In two cases, `depends` does more than a reference:

- A `chat.completion` step goes on with the conversation of a step in its `depends`
  ([Spec 059](059-chat-completion.md#messages-of-earlier-steps)).
- In a build workflow, a step always runs when a step in its `depends` has run. With only a reference, Dagu can reuse
  the earlier result of the step ([Spec 033](033-build-workflows.md#planning-and-references)).

`dagu validate -v` lists each inferred dependency with the field that it comes from:

```text
NOTE   release.yaml: build -> deploy is inferred from steps[1].env[0].
```

The graph in the web UI draws them as dashed lines. In the API, they are in the field `inferredDepends` of the step.

### Steps in a `foreach`

- **From a body step to a step before the `foreach`.** The whole `foreach` step waits. In `key` and `collect`, a
  reference adds no dependency, so name the other step in `depends` of the `foreach` step.
- **Between two steps of the body.** A reference adds no dependency. Name the other step in `depends` of the body step.
  Without it, the reference stays as text, and `dagu validate` does not warn about it.

## Outputs without a value

What happens depends on the step that should publish the output:

| Case | The step with the reference |
| --- | --- |
| The other step was skipped. | It is [skipped too](023-preconditions.md#steps-after-a-skipped-step). |
| The other step failed. | It does not run ([Spec 013](013-step-run.md#failed-steps-and-run-status)). |
| The other step was skipped or failed, and its `continue_on` lets the run go on. | It runs, and the reference stays as text. |
| The other step succeeded, but published no output with this name, or the value has no such part. | It fails. |
| No step has the ID. | It runs without waiting, and the reference stays as text. |

A failed step publishes no outputs, also when it wrote them before it failed.

The step fails before it starts. Dagu resolves `output` in the form of a map and the condition of `repeat_policy` only
after the program has run, so a reference there fails the step after the program. The error names the outputs that the
other step published, and never shows a value:

```text
step "build" published no output "verison"; it published: count, version
```

The text that stays can make the step fail. In `run`, most shells refuse it with `bad substitution`
([Spec 003](003-value-resolution.md#unresolved-references)). There is no way to write a default into the reference.

Dagu helps to find such a mistake:

- **Before the run**, `dagu validate` warns when no step has the ID, when the step does not publish an output with this
  name, or when the field [cannot read outputs](#where-the-reference-does-not-work). For some steps,
  [only a run knows the names](106-dag-outputs.md#names-that-only-a-run-knows) of the outputs. Then there is no warning.
- **In a run**, the log of the run has a warning for each reference that stays as text.

## Repeated steps and retries

- **Several executions.** `retry_policy` and `repeat_policy` can run a step several times. Later steps get the outputs
  of the last execution.
- **A retry of the run or of one step** does not run the earlier steps again when they succeeded. The step reads the
  outputs that Dagu stored for them.
- **Secrets** are masked in stored outputs. After a retry, a step that reads such an output
  [fails](069-secrets-providers.md#after-a-retry).

## Where the reference does not work

In these places, the reference stays as text:

| Place | What to do instead |
| --- | --- |
| A field in the root of the DAG, such as `env` or `preconditions` | Write the reference in the step that needs the value. Dagu uses the root fields before the first step. |
| A handler | Use the [short form](#the-short-form). In `init`, no output exists, because it runs before the steps. |
| The step that publishes the output, also in its `repeat_policy` | Keep the value in the script. A [repeat condition](075-repeat-policy.md) can read the variable that `output: NAME` sets. |
| A step outside a `foreach` that refers to a step in its body | Use [`collect`](018-parallel-and-foreach.md#collect). |
| Another DAG, also one in the same file | Pass the value to the child run [as a parameter](003-value-resolution.md#params-of-a-child-run). |
| A field that Dagu keeps as written, such as `name` or the text of a template | [Spec 003](003-value-resolution.md#fields-that-stay-as-written) lists these fields. |

The key `outputs` in the root of a DAG uses the same reference to name the results of the DAG. It has
[rules of its own](106-dag-outputs.md#declaring-results).

## The short form

An output also has a short form without `steps.`, such as `${build.outputs.image}`. The two forms differ:

| | `${steps.build.outputs.image}` | `${build.outputs.image}` |
| --- | --- | --- |
| Makes the step wait for `build` | Yes | No. Name `build` in `depends`. |
| Works in a handler | No | Yes, except in `init` |
| Can read a name with other characters | No | Yes, such as `${build.outputs["image-tag"]}` |
| `build` published other outputs, but not this one or not this part | The step fails | `<nil>` |

In a step, prefer the form with `steps.`, because it also takes care of the order.

### Other values of a step

Only the short form reads the other things that a step leaves behind:

| Reference | Value |
| --- | --- |
| `${build.outputs}` | All outputs, as one JSON object |
| `${build.output}` | What the key `output` captured, such as the text that the step printed |
| `${build.exit_code}` | The exit code |
| `${build.stdout}`, `${build.stderr}` | The path of the log file, not the text in it |

[Spec 003](003-value-resolution.md#short-step-references) defines these references, and the mistakes in them that Dagu
reports.
