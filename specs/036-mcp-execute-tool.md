# Spec: MCP Execute Tool

Status: Implemented.

## Scope

This spec defines the `dagu_execute` MCP tool-call contract: input fields,
action contracts, step decisions, chat steps, step holds, step status, wait
behavior, successful output, resource links, and tool-level errors.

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
[114: Agent Conversations](114-agent-conversations.md) defines chat steps.
[117: Sandbox](117-sandbox.md) defines named sandboxes.

## Goal

`dagu_execute` gives MCP clients one way to start, enqueue, retry, and stop
DAG-runs, to decide steps that wait for a person, to talk with a waiting chat
step, to hold a step or set its status, and optionally to wait for an identified run's result inside the same
tool call.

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
| `action` | string | Required. One of `start`, `enqueue`, `retry`, `stop`, `approve`, `reject`, `push_back`, `send_message`, `end_chat`, `hold`, `release`, `set_status`, `backfill`, `backfill_resume`, `backfill_cancel`, `add_worker`, `upgrade`, `stop_sandbox`, `delete_sandbox`. | Execution action. |
| `targetType` | string | Optional. One of `dag`, `inline_spec`, `run`. | Target type. Defaults to `run` for `retry`, `stop`, and the step actions `approve`, `reject`, `push_back`, `send_message`, `end_chat`, `hold`, `release`, and `set_status`, `inline_spec` when `spec` is present, otherwise `dag`. |
| `name` | string | Required, except for `add_worker` and `upgrade`, which refuse it. | DAG name, including the identity used for inline runs. For `stop_sandbox` and `delete_sandbox`, the name of the sandbox. |
| `spec` | string | Required for `targetType=inline_spec`; otherwise forbidden. | Inline DAG YAML document for `start` and `enqueue`. |
| `dagRunId` | string | Required for `retry`, `stop`, and the step actions; optional override for `start` and `enqueue`. | DAG-run identifier. |
| `params` | string or object | Optional for `start` and `enqueue`. | Runtime parameters. An object is canonicalized to its compact JSON encoding. |
| `queue` | string | Optional for `enqueue`. | Queue override. |
| `singleton` | boolean | Optional for `start` and `enqueue`. | Reject duplicate running or queued DAG-runs. |
| `noReuse` | boolean | Optional for `start` and `enqueue`. | Execute eligible build steps without reusing prior materializations. |
| `profile` | string | Optional for `start` and `enqueue`. | Runtime profile for this run only. When absent, a stored DAG keeps its default profile resolution and an inline spec runs without a profile. |
| `labels` | array of strings | Optional for `start`, `enqueue`, and `add_worker`. | For `start` and `enqueue`, additional labels, each `key=value` or key-only. For `add_worker`, worker labels for the commands, each `key` or `key=value` that a worker accepts ([Spec 108](108-peer-transport.md) §Add Worker). |
| `scheduleTime` | string | Optional for `start` and `enqueue` with `targetType=dag`. | Schedule slot the run is for: `latest`, a date, a time without an offset in the schedule's zone, or an RFC 3339 time with an offset. A slot later than now fails. A time that is not a fire time adds a warning. |
| `stepName` | string | Optional for `retry`; required for the step actions. | Step to retry or to act on. |
| `includeDownstream` | boolean | Optional for `retry`. Requires `stepName`. | Retry the selected step and every reachable descendant in the run that owns the step. |
| `subDAGRunId` | string | Optional for `retry` and the step actions. Requires `stepName`. | Child DAG run of `dagRunId` that owns the step. For retry, it may be nested at any depth. |
| `inputs` | object | Optional for `approve` and `push_back`. | Values for the waiting step. |
| `reason` | string | Optional for `reject`. | Reason recorded with the rejection. |
| `status` | string | Required for `set_status`; otherwise forbidden. One of `succeeded`, `partially_succeeded`, `skipped`, `failed`. | The status to give the step. |
| `outputs` | object | Optional for `set_status` with `status=succeeded`; otherwise forbidden. | The values that the step would have published, by output name, each a string. |
| `message` | string | Required for `send_message`; otherwise forbidden. | The message to a waiting chat step, or the answer to its question. |
| `attemptId` | string | Optional for `approve`, `reject`, `push_back`, `send_message`, and `end_chat`. | Attempt the action is based on. |
| `expectedIteration` | integer | Optional for `approve`, `reject`, and `push_back`. | The `iteration` of the step, in the Spec 021 run detail, that the decision is about. |
| `failureId` | string | Optional for `retry`, and for `set_status` of a run that is not running; required for `set_status` of a running run. Requires `stepName`. | The failure to retry or to replace: the `failureId` of the step in the Spec 021 run detail. |
| `bypassPreconditions` | boolean | Optional for `retry`. Requires `stepName`. | Skip the preconditions of the steps that the retry resets. |
| `backfillId` | string | Required for `backfill_resume` and `backfill_cancel`. | Backfill identifier. |
| `from`, `to`, `by`, `slots`, `rerun` | string, string, string, array of strings, string | Optional for `backfill`. | The slots to backfill, as for `dagu backfill start` ([Spec 086](086-backfill.md)). |
| `maxConcurrency`, `onFailure` | integer, string | Optional for `backfill` and `backfill_resume`. | Runs of the backfill at once, and `stop` or `continue` after a slot fails. |
| `dryRun` | boolean | Optional for step `retry`, `backfill`, and `backfill_resume`. | Return the plan only. |
| `revision` | string | Optional for `backfill` and `backfill_resume`. | Refuse a plan that changed since this revision. |
| `stopRunning` | boolean | Optional for `backfill_cancel`. | Also stop the backfill's running and waiting runs. |
| `address`, `reusable`, `expiresIn` | string, boolean, string | Optional for `add_worker`. | The invite to create, as [Spec 108](108-peer-transport.md) §MCP Action states. |
| `host` | string | Optional for `stop_sandbox` and `delete_sandbox`. | The worker host that has the sandbox: its `id` in `dagu_read` `target=sandboxes` ([Spec 021](021-mcp-read-tool.md)). The host of the server when absent. |
| `wait` | boolean | Optional. | Wait for the identified run to reach a terminal state. |
| `waitTimeoutSeconds` | integer | Optional. Requires `wait`. From `1` through `300`; defaults to `60`. | Maximum wait duration. |

Rules:

- Unknown fields, non-null values of the wrong type, unknown `action` values,
  and unknown `targetType` values fail with `invalid_tool_input`.
- `null` field values are treated as absent.
- String values other than `spec` and `message` are trimmed of leading and
  trailing whitespace; a string that is empty after trimming is treated as
  absent.
- `targetType=run` is valid only for `retry`, `stop`, and the step actions, and
  those actions require it.
- `params`, `singleton`, `noReuse`, `profile`, and `scheduleTime` are
  valid only for `start` and `enqueue`; `labels` is valid only for `start`,
  `enqueue`, and `add_worker`; `scheduleTime` is valid only with
  `targetType=dag`; `queue` is valid only for `enqueue`; `includeDownstream` is
  valid only for `retry`, and so is `bypassPreconditions`; `failureId` is valid
  only for `retry` and `set_status`; `status` and `outputs` are valid only for
  `set_status`; `stepName` and `subDAGRunId` are valid only for `retry` and the
  step actions; `attemptId` is valid only for `approve`, `reject`, `push_back`,
  `send_message`, and `end_chat`; `expectedIteration` is valid only for `approve`,
  `reject`, and `push_back`; `message` is valid only for `send_message`;
  `inputs` is valid only for `approve` and `push_back`; and `reason` is valid only for `reject`.
- The backfill actions take only `action`, `name`, and their own fields above;
  `backfill` also takes `params` and `profile`. Any other field fails with
  `invalid_tool_input`, and a backfill field fails with `invalid_tool_input`
  for any other action, except `dryRun` for step `retry`.
- `add_worker` takes only `action`, `address`, `reusable`, `expiresIn`, and
  `labels`. Any other field fails with `invalid_tool_input`, and `address`,
  `reusable`, or `expiresIn` fails with `invalid_tool_input` for any other
  action.
- `upgrade` takes only `action`. Any other field fails with
  `invalid_tool_input`.
- `stop_sandbox` and `delete_sandbox` take only `action`, `name`, and `host`.
  Any other field fails with `invalid_tool_input`, and `host` fails with
  `invalid_tool_input` for any other action.
- `inputs` that is not a JSON object fails with `invalid_tool_input`.
- Supplying a field for an action that does not support it fails with
  `invalid_tool_input`, even when a boolean is `false` or an array is empty.

### Action contracts

| Action | Effect |
| --- | --- |
| `start` | Runs a stored DAG (`targetType=dag`) or an inline spec (`targetType=inline_spec`). |
| `enqueue` | Enqueues a stored DAG or inline spec for queue-based execution. |
| `retry` | Retries an existing DAG-run or one step in it or a child run. With `dryRun=true`, returns the step retry plan. |
| `stop` | Requests termination of an existing DAG-run. |
| `approve` | Approves a waiting approval gate, or completes a waiting human task. |
| `reject` | Rejects a waiting approval gate. |
| `push_back` | Pushes a waiting approval gate or human task back for re-execution. |
| `send_message` | Sends a message to a waiting chat step, whose next turn answers it. |
| `end_chat` | Ends the chat of a waiting chat step. |
| `hold` | Keeps a step that has not started from starting, as §Step holds states. |
| `release` | Lets a held step start, as §Step holds states. |
| `set_status` | Gives a step a status by hand, as §Step status states. |
| `backfill` | Plans a backfill of the DAG named by `name` and, unless `dryRun`, submits it. |
| `backfill_resume` | Runs again the slots of a backfill that have neither succeeded nor been skipped. |
| `backfill_cancel` | Cancels an open backfill. |
| `add_worker` | Returns join readiness and, with `address`, creates a worker invite, as [Spec 108](108-peer-transport.md) §MCP Action states. Admin only, for local MCP callers; a call Dagu Cloud carries over the relay is refused with `unauthorized`. |
| `upgrade` | Starts upgrading Dagu to the latest stable release, as §Upgrade states. Admin only, for local MCP callers; a call Dagu Cloud carries over the relay is refused with `unauthorized`. |
| `stop_sandbox` | Stops a named sandbox and keeps its files, as §Sandboxes states. |
| `delete_sandbox` | Deletes a named sandbox and its files, as §Sandboxes states. Admin only, for local MCP callers; a call Dagu Cloud carries over the relay is refused with `unauthorized`. |

### Step retries

- For a child step, pass the root DAG's `name` and `dagRunId` and the owning
  child's `subDAGRunId`. The retry re-enters the ancestor invocation steps
  along that path and reuses the other child runs at each parallel invocation.
  `includeDownstream=true` resets descendants in the run that owns `stepName`.
- Both a preview and a retry require execution permission on the root and
  every child along the selected path, and a regular step recorded in the
  run and its definition. An unknown step or a lifecycle
  handler target fails with `resource_not_found` before dispatch. A persisted
  child with a missing ancestor, invalid ancestry, or repeating invocation
  fails with `conflict`.
- `dryRun=true` requires `stepName` and excludes `wait=true`. It computes the
  selection from the persisted run using the step retry planner, without
  dispatching work or creating or updating run attempts. The service-run
  check treats a run recorded as running as active and leaves stale records
  untouched.
- Before returning a child plan, Dagu verifies its definition against the
  reported attempt. Changed or unverifiable definitions fail with `conflict`.
  This includes external child definitions resolved on a distributed worker
  or through recursive DAG discovery.
  Preconditions, execution outcomes, and later changes to definitions or run
  state can affect a subsequent retry.
  Lifecycle handlers follow the outcome of the retry.
  A build DAG's downstream preview requires runtime path resolution and is
  refused with `invalid_tool_input` when `includeDownstream=true`.
- A step retry without `includeDownstream` leaves the later steps as they are.
  When any of them is `aborted`, the run does not succeed, as
  [Spec 013](013-step-run.md) §Failed Steps And Run Status states.

- With `failureId`, a step whose current failure is another one fails with
  `conflict` and nothing is retried, so a repeated call runs the step once.

### Step retries in a running run

`retry` with `stepName` also works while the root run is running. The step runs
again in the attempt that is running, then the steps that its failure blocked.
Other steps are not touched.

- The step can be in the root run or in a child run of any depth, also in one that
  has ended, and also when a worker runs it. When the worker or a coordinator is of
  an older version, the retry can be refused.
- The step must have failed, and no later step may have used its result. A step
  that `continue_on` lets the run go past has been used once a step after it
  starts.
- In a run that is running, a human task, a build step, a step of an agent DAG,
  and a lifecycle handler cannot be retried this way.
- When the child run that holds the step has ended, it gets a new attempt, and
  so does each ended child run above it. The step that called it, a parallel or
  a single call, runs again only for that child and keeps the results of its
  other children. When that step still runs, the child runs again within its
  concurrency limit. In each of these runs, no later step may have used the
  result, and the steps that the failure blocked follow.
- Before the run accepts the retry, it checks the preconditions of the step that
  called the child again, unless `bypassPreconditions=true`. When they are not
  met, the retry is refused with the name of that step. It is also refused when a
  calling step inside an ended child run has preconditions, since only that child
  run could check them. A bypass counts for its own retry only.
- In a child run that has ended, an agent step, a human task, a step with nodes,
  or a step of an agent DAG cannot be retried this way. Nor can any step of a
  child run whose calling step repeats, has nodes, or is in an agent DAG. They
  can be retried once the root run ends.
- `bypassPreconditions` applies to the step, and with `includeDownstream=true`
  also to the steps that its failure blocked. `includeDownstream` has no other
  effect on a running run.
- A retry waits for a free slot under `max_active_steps`.
- A refused retry changes nothing and fails with `conflict`. `message` is one
  sentence that tells why, with the name of the later step that used the result.
  It is the `retryRefusal` of the step in the Spec 021 run detail, except for
  preconditions, which are checked only for a retry.
- A run that is stopping refuses a retry, and a stop drops one that waits for a
  slot. A run that waits for a person refuses it too.
- When the run ends before it answers, the call retries the run that ended.
- Success means that the run accepted the retry, not that the step ran or
  succeeded. When the run does not answer in time, the call fails with
  `resource_unavailable`; read the run before trying again.
- `dryRun=true` fails with `conflict` while the run is running.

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
- When `expectedIteration` is given and the step is at another push-back
  iteration, the call fails with `conflict` and changes nothing. A push-back in
  a running run keeps the attempt, so `attemptId` alone does not refuse a
  decision about the result before it.
- A step that is not waiting fails with `conflict`, changes nothing, and the
  message names the step's current status.
- A decision requires the same authorization as the equivalent REST operation;
  a caller without it fails with `unauthorized` and changes nothing.
- A decision about a step of a running run is applied by that run, which goes
  on. A decision that leaves a waiting run ready to continue resumes it exactly
  as the equivalent REST operation does.
- A decision that the run cannot take now, as when it is queued, fails and
  changes nothing.

Approval gates:

| Action | Effect |
| --- | --- |
| `approve` | The step succeeds. `inputs` supplies approval input values, each a string. |
| `reject` | The step and the run are rejected, recording `reason` when given. In a running run, steps that do not depend on it finish first. |
| `push_back` | The step is pushed back for re-execution with `inputs` as feedback values, each a string. |

- A non-string `inputs` value fails with `invalid_tool_input` and changes
  nothing.
- An `approve` that omits a name the gate lists as required fails with
  `invalid_tool_input` and changes nothing.
- The gate of a step that waits for child DAG runs it called opens once each
  of them has succeeded. Until then, each action fails with
  `invalid_tool_input`, names a child DAG run that is neither `succeeded` nor
  `partially_succeeded`, and changes nothing.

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

### Chat steps

`send_message` and `end_chat` act on one step that the Spec 021 run detail
model reports with `chat`: a chat or `ask_user` step
([Spec 114](114-agent-conversations.md)) that waits for a person.

| Action | Effect |
| --- | --- |
| `send_message` | Stores `message`, which the step's next turn answers. A waiting run resumes for it; a running run runs the turn beside its other steps. It also opens again a chat that has ended while its approval gate waits. |
| `end_chat` | Ends a chat that waits for a message or an answer. The step succeeds with the outputs of its last turn, or waits for its approval when it has a gate. |

Rules:

- `name`, `dagRunId`, `subDAGRunId`, `stepName`, and `attemptId` select and
  check the run and the step as for a step decision. `attemptId` is that of
  the run that has the step.
- Each action is the `POST` endpoint of Spec 114 for the step: it needs the
  same authorization, writes the same audit entry, and resumes the run the
  same way. A step that does not take the action fails with `conflict`, and a
  step that is not a chat step or a `message` that is empty or longer than
  65,536 bytes with `invalid_tool_input`; nothing changes.
- `message` reaches the agent as written.
- An `approve`, `reject`, or `push_back` of a step whose chat waits fails with
  `invalid_tool_input` and changes nothing.
- A call that Dagu Cloud carries over the relay needs what a step decision
  needs there: the server allows remote approvals, and the call has
  `attemptId`.

### Step holds

`hold` and `release` are the `PUT .../steps/{stepName}/hold` endpoint of the REST
API ([RFC 046](../rfcs/046-run-control.md)): they need the same authorization and
write the same audit entry.

- A held step does not start, and the steps after it wait. Other steps go on.
  Once the run reaches the step, its status is `on_hold`. When nothing else is
  left to do, the run waits, and `release` resumes it.
- The step can be in a run that is running or waiting, and with `subDAGRunId` in
  such a child run.
- Repeating an action changes nothing and succeeds.
- A step that has started, and a run that cannot take the action now, fail with
  `conflict`, and nothing changes. When a running run does not answer in time, the
  call fails with `resource_unavailable`; read the run before trying again.
- A `release` that Dagu Cloud carries over the relay fails with `unauthorized`
  unless the server allows remote approvals, since it starts work that a person
  held back.

### Step status

`set_status` is the `PATCH .../steps/{stepName}/status` endpoint of
[Spec 013](013-step-run.md): it needs the same authorization, writes the same
audit entry, and changes a step under the same rules.

- In a running run, only a failed step takes a status, `succeeded`,
  `partially_succeeded`, or `skipped`, with its current `failureId`. The steps that
  its failure blocked then go on in the same attempt. Otherwise the call fails with
  `conflict`, and nothing changes.
- In a run that has ended, the later steps do not start by themselves. When the
  run is left `failed` or `aborted`, the result text says to retry it.
- With `status=succeeded`, every output of the step that a step, a lifecycle
  handler, or the `outputs` of the workflow reads needs a value: one that the step
  has stored, or one in `outputs`, which can be empty. Otherwise the call fails
  with `invalid_tool_input` on `outputs`, nothing changes, and `details.outputs`
  is an array of the outputs without a value. Each has `name`, `readBy`, an array
  of step and handler names, `workflowOutput`, true when the workflow's `outputs`
  include it, and `json`, true when the value must be JSON text.
- A value of `outputs` that is not a string, a name that the step cannot publish,
  a human task, and a run that is queued or waiting fail with
  `invalid_tool_input`, and nothing changes.
- A `set_status` that Dagu Cloud carries over the relay fails with `unauthorized`
  unless the server allows remote approvals.

### Sandboxes

- `stop_sandbox` and `delete_sandbox` do what stop and delete of the REST API
  do, with the same rights ([Spec 117](117-sandbox.md) §UI and REST API), and
  each that Dagu agreed to is in the audit log as there. `ended` is false
  when Dagu did not see the sandbox end within 10 seconds, or the answer of
  the worker that it ended was lost. The stop or the deletion goes on, or
  ended unseen, as [Spec 117](117-sandbox.md) §Life of a Sandbox says:
  `dagu_read` `target=sandboxes` shows the sandbox of a stop as stopping
  until it stopped, and then `unsaved` if its save failed, and a deleted
  sandbox is no longer listed once Dagu removed its record.
- A sandbox that a step or a shell uses fails with `conflict`, and nothing
  changes.
- On the host of a worker, a call that the worker did not take, or whose
  answer whether Dagu agreed was lost, fails with `resource_unavailable`, and
  `message` says which. The outcome of such a lost answer is unknown.

### Upgrade

- `upgrade` starts the upgrade that the web UI's **Update now** starts. It
  is offered only for a binary install that the installer's service runs
  and starts again after it exits, whose binary Dagu can write, with
  `allow_web_upgrade` on. Otherwise it fails with `conflict`, and
  `message` says why and how to update the install instead, as
  `unavailableReason` of `dagu_read` `target=upgrade` does
  ([Spec 021](021-mcp-read-tool.md)). An upgrade in progress also fails
  with `conflict`.
- It returns once the upgrade starts. Dagu then downloads the release,
  verifies its checksum, replaces its binary, and exits so that its
  service starts the new binary. The exit ends the MCP session. Runs in
  progress keep running, unless the service ends them on restart, which
  `restartStopsRuns` reports beforehand and the result text then says.
- The restart can come before a read shows `state` `restarting`. Once
  Dagu answers again, `currentVersion` is the new version.
- A failed upgrade makes `dagu_read` `target=upgrade` report `state`
  `failed` with `error`. The previous binary stays in place, unless
  `error` says that restoring it failed, which needs repair on the host.
- Each call is in the audit log, and a started upgrade also records
  `self_upgrade`.

### Wait behavior

Rules:

- Wait applies after the requested action succeeds and only when a run is
  identified by `name` and a DAG-run ID.
- The call returns when the run reaches a terminal state, stops at a waiting
  checkpoint, or the timeout elapses, whichever comes first. After
  `send_message`, it also returns when the turn that answers the message has
  ended, since the run may go on with other steps for long. The output then
  has `completed=false`, and `run` as at a waiting checkpoint.
- A waiting checkpoint is a run whose attempt has finished with at least one
  step waiting on manual action. A run that reports the waiting status with no such step resumes on
  its own, and the wait continues.
- A run stopped at a waiting checkpoint makes no further progress without an
  operator; the output reports `completed=false`.
- For `send_message` and `end_chat` with `subDAGRunId`, the wait applies to that
  sub-DAG run, since the root run waits on through the turns of its chat.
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
  defines, and `upgrade`, whose output has `action`, `references`, and
  `upgrade`, the upgrade state that `dagu_read` `target=upgrade` returns,
  as it is when the call returns: usually `state` `downloading`, or
  `failed` when the upgrade already failed. The output of `stop_sandbox` and
  `delete_sandbox` has `action`, `name`, `ended`, `references`, and `host`
  when the input has it.
- When a run is identified, output has `runUri` and `logsUri` with canonical
  `dagu://runs/...` URIs.
- Without `wait`, execution output for an identified run has `subscribe`
  guidance text.
- Targeted retry output includes `stepName` and `subDAGRunId` when given.
  A preview also includes `dryRun: true` and a `retryPlan` array ordered from
  the root run to the target run. Each entry has `dagName`, `dagRunId`,
  `attemptId`, `rerunSteps` (reset for execution), `preservedSteps` (carried
  forward), `pendingSteps` (still unstarted and eligible when dependencies
  allow), and `reusedSubDAGRunIds` (siblings reused at this level's targeted
  parallel invocation).
- `start` and `enqueue` output has `warnings`, an array of strings, when the
  request drew any, such as a `scheduleTime` that is not a fire time.
- The output of a step action also has `stepName`, and `subDAGRunId`
  when given.
- Without `wait`, that output has the `status` and `statusLabel` of the run
  that `name` and `dagRunId` identify, observed after the action when that run
  could be read.
- When that run [waits for a worker](114-agent-conversations.md#chat-steps-on-workers),
  the output has `workerWait`, its `WorkerReady` condition with `reason`,
  `message`, `checkedAt`, and the labels of the worker as `workerSelector`, and
  the text of the result names them. With `wait`, the call goes on waiting for
  the run. Such a run is at a waiting checkpoint only when a step of it waits
  for a person. A step that calls a sub-DAG run does not count for that, as it
  may wait for the worker too.
- When only the sub-DAG run that `subDAGRunId` identifies waits for a worker,
  as one that resumes alone does, `workerWait` and the text tell its wait. The
  call still follows the run, and ends at its waiting checkpoint.
- For `send_message` and `end_chat` with `subDAGRunId`, `subRunUri` is the
  canonical URI of the sub-DAG run, `status`, `statusLabel`, and `workerWait`
  are those of that run, and the guidance in `subscribe` and after a wait that
  did not reach its result names `subRunUri`.
- With `wait`, output has `completed` boolean plus the last observed `status`
  and `statusLabel` when at least one poll succeeded.
- With `wait`, a completed run's output has `run` holding the Spec 021 run
  detail model, including per-step statuses and errors, and the run's outputs
  under the same `outputs`, `outputsOmitted`, and `outputsError` rules.
- With `wait`, a run stopped at a waiting checkpoint has `run` holding the same
  model, including each waiting step's human-task or approval prompt, the
  normalized form when the step declares one, and the `chat` of a waiting chat
  step.
- With `wait`, the step that `send_message` acted on has `chat` in `run` also
  when it no longer waits, as when the agent of an `ask_user` step asks
  nothing more. `chat` then has the messages of [Spec
  021](021-mcp-read-tool.md) §Waiting chat steps, with the reply of the turn,
  and no `waitingFor`.
- With `wait`, a wait interruption or persistent poll failure is reported as
  `waitError` text alongside `completed=false`.

## Namespaces

While `experimental_namespaces` is on ([Spec 102](102-namespaces.md)):

- Every action except `add_worker` and `upgrade` takes the optional string field
  `namespace`, a namespace name matched without regard to case, defaulting to
  `default`. A run that an action starts, queues, retries, or resumes
  belongs to that namespace, and the caller's role in it decides access. A
  namespace the caller cannot see fails with `resource_not_found`, as one
  that does not exist. For `stop_sandbox` and `delete_sandbox`, `namespace`
  also takes the `deletedNamespaceId` or `hostNamespaceId` of a sandbox. `add_worker` or `upgrade` with `namespace` fails with
  `invalid_tool_input`.
- `library: true` starts a library DAG in the namespace (`start` with
  `targetType` `dag`), or retries or stops a run of one there, as the API's
  `library` parameter does: the run runs on this server, a namespace DAG of
  the same name refuses the start with `conflict`, and the refusals of the
  API apply. `library` with any other action or target type fails with
  `invalid_tool_input`; with `enqueue`, the message says that library runs
  are not queued. Backfill actions take `namespace` and refuse `library`.
- A start, enqueue, or backfill of a DAG the namespace lacks fails with
  `resource_not_found`, and the message names the namespaces the caller can
  see that have a DAG of that name.
- `runUri`, `logsUri`, `subscribe`, and the resource links carry
  `?namespace=<name>`, and `library=true` for a library run, when the action
  names them, so a read or subscription of the URI reaches the same run.
  A library start reports the run under the name its file gives the DAG,
  in `dagName` and the URIs, since the run keeps that name.

While `experimental_namespaces` is off, `namespace` and `library` are unknown
fields.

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
| The named DAG, DAG-run, runtime profile, or sandbox does not exist. | `resource_not_found` |
| A singleton run is already running or queued, a DAG with a `restart_policy` has an active run, the step to decide is not waiting, the chat of the step to talk with does not wait, `attemptId` names another attempt, the install cannot upgrade itself or is upgrading, the sandbox is in use, or the action otherwise conflicts with current run state. | `conflict` |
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

Preview a step retry in one nested child run, including its downstream steps:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "subDAGRunId": "orders-child-run",
  "stepName": "load",
  "includeDownstream": true,
  "dryRun": true
}
```

Omit `dryRun` to submit the same targeted retry.

Retry a failed command while other steps of the run are still running:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "stepName": "load",
  "failureId": "eb8606.1"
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

Answer the question of a waiting `ask_user` step, and wait for the next turn:

```json
{
  "action": "send_message",
  "name": "fix-issue",
  "dagRunId": "20260701T010000Z",
  "stepName": "fix",
  "message": "Use Postgres.",
  "attemptId": "att-2",
  "wait": true
}
```
