# Spec 106: DAG Outputs

A DAG can name its results: the few values that a caller needs from a run. The key `outputs` at the top level of the
DAG gives each result a name, and says which output of which step it is.

## Scope

This spec defines:

- the key `outputs` of a DAG
- when a run has results, and which values they have
- what each caller of a DAG gets

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The key `outputs` of a step | [Spec 012](012-step-outputs.md) |
| The action `outputs.write` | [Spec 050](050-outputs.md) |
| References to the outputs of an earlier step | [Spec 007](007-value-resolution-steps.md) |
| The status of a run | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| DAGs that other agents call over A2A | [Spec 111](111-a2a-agents.md) |

## Example

This DAG reports the orders of a region. It has two results, `total` and `title`:

```yaml
# orders.yaml
params:
  - name: region
    type: string
outputs:
  total: ${count.outputs.orders}
  title: ${describe.outputs.title}
steps:
  - id: count
    run: echo "orders=12" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: orders
        type: json
  - id: describe
    action: outputs.write
    with:
      values:
        title: Orders in ${params.region}
```

This command starts a run:

```sh
dagu start orders.yaml -- region=asia
```

When the run has succeeded, its results are:

```json
{ "total": 12, "title": "Orders in asia" }
```

Every caller gets both: an agent that calls this DAG over A2A, a parent DAG, the API, the web UI and an MCP client.
[What each caller gets](#what-each-caller-gets) says where.

## Terms

- **DAG**: a workflow, written in a YAML file. A file can hold several DAGs, separated by `---`.
- **Step output**: a named value that a step publishes for later steps.
- **Result**: a step output that the key `outputs` of the DAG names.
- **Child run**: a run of a DAG that a step of another DAG starts. The other DAG is the **parent DAG**.
- **A2A**: a protocol with which agents call each other. Dagu can offer a DAG as an A2A agent.

## Three things with the name `outputs`

| In the DAG file | What it does |
| --- | --- |
| The key `outputs` of a step | Declares the values that the step writes to the file `$DAGU_OUTPUT_FILE`. |
| The action `outputs.write` | Publishes values that are written in the DAG file. The step runs no command. |
| The key `outputs` of the DAG | Names results. It makes no value itself, but points to outputs that steps publish. |

## Declaring results

`outputs` is an optional map. Each entry has the name of a result and a reference to one step output. The reference has
one of two forms, which mean the same:

```text
${count.outputs.orders}
${steps.count.outputs.orders}
```

Here, `count` is the `id` of a step, and `orders` is the name of its output.

- **Name.** The name of a result starts with a letter, and has only letters, digits and `_`. It can differ from the
  name of the output.
- **Value.** The value is the reference and nothing else. A fixed value, more text around the reference, or a path into
  the output, such as `${count.outputs.orders.total}`, is a validation error.
- **Step.** The step is at the top level of `steps` in the same DAG. It cannot be a step in the body of a `foreach`, a
  handler, or a step of another DAG in the file.
- **No effect on the run.** The key does not make a step run or wait, and does not change the order of the steps.

`dagu validate` reports each mistake with the name of the entry, such as `outputs.total`.

### Which outputs can be a result

The key has no types. How the step publishes the output decides the type of the result:

| How the step publishes the output | Result |
| --- | --- |
| `outputs` of the step, with `type: string` or no type | A text. `12` becomes `"12"`. |
| `outputs` of the step, with `type: json` | The JSON value. `12` stays the number `12`. |
| `$DAGU_OUTPUT_FILE` of a step without `outputs` | A text for a record. The JSON value for a member of a JSON object. |
| `outputs.write`, `output_schema`, `stdout.outputs`, or `output` as a map | The value, with the JSON type that it has there |
| An action with outputs of its own, such as `human.task` | The same |
| The output file of a [build step](033-build-workflows.md#declarations) | The path of the file, as a text |

These cannot be a result:

- a variable that a step sets with `output: <NAME>`
- anything from a step with `parallel` or `foreach`, because it has no named outputs

To make such a value a result, let a step publish it in one of the ways in the table.

### Names that only a run knows

A result with an output that the step does not have is a validation error. But Dagu does not know the names of some
steps before the run:

- a step that runs another DAG with `dag.run`
- a step with an action that comes from outside the DAG file
- a step whose `output_schema` allows properties that it does not list, except for `chat.completion`
- a step whose `stdout.outputs` publishes a whole object, without naming its fields
- a step that runs a program and has no `outputs`, such as `run`, `docker.run`, `kubernetes.run`, `harness.run` and
  `agent.run`. `ssh.run` is not one of them, since it publishes only outputs that it declares.

For such a step, `dagu validate` accepts any name. When the run does not publish the output, the result is
[left out](#missing-and-wrong-values).

## When a run has results

A run has results when it ended as `succeeded` or `partially_succeeded`. A run with any other status has none, although
some of its steps can have published their outputs.

A run keeps the key `outputs` that the DAG had at its start. A later change of the DAG does not change the results of
the run.

### Missing and wrong values

A result without a value is left out. The caller still gets the others, and no empty text or `null` in its place.

| Case | What is left out |
| --- | --- |
| The step was skipped. | Every result from this step |
| The step failed, and `continue_on` let the run go on. | Every result from this step |
| The output contains a secret. | This result. Dagu stores only the masked text, which is not the real value. |

Two mistakes fail the step ([Spec 012](012-step-outputs.md#errors)): it does not write an output that it declares, or it
writes text that is not JSON to an output with `type: json`. Without `continue_on`, the run then fails too, and has no
results.

An empty text and `null` are values. A step that publishes them has a result.

## What each caller gets

For a successful run of the [example](#example), every caller gets `total` and `title`:

| Caller | Where |
| --- | --- |
| A2A client | In the [result of the task](111-a2a-agents.md#result) |
| Parent DAG with `dag.run` | `${steps.<id>.outputs.total}`, with the `id` of the step that starts the child run |
| Parent DAG with `parallel` | In a list with an entry for each child run ([Spec 018](018-parallel-and-foreach.md#results-of-parallel)) |
| DAG with a step that calls an action package | `${steps.<id>.outputs.total}`. The values must fit the schema `outputs` in the `dagu-action.yaml` of the package. |
| REST API | `GET /api/v1/dag-runs/{name}/{dagRunId}/outputs` |
| Web UI | On the tab **Outputs** of the run |
| MCP client | In the field `outputs` of the run ([Spec 021](021-mcp-read-tool.md#outputs-of-a-run)) |
| Model that has the DAG as a [tool](090-agent-tools.md#the-key-dags) | As JSON, in the result of the tool call |

An A2A client gets the results and nothing else. The other callers get the **outputs of the run**: the results, and the
values that steps publish for callers.

### Outputs of a run

How a step publishes a value decides whether it is an output of the run, also when the DAG does not name it as a result.
These are:

- values from `outputs.write` and `stdout.outputs`
- values from `output`, as a map or as `output: <NAME>`
- outputs of most actions that have their own, such as `browser.run`

These are not:

- outputs that a step writes to `$DAGU_OUTPUT_FILE`, such as `orders` in the example
- the properties of an `output_schema`
- the values that a person enters in a `human.task`
- the output file of a build step

The REST API and the web UI still show these values, but only as the outputs of their step. To give one of them to the
callers of the DAG, name it in `outputs` of the DAG, as the example does with `orders`.

These rules apply to the outputs of a run:

- **Names of results.** A name in `outputs` of the DAG holds only its result, never a value that a step publishes under
  the same name. When the result is [left out](#missing-and-wrong-values), the name is absent.
- **Other equal names.** When several steps publish the same name, the step that is last in the DAG file wins, in
  whatever order they ran. A handler wins over the steps.
- **Types.** A parent DAG gets each value with its JSON type. The API, the web UI and an MCP client get a text, such as
  `{"n":1}` for an object, and an empty text for `null`.
- **Variables.** The API, the web UI and an MCP client show a variable `ORDER_COUNT` as `orderCount`. A parent DAG
  reads it as `${CHILD.outputs.ORDER_COUNT}` when the step that starts the child run has `output: CHILD`.
- **Secrets.** A result that contains a secret is left out. In any other value, Dagu masks the secret.
- **Failed runs.** A run that failed has no results, but it has the values that its steps published, also under the name
  of a result. A parent DAG cannot read them with `${steps.<id>.outputs.<name>}`.
- **Child runs.** What a step with `dag.run` gets from its child run is also an output of the parent run.

This parent DAG uses the title in a step, and makes it a result of its own:

```yaml
outputs:
  title: ${orders.outputs.title}
steps:
  - id: orders
    action: dag.run
    with:
      dag: orders
      params:
        region: asia
  - id: send
    run: ./send.sh "${steps.orders.outputs.title}"
```
