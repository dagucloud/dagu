# Spec: MCP Execute Tool

Status: Implemented.

## Scope

This spec defines the `dagu_execute` MCP tool-call contract: input fields,
action contracts, step decisions, wait behavior, successful output, resource
links, and tool-level errors.

This spec does not define the MCP endpoint, authentication, API-key surfaces,
`dagu://` URI grammar, MCP resource reads, `dagu_read`, `dagu_change`,
prompts, subscriptions, REST response schemas, queue selection policy, run
execution semantics, storage internals, or MCP SDK internals.

Related specs: [020: MCP Server](020-mcp-server.md) defines the MCP endpoint,
authentication, and `dagu://` resource URI model used by this tool.
[021: MCP Read Tool](021-mcp-read-tool.md) defines the run detail model
reused by wait output and read before a step decision.
[031: Human Task](031-human-task.md) defines human-task completion and
push-back.

## Goal

`dagu_execute` gives MCP clients one way to start, enqueue, retry, and stop
DAG-runs, to decide steps that wait for a person, and optionally to wait for an
identified run's result inside the same tool call.

## Behavior

### Tool Identity

Rules:

- The tool name is `dagu_execute`.
- A successful call performs exactly the requested execution action. It must
  not create, update, delete, or rename DAG definitions or Wiki pages.
- Audit, metrics, logging, and transport side effects are allowed.

### Input

Tool input is a JSON object. Fields outside this table fail with
`invalid_tool_input`.

| Field | Type | Required rule | Meaning |
| --- | --- | --- | --- |
| `action` | string | Required. One of `start`, `enqueue`, `retry`, `stop`, `approve`, `reject`, `push_back`, `backfill`, `backfill_resume`, `backfill_cancel`, `add_worker`. | Execution action. |
| `targetType` | string | Optional. One of `dag`, `inline_spec`, `run`. | Target type. Defaults to `run` for `retry`, `stop`, `approve`, `reject`, and `push_back`, `inline_spec` when `spec` is present, otherwise `dag`. |
| `name` | string | Required, except for `add_worker`, which refuses it. | DAG name, including the identity used for inline runs. |
| `spec` | string | Required for `targetType=inline_spec`; otherwise forbidden. | Inline DAG YAML document for `start` and `enqueue`. |
| `dagRunId` | string | Required for `retry`, `stop`, `approve`, `reject`, and `push_back`; optional override for `start` and `enqueue`. | DAG-run identifier. |
| `params` | string or object | Optional for `start` and `enqueue`. | Runtime parameters. An object is canonicalized to its compact JSON encoding. |
| `queue` | string | Optional for `enqueue`. | Queue override. |
| `singleton` | boolean | Optional for `start` and `enqueue`. | Reject duplicate running or queued DAG-runs. |
| `noReuse` | boolean | Optional for `start` and `enqueue`. | Execute eligible build steps without reusing prior materializations. |
| `profile` | string | Optional for `start` and `enqueue`. | Runtime profile for this run only. When absent, a stored DAG keeps its default profile resolution and an inline spec runs without a profile. |
| `labels` | array of strings | Optional for `start`, `enqueue`, and `add_worker`. | For `start` and `enqueue`, additional labels, each `key=value` or key-only. For `add_worker`, worker labels for the commands, each `key` or `key=value` that a worker accepts ([Spec 108](108-peer-transport.md) §Add Worker). |
| `scheduleTime` | string | Optional for `start` and `enqueue` with `targetType=dag`. | Schedule slot the run is for: `latest`, a date, a time without an offset in the schedule's zone, or an RFC 3339 time with an offset. A slot later than now fails. A time that is not a fire time adds a warning. |
| `stepName` | string | Optional for `retry`; required for `approve`, `reject`, and `push_back`. | Step to retry, or the waiting step to decide. |
| `includeDownstream` | boolean | Optional for `retry`. Requires `stepName`. | Retry the selected step and every reachable descendant. |
| `subDAGRunId` | string | Optional for `approve`, `reject`, and `push_back`. | Sub-DAG run of `dagRunId` that owns the waiting step. |
| `inputs` | object | Optional for `approve` and `push_back`. | Values for the waiting step. |
| `reason` | string | Optional for `reject`. | Reason recorded with the rejection. |
| `attemptId` | string | Optional for `retry`, `approve`, `reject`, and `push_back`. | Attempt the retry or decision is based on. |
| `backfillId` | string | Required for `backfill_resume` and `backfill_cancel`. | Backfill identifier. |
| `from`, `to`, `by`, `slots`, `rerun` | string, string, string, array of strings, string | Optional for `backfill`. | The slots to backfill, as for `dagu backfill start` ([Spec 086](086-backfill.md)). |
| `maxConcurrency`, `onFailure` | integer, string | Optional for `backfill` and `backfill_resume`. | Runs of the backfill at once, and `stop` or `continue` after a slot fails. |
| `dryRun`, `revision` | boolean, string | Optional for `backfill` and `backfill_resume`. | Return the plan only; refuse a plan that changed since `revision`. |
| `stopRunning` | boolean | Optional for `backfill_cancel`. | Also stop the backfill's running and waiting runs. |
| `address`, `reusable`, `expiresIn` | string, boolean, string | Optional for `add_worker`. | The invite to create, as [Spec 108](108-peer-transport.md) §MCP Action states. |
| `wait` | boolean | Optional. | Wait for the identified run to reach a terminal state. |
| `waitTimeoutSeconds` | integer | Optional. Requires `wait`. From `1` through `300`; defaults to `60`. | Maximum wait duration. |

Rules:

- Unknown fields, non-null values of the wrong type, unknown `action` values,
  and unknown `targetType` values fail with `invalid_tool_input`.
- `null` field values are treated as absent.
- String values other than `spec` are trimmed of leading and trailing
  whitespace; a string that is empty after trimming is treated as absent,
  except `attemptId`, which then fails with `invalid_tool_input`.
- `targetType=run` is valid only for `retry`, `stop`, `approve`, `reject`, and
  `push_back`, and those actions require it.
- `params`, `singleton`, `noReuse`, `profile`, and `scheduleTime` are
  valid only for `start` and `enqueue`; `labels` is valid only for `start`,
  `enqueue`, and `add_worker`; `scheduleTime` is valid only with
  `targetType=dag`; `queue` is valid only for `enqueue`; `includeDownstream` is
  valid only for `retry`; `stepName` is valid only for `retry`, `approve`,
  `reject`, and `push_back`; `subDAGRunId` is valid only for `approve`,
  `reject`, and `push_back`; `attemptId` is valid only for `retry`, `approve`,
  `reject`, and `push_back`; `inputs` is valid only for `approve`
  and `push_back`; and `reason` is valid only for `reject`.
- The backfill actions take only `action`, `name`, and their own fields above;
  `backfill` also takes `params` and `profile`. Any other field fails with
  `invalid_tool_input`, and a backfill field fails with `invalid_tool_input`
  for any other action.
- `add_worker` takes only `action`, `address`, `reusable`, `expiresIn`, and
  `labels`. Any other field fails with `invalid_tool_input`, and `address`,
  `reusable`, or `expiresIn` fails with `invalid_tool_input` for any other
  action.
- `inputs` that is not a JSON object fails with `invalid_tool_input`.
- Supplying a field for an action that does not support it fails with
  `invalid_tool_input`, even when a boolean is `false` or an array is empty.

### Action contracts

| Action | Effect |
| --- | --- |
| `start` | Runs a stored DAG (`targetType=dag`) or an inline spec (`targetType=inline_spec`). |
| `enqueue` | Enqueues a stored DAG or inline spec for queue-based execution. |
| `retry` | Retries an existing DAG-run, optionally scoped to `stepName` and its downstream steps. |
| `stop` | Requests termination of an existing DAG-run. |
| `approve` | Approves a waiting approval gate, or completes a waiting human task. |
| `reject` | Rejects a waiting approval gate. |
| `push_back` | Pushes a waiting approval gate or human task back for re-execution. |
| `backfill` | Plans a backfill of the DAG named by `name` and, unless `dryRun`, submits it. |
| `backfill_resume` | Runs again the slots of a backfill that have neither succeeded nor been skipped. |
| `backfill_cancel` | Cancels an open backfill. |
| `add_worker` | Returns join readiness and, with `address`, creates a worker invite, as [Spec 108](108-peer-transport.md) §MCP Action states. Admin only, for local MCP callers; a call Dagu Cloud carries over the relay is refused with `unauthorized`. |

### Retry

`retry` retries the latest attempt of the run that `name` and `dagRunId`
identify.

Rules:

- Without `attemptId`, the retry applies to whichever attempt is the run's
  latest when the call is handled.
- When `attemptId` is given and is not the run's latest attempt, which the
  Spec 021 run detail reports as `attemptId`, the call fails with `conflict`,
  starts nothing, and reports the latest attempt as `details.attemptId`.
  `reason` is `attempt_superseded` when `attemptId` names an earlier attempt
  of the run, a dequeued one included, and `attempt_not_found` when the run has no such attempt. A
  client passes the `attemptId` it read, so a retry based on that read does
  not retry an attempt made after it, such as one an automatic retry or
  another caller started.
- The check holds until the retry's new attempt exists: the retry creates
  that attempt only while the named attempt is still the run's newest,
  including an attempt another caller has created but not yet recorded a
  status for. A retry that runs through a queue is admitted under the same
  rule, and its queue item runs only for that admission; an item whose
  attempt a newer one replaced is dropped and starts nothing.
- When the retry's process or worker finds a newer attempt before it
  creates its own, the call fails with the same `conflict`. A retry that runs
  as a local process creates its attempt after the call is accepted, and the
  call waits up to 15 seconds for it; a refusal after that shows only in the
  run.
- `attemptId` that is empty after trimming fails with `invalid_tool_input`
  rather than being treated as absent.

### Backfill actions

- The output of `backfill` and `backfill_resume` holds the `plan`, and, when a
  backfill was submitted or was already open with the same options,
  `backfill` and `backfillId`; `existing` is `true` for one already open.
  The output of `backfill_cancel` holds the cancelled `backfill`.
- A `revision` the plan no longer has fails with `conflict`, starts nothing,
  and returns the new plan as `details.plan`.
- Cancelling an ended backfill fails with `conflict`.
- `backfill_resume` and `backfill_cancel` fail with `invalid_tool_input` on
  `backfillId` when the backfill belongs to another DAG than `name`. Their
  `dagName` is the backfill's DAG.
- A backfill action's `targetType` is `dag` and its `dagRunId` is empty.

### Step decisions

`approve`, `reject`, and `push_back` decide one step that waits for a person:
an approval gate or a human task, as reported under `steps` by the Spec 021 run
detail model.

Rules:

- The decided step is the step named `stepName` in the run that `name` and
  `dagRunId` identify, or in its sub-DAG run `subDAGRunId` when given.
- A run or sub-DAG run that does not exist, or that has no step named
  `stepName`, fails with `resource_not_found`.
- When `attemptId` is given and differs from the decided run's current
  attempt, which the Spec 021 run detail reports as `attemptId`, the call fails
  with `conflict`, changes nothing, and reports the current attempt as
  `details.attemptId`. A client passes the `attemptId` it read, so a decision
  based on a read of an earlier attempt is refused.
- A step that is not waiting fails with `conflict`, changes nothing, and the
  message names the step's current status.
- A decision requires the same authorization as the equivalent REST operation;
  a caller without it fails with `unauthorized` and changes nothing.
- A decision that leaves the run ready to continue resumes it exactly as the
  equivalent REST operation does.

Approval gates:

| Action | Effect |
| --- | --- |
| `approve` | The step succeeds. `inputs` supplies approval input values, each a string. |
| `reject` | The step and the run are rejected, recording `reason` when given. |
| `push_back` | The step is pushed back for re-execution with `inputs` as feedback values, each a string. |

- A non-string `inputs` value fails with `invalid_tool_input` and changes
  nothing.
- An `approve` that omits a name the gate lists as required fails with
  `invalid_tool_input` and changes nothing.

Human tasks:

| Action | Effect |
| --- | --- |
| `approve` | Completes the task with `inputs` as its input object. |
| `push_back` | Pushes the task back with `inputs` as its feedback object. |
| `reject` | Fails with `invalid_tool_input` naming field `action`; human tasks cannot be rejected. Nothing changes. |

- `inputs` follows the typed JSON input rules of Spec 031 `--inputs-json`; an
  omitted `inputs` supplies `{}`.
- Input that the task's form or feedback form refuses fails with
  `invalid_tool_input` and changes nothing.

### Wait behavior

Rules:

- Wait applies after the requested action succeeds and only when a run is
  identified by `name` and a DAG-run ID.
- The call returns when the run reaches a terminal state, stops at a waiting
  checkpoint, or the timeout elapses, whichever comes first.
- A waiting checkpoint is a run with at least one step waiting on manual
  action. A run that reports the waiting status with no such step resumes on
  its own, and the wait continues.
- A run stopped at a waiting checkpoint makes no further progress without an
  operator; the output reports `completed=false`.
- On timeout the run keeps executing; the output reports `completed=false`.
- A wait failure after a successful action is reported inside the successful
  output, not as a tool error.

## Output

A successful result has a text content item describing the outcome and, when a
run is identified, resource-link content items for the run detail and run log
resources.

Structured output rules:

- Output always has `action`, `targetType`, `dagName`, `dagRunId`, and
  `references`, except for `add_worker`, whose output Spec 108 §MCP Action
  defines.
- When a run is identified, output has `runUri` and `logsUri` with canonical
  `dagu://runs/...` URIs.
- Without `wait`, output for an identified run has `subscribe` guidance text.
- `start` and `enqueue` output has `warnings`, an array of strings, when the
  request drew any, such as a `scheduleTime` that is not a fire time.
- Step decision output also has `stepName`, and `subDAGRunId` when given.
- Without `wait`, step decision output has the `status` and `statusLabel` of
  the run that `name` and `dagRunId` identify, observed after the decision
  when that run could be read.
- With `wait`, output has `completed` boolean plus the last observed `status`
  and `statusLabel` when at least one poll succeeded.
- With `wait`, a completed run's output has `run` holding the Spec 021 run
  detail model, including per-step statuses and errors, and the run's outputs
  under the same `outputs`, `outputsOmitted`, and `outputsError` rules.
- With `wait`, a run stopped at a waiting checkpoint has `run` holding the same
  model, including each waiting step's human-task or approval prompt and, when
  the step declares one, its normalized form.
- With `wait`, a wait interruption or persistent poll failure is reported as
  `waitError` text alongside `completed=false`.

## Errors

Failed tool calls return an MCP tool result with `isError=true` and structured
output holding the error object:

```json
{
  "code": "invalid_tool_input",
  "message": "The dagRunId field is required.",
  "action": "retry",
  "targetType": "run",
  "dagName": "nightly-report",
  "field": "dagRunId"
}
```

`code` and `message` are required. Clients must branch on `code`, not parse
`message`. `action`, `targetType`, `dagName`, `dagRunId`, `field`, `reason`,
and `details` are present when they apply, with `field` naming the single
input field that caused an input failure, and `reason` the stable reason
the REST API gives the failure, such as `no_coordinator` for `add_worker`.

Common conditions map to codes as follows:

| Condition | Code |
| --- | --- |
| Authentication is required and the request is not authenticated. | `unauthenticated` |
| The accepted credential is not authorized for the requested execution. | `unauthorized` |
| Tool input is malformed, misses a required field, or uses unknown values. | `invalid_tool_input` |
| The named DAG, DAG-run, or runtime profile does not exist. | `resource_not_found` |
| A singleton run is already running or queued, a DAG with a `restart_policy` has an active run, the step to decide is not waiting, `attemptId` names another attempt, or the action otherwise conflicts with current run state. | `conflict` |
| The action target exists but cannot currently be acted on. | `resource_unavailable` |
| The server fails unexpectedly while handling the action. | `internal_error` |

## Examples

Start a stored DAG and wait up to 30 seconds for its result:

```json
{
  "action": "start",
  "name": "nightly-report",
  "params": {"TARGET": "orders"},
  "wait": true,
  "waitTimeoutSeconds": 30
}
```

Retry one step and its downstream steps:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "stepName": "load",
  "includeDownstream": true
}
```

Retry a run based on a read of attempt `att-2`:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "attemptId": "att-2"
}
```

When the run has moved to attempt `att-3` since that read, the call fails:

```json
{
  "code": "conflict",
  "message": "DAG-run nightly-report:20260701T010000Z is at attempt att-3, not att-2; read the run again before retrying",
  "action": "retry",
  "targetType": "run",
  "dagName": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "reason": "attempt_superseded",
  "details": {"attemptId": "att-3"}
}
```

Stop a run:

```json
{
  "action": "stop",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z"
}
```

Approve a waiting approval gate based on a read of attempt `att-2`, and wait
for the run to continue:

```json
{
  "action": "approve",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "stepName": "publish_gate",
  "inputs": {"ticket": "CHG-42"},
  "attemptId": "att-2",
  "wait": true
}
```
