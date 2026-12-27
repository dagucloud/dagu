# Spec 113: MCP Watch Tool

`dagu_watch` is the MCP tool with which an AI client waits until a run or a DAG changes. The call returns as soon as
there is something new, so the client does not have to read the same thing again and again.

## Scope

This spec defines:

- what a client can watch, and what counts as a change
- how long a call waits
- the fields, the result and the errors of the tool

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint, sign-in, `dagu://` URIs, and the notices about a run | [Spec 020](020-mcp-server.md) |
| `dagu_read`, which defines the data of a run and of a DAG | [Spec 021](021-mcp-read-tool.md) |
| `dagu_execute`, which starts, stops and retries runs, and can wait for the end | [Spec 036](036-mcp-execute-tool.md) |

## Goal

An agent that follows a run wants to know when a step fails, when the run needs a person, and when it ends. With
`dagu_watch`, it says which state it has already seen, and gets the next one.

### Example: start a run and follow it to the end

The DAG `nightly-report` has one step, `report`. The results below leave out `references` and some fields of `data`.

**1. Start the run.** The agent calls `dagu_execute`:

```json
{
  "action": "start",
  "name": "nightly-report"
}
```

The result has the ID of the new run in `dagRunId`.

**2. Watch for the first time.** The agent calls `dagu_watch` with this ID:

```json
{
  "target": "run",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B"
}
```

The answer comes at once. It has the run as it is now, and a `version`, which stands for this state:

```json
{
  "target": "run",
  "uri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B",
  "changed": true,
  "version": "9f86d081884c7d65",
  "data": {
    "status": 1,
    "statusLabel": "running",
    "steps": [{ "name": "report", "status": 1, "statusLabel": "running" }]
  }
}
```

**3. Watch again.** The agent sends this version as `since`, and lets the call wait for up to 5 minutes:

```json
{
  "target": "run",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "since": "9f86d081884c7d65",
  "waitTimeoutSeconds": 300
}
```

After 40 seconds, the run ends, and the call returns:

```json
{
  "target": "run",
  "uri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B",
  "changed": true,
  "version": "2c26b46b68ffc68f",
  "data": {
    "status": 4,
    "statusLabel": "succeeded",
    "steps": [{ "name": "report", "status": 4, "statusLabel": "succeeded" }]
  }
}
```

In a longer run, the agent repeats step 3, each time with the newest `version`, until the run has ended.

## Terms

- **MCP**: the Model Context Protocol, through which an AI client, such as Claude Code, calls the tools of a server.
- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG. The DAG name and the run ID identify it.
- **Child run**: a run that a step of another run starts.
- **Root run**: the run at the top, which no step started.
- **Version**: a short text that stands for the state in a result. Two results with the same `data` have the same
  version.

## Which way to wait

| What the agent needs | What to use |
| --- | --- |
| The end of a run that it is about to start, retry or continue | [`wait`](036-mcp-execute-tool.md#waiting-for-the-result) of `dagu_execute`. The action and the wait are one call, which returns when the run ends or needs a person. |
| The progress of a run, step by step | `dagu_watch` |
| Changes of a child run, a DAG or its YAML | `dagu_watch` |
| The end of a run, while the agent does other work | A [notice](020-mcp-server.md#updates-of-a-run), when the client supports them |

When the time of a `wait` is over before the run has ended, the agent can go on with `dagu_watch`.

## What to send

A call names what it watches in one of two ways, never both: with `target` and its fields, or with `uri` alone.

| What to watch | `target` | Required fields | `uri` |
| --- | --- | --- | --- |
| A run | `run` | `name`, `dagRunId` | `dagu://runs/{name}/{dagRunId}` |
| A child run | `run` | `name`, `dagRunId`, `subRunId` | `dagu://runs/{name}/{dagRunId}/sub/{subRunId}` |
| A DAG | `dag` | `name` | None |
| The YAML of a DAG | `dag_spec` | `name` | `dagu://dags/{name}/spec` |

For a child run, `name` and `dagRunId` still name the root run.

These fields and the [rules for them](021-mcp-read-tool.md#calling-the-tool) are the same as for `dagu_read`, with one
exception. `dagRunId` cannot be `latest`, because that means another run as soon as a new one starts. To follow the
newest run, get its real ID with `dagu_read` first.

Two more fields control the wait:

| Field | Type | Meaning |
| --- | --- | --- |
| `since` | string | The `version` of the last result. Without it, the call does not wait. |
| `waitTimeoutSeconds` | integer | The longest wait in seconds, from 1 to 300. The default is 60. |

## How long a call waits

- **No wait.** The call returns at once when it has no `since`, or when the state already differs from `since`.
- **Wait.** Otherwise, it returns at the first change, or when the time is over. For a longer wait, the client calls
  again.
- **Delay.** A change of a run arrives within seconds, and any other change within about 30 seconds.
- **Other time limits.** Dagu sends nothing before the wait ends. A client or a proxy that cuts off long requests
  must allow more time than `waitTimeoutSeconds`.
- **Cancel.** A client can cancel a call that waits. The call then ends without a result.

## What counts as a change

A call compares `data`, which has the same fields as in `dagu_read`. Any difference counts, even a small one:

| `target` | Changes | No changes |
| --- | --- | --- |
| [`run`](021-mcp-read-tool.md#run-one-run) | The run or one of its steps gets another status. A step starts a child run or is tried again. | New lines in a log, the items of a `foreach` step, and the steps of a [child run](#watching-a-child-run) |
| [`dag`](021-mcp-read-tool.md#dag-one-dag) | A new run starts, or the latest run gets another status. A setting changes, or the schedule is switched off. The next start moves. | The steps of the latest run, and edits that `data` does not show, such as another command in a step |
| [`dag_spec`](021-mcp-read-tool.md#dag_spec-the-yaml-of-a-dag) | The text of the YAML or its errors | Runs of the DAG |

While a run is queued, a call can also return without any news, because `conditions` has the time of the last check.

## Result

| Field | When | Meaning |
| --- | --- | --- |
| `changed` | Always | `true`: `data` has a new state, or the call had no `since`. `false`: the time is over, and nothing has changed. |
| `version` | Always | The version of the current state |
| `data` | When `changed` is `true` | The whole current state, not only the difference |
| `target`, `references` | Always | As in [`dagu_read`](021-mcp-read-tool.md#result) |
| `uri` | Except for `dag` | The URI of what was watched |

The text of the result says whether something changed. A result with `uri` also has the same MCP resource link as in
`dagu_read`.

When nothing has changed, the client already has the data, so the result is short:

```json
{
  "target": "run",
  "uri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B",
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ],
  "changed": false,
  "version": "9f86d081884c7d65"
}
```

## How to miss nothing between two calls

Send the `version` of the latest result as `since`, also after `changed: false`. A change that happened between two
calls is then not lost: the next call returns at once.

- **Only the latest state.** A result has the state at that moment, not a list of all changes. A step that starts and
  ends between two results shows up only as ended.
- **Comparing versions.** A client can only check whether two versions are equal. The text of a version has no other
  meaning.
- **Old versions.** A version does not expire. With any `since` that is not the current version, the call returns the
  current state at once.

## When the run has ended

The tool does not say that a run has ended. The client looks at `statusLabel` in `data`. These statuses mean the end:
`succeeded`, `partially_succeeded`, `failed`, `aborted` and `rejected`.

- **First call.** For a run that has already ended, a call without `since` returns the final state at once.
- **Another call.** With the version of this state as `since`, a call waits the full time and returns
  `changed: false`. So a client stops when it sees one of these statuses.
- **Retry.** A retry makes the run active again. This counts as a change.

A run with the status `waiting` has not ended. It needs a [decision or an
answer](036-mcp-execute-tool.md#deciding-a-waiting-step) of a person, or a free worker.

## When the run does not exist

The call fails at once with `resource_not_found`. It does not wait until the run appears. A child run can be in
`subRuns` before it starts, and until then, it is not found either.

To wait for the next run of a DAG, [watch the DAG](#watching-a-dag).

## Watching a child run

The result of a run has its own steps, but not those of its child runs. After a step has started a child run, the step
changes only when the whole child run has ended, or has stopped to wait, for example for a person. A step with several
parallel child runs changes only when this is true for all of them.

To follow the steps of a child run, watch the child run itself. The step that started it has its URI in `subRuns`:

```json
{
  "uri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B/sub/orders-child-run"
}
```

## Watching a DAG

With `target: dag`, a client learns when the next run starts, also when the schedule or a person starts it. The field
`latestRun` then has another `dagRunId`, and a `uri` with which the client can watch this run. `latestRun` is one run
only. When runs overlap, the end of another one does not show.

With a schedule, `data` also changes when no run starts: each time a planned start passes, `nextRun` moves on.

To notice every edit of the workflow, watch `dag_spec` instead.

## Watching several things

One call watches one thing. For several, a client makes one call for each, and the calls can wait at the same time. A
client that can send only one call at a time watches in turns, with a short wait for each. With `since`, it misses
nothing in between.

Lists, such as `runs` and `dags`, cannot be watched.

## What a wait costs

- **No change in Dagu.** A call only reads. Everyone who can read a thing with `dagu_read` can watch it.
- **Load on the server.** While a call waits, Dagu reads only the thing that it watches, at most once a second. This is
  about the load of one browser tab that shows the same thing.
- **Text for the agent.** Each result with a change has the whole state. An agent that follows a long run with many
  steps reads a lot of text. When only the end matters, `wait` or a notice needs less.

## Namespaces

While `experimental_namespaces` is on, the [rules of Spec 020](020-mcp-server.md#namespaces) hold here too:

- The field `namespace`, or the parameter `namespace` of a URI, names the [namespace](102-namespaces.md) of the DAG or
  the run. The result repeats it as `namespace`.
- DAGs of the shared [library](102-namespaces.md#library) and their runs cannot be watched. A call that selects
  the library, by the field `library` or in a URI, fails with `invalid_tool_input`. Read them with `dagu_read`.

## Errors

A failed call returns an MCP tool result with `isError: true` and an error object, with the
[fields of Spec 021](021-mcp-read-tool.md#errors):

```json
{
  "code": "invalid_tool_input",
  "message": "dagu_watch takes the run's own dagRunId, not latest: read the run with dagu_read to get it.",
  "field": "dagRunId",
  "uri": "dagu://runs/nightly-report/latest"
}
```

`code` and `message` are always there. A client decides by `code`, since the wording of `message` can change.

| Code | Cause |
| --- | --- |
| `invalid_tool_input` | The input is not a JSON object, or has neither `target` nor `uri`, or has both. A field is unknown, missing, not allowed for the target, or has a wrong value, such as a `waitTimeoutSeconds` over 300. |
| `unsupported_read_target` | `target` is not `run`, `dag` or `dag_spec`. |
| `invalid_resource_uri` | `uri` is not a `dagu://` URI, has an unknown form, or has a wrong parameter. |
| `unsupported_resource` | `uri` names something else than a run, a child run or the YAML of a DAG. |
| `resource_not_found` | The run, the DAG or the namespace does not exist, or the caller must not know that it exists. |
| `resource_unavailable` | The thing exists but cannot be read now, the read took too long, or the caller lacks the right to read it. Or Dagu cannot wait for changes now, for example because the server is shutting down. |
| `internal_error` | The server failed unexpectedly. |

A call can also fail while it waits, for example when somebody deletes the run. After `resource_unavailable`, a client
can send the same call again with the same `since`, and misses nothing.
