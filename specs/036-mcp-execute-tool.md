# Spec 036: MCP Execute Tool

`dagu_execute` is the MCP tool with which an AI client acts on Dagu. It starts, stops and retries runs, answers
steps that wait for a person, holds steps, and sets their status. It also does a few actions on the server
itself, such as an upgrade.

## Scope

This spec defines, for each action of the tool:

- what the action does, and who can use it
- its parameters
- its result
- its errors

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint, sign-in, and `dagu://` URIs | [Spec 020](020-mcp-server.md) |
| `dagu_read`, which reads DAGs, runs and the state of the server | [Spec 021](021-mcp-read-tool.md) |
| `dagu_change`, which changes DAGs, Wiki pages and skills | [Spec 022](022-mcp-change-tool.md) |
| `dagu_watch`, which waits until a run or a DAG changes | [Spec 113](113-mcp-watch-tool.md) |
| `dagu_sync`, which publishes and pulls changes with Git | [Spec 115](115-mcp-sync-tool.md) |

## Goal

An AI client needs one simple way to act on runs. Each call of `dagu_execute` does exactly one action, which
the parameter `action` names. The tool never creates, changes, renames or deletes a DAG or a Wiki page.

This call starts the DAG `nightly-report` and waits up to 30 seconds for its result:

```json
{
  "action": "start",
  "name": "nightly-report",
  "params": {"TARGET": "orders"},
  "wait": true,
  "waitTimeoutSeconds": 30
}
```

The result tells the client which run it started and how the run ended. It also has the fields `run`, with the
details of each step, and `references`:

```json
{
  "action": "start",
  "targetType": "dag",
  "dagName": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "runUri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B",
  "logsUri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B/logs",
  "completed": true,
  "status": 4,
  "statusLabel": "succeeded"
}
```

## Terms

- **MCP**: the Model Context Protocol, through which an AI client, such as Claude Code, calls the tools of a
  server.
- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG. The DAG name and the run ID identify it.
- **Child run**: a run that a step of another run starts. That step is its **calling step**.
- **Root run**: the run at the top, which no step started.
- **Attempt**: one pass through a run. A retry of the run starts a new attempt, and so does a run that goes on
  after it waited.
- **Approval gate**: the step key `approval`. After the work of the step, a person approves the result,
  rejects it, or pushes it back with feedback.
- **Human task**: a step that asks a person for input ([Spec 031](031-human-task.md)).
- **Chat step**: a step in which a person talks with an AI agent ([Spec
  114](114-agent-conversations.md#chat-steps)).
- **Run details**: what `dagu_read` returns for a run with `target: run` ([Spec
  021](021-mcp-read-tool.md#run-one-run)).
- **Worker**: a Dagu process that runs steps on another host.

## Actions

| Action | What it does |
| --- | --- |
| `start` | Runs a DAG. |
| `enqueue` | Puts a run of a DAG in a queue. |
| `retry` | Retries a run, or one step of it. |
| `stop` | Asks a run to end. |
| `approve` | Approves the result of a step, or completes a human task. |
| `reject` | Rejects the result of a step. |
| `push_back` | Sends a step or a human task back, with feedback, to be done again. |
| `send_message` | Sends a message to a chat step. |
| `end_chat` | Ends the chat of a chat step. |
| `hold` | Keeps a step from starting. |
| `release` | Lets a held step start. |
| `set_status` | Gives a step a status by hand. |
| `backfill` | Runs a DAG for past times of its schedule. |
| `backfill_resume` | Runs the unfinished part of a backfill again. |
| `backfill_cancel` | Cancels a backfill. |
| `add_worker` | Prepares an invite with which a worker can join. |
| `upgrade` | Upgrades Dagu to the latest stable release. |
| `stop_sandbox` | Stops a named sandbox and keeps its files. |
| `delete_sandbox` | Deletes a named sandbox and its files. |
| `setup_identity` | Returns what makes a cloud or another service trust the identity of a DAG. |
| `test_identity` | Tests whether the cloud or the service trusts it. |

An action needs the same rights as in the REST API: the role `admin` for `add_worker`, `upgrade` and
`delete_sandbox`, the [rights for identities](116-workload-identity.md#permissions) for `setup_identity` and
`test_identity`, and the right to run DAGs for every other action. A `start` or an `enqueue` with `spec` also
needs the right to change DAGs, since it runs YAML that nobody has stored. Without these rights, the call
fails with `unauthorized` and changes nothing.

## Parameters

### Parameters by action

| Action | Required | Optional |
| --- | --- | --- |
| `start` | `name` | `spec`, `dagRunId`, `params`, `profile`, `labels`, `targetNodes`, `scheduleTime`, `singleton`, `noReuse` |
| `enqueue` | `name` | The same as for `start`, and `queue` |
| `retry` | `name`, `dagRunId` | `stepName`, `subDAGRunId`, `includeDownstream`, `failureId`, `bypassPreconditions`, `dryRun` |
| `stop` | `name`, `dagRunId` | |
| `approve`, `push_back` | `name`, `dagRunId`, `stepName` | `subDAGRunId`, `inputs`, `attemptId`, `expectedIteration` |
| `reject` | `name`, `dagRunId`, `stepName` | `subDAGRunId`, `reason`, `attemptId`, `expectedIteration` |
| `send_message` | `name`, `dagRunId`, `stepName`, `message` | `subDAGRunId`, `attemptId` |
| `end_chat` | `name`, `dagRunId`, `stepName` | `subDAGRunId`, `attemptId` |
| `hold`, `release` | `name`, `dagRunId`, `stepName` | `subDAGRunId` |
| `set_status` | `name`, `dagRunId`, `stepName`, `status` | `subDAGRunId`, `outputs`, `failureId` |
| `backfill` | `name` | `from`, `to`, `by`, `slots`, `rerun`, `params`, `profile`, `maxConcurrency`, `onFailure`, `dryRun`, `revision` |
| `backfill_resume` | `name`, `backfillId` | `maxConcurrency`, `onFailure`, `dryRun`, `revision` |
| `backfill_cancel` | `name`, `backfillId` | `stopRunning` |
| `add_worker` | | `address`, `reusable`, `expiresIn`, `labels` |
| `upgrade` | | |
| `stop_sandbox`, `delete_sandbox` | `name` | `host` |
| `setup_identity` | `name`, or `identity` for some connections | `identity`, `format` |
| `test_identity` | `name`, or `identity` for some connections | `identity` |

The actions from `start` to `set_status` act on one run. Each of them also takes:

- `wait` and `waitTimeoutSeconds`, as in [Waiting for the result](#waiting-for-the-result)
- `targetType`, as in [Target type](#target-type)

[Namespaces](#namespaces) adds the parameters `namespace` and `library`.

### Rules for all parameters

- A call fails with `invalid_tool_input` when a required parameter is missing, when a value has the wrong
  type, or when the action does not take a parameter. Leave out what the action does not take: even `false` or
  an empty list fails.
- `null` counts as not given.
- Dagu removes spaces around a string. For a parameter that the action takes, a string that is then empty counts
  as not given. Only `spec` and `message` are used exactly as written.

### Target type

`targetType` says what the action is about. A client can leave it out, because Dagu derives it:

| Value | Used for |
| --- | --- |
| `dag` | `start` and `enqueue` of a stored DAG |
| `inline_spec` | `start` and `enqueue` with `spec` |
| `run` | `retry`, `stop`, `approve`, `reject`, `push_back`, `send_message`, `end_chat`, `hold`, `release` and `set_status` |

A value that does not fit the action, or the presence of `spec`, fails with `invalid_tool_input`.

## Result of an action on a run

The actions from `start` to `set_status` return these fields. A later section adds the fields of a single
action.

| Field | When | Meaning |
| --- | --- | --- |
| `action`, `targetType` | Always | The action, and its target type |
| `dagName`, `dagRunId` | Always | The run. After `start` and `enqueue`, it is the new run. |
| `runUri`, `logsUri` | Always | The URIs of the run and of its log |
| `references` | Always | URIs of reference texts about Dagu that the client can read |
| `stepName`, `subDAGRunId` | When the call has them | The step, and the child run that has it |
| `subscribe` | Without `wait` and `dryRun` | A sentence that tells how to learn of the end of the run |
| `warnings` | After `start` and `enqueue`, when there are any | A list of texts |

The result also has a text that says what happened, and MCP resource links to the run and to its log.

## Starting a run

`start` runs a DAG, and `enqueue` puts the run in a queue. Both can run two things:

- a stored DAG, which `name` names
- an inline spec: the YAML text of a DAG in `spec`. The run is recorded under `name`.

| Parameter | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the DAG. An inline spec needs it too. |
| `spec` | string | The YAML text of an inline spec |
| `dagRunId` | string | The ID of the new run. Without it, Dagu makes one. |
| `params` | object or string | The parameters of the run. Dagu passes an object on as compact JSON. |
| `profile` | string | The [runtime profile](070-runtime-profiles.md) of this run. Without it, a stored DAG uses its default profile, and an inline spec uses none. |
| `labels` | list of strings | More labels for the run, each `key=value` or only a key |
| `targetNodes` | list of strings | The only nodes on which the run may work ([Spec 089](089-node-targeting.md#narrowing-a-run)) |
| `scheduleTime` | string | The time of the schedule that the run is for. See [Schedule time](#schedule-time). |
| `singleton` | boolean | `true` refuses the run with `conflict` when a run of the DAG is already running. `enqueue` also refuses it when a run is queued. |
| `noReuse` | boolean | `true` runs the steps of a [build workflow](033-build-workflows.md) again instead of reusing earlier results. |
| `queue` | string | Only for `enqueue`: the queue to use instead of the one of the DAG |

A DAG with a `restart_policy` has one run at a time. While it has an active run, `start`, `enqueue` and
`retry` fail with `conflict` ([Spec 080](080-restart-policy.md#runs-started-by-hand)).

### Schedule time

`scheduleTime` runs a stored DAG for one time of its schedule. The run gets the schedule time and the window
that a scheduled run for that time gets. An inline spec cannot have it. The value is one of these:

- `latest`
- a date
- a time without an offset, such as `2026-07-01T02:00`, which is read in the time zone of the schedule
- an RFC 3339 time with an offset

A time later than now fails. A time at which the schedule starts no run is accepted, and the result has a
warning.

## Stopping a run

`stop` asks a run to end:

```json
{
  "action": "stop",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B"
}
```

The run can still be ending when the call returns. With `wait: true`, the call waits until the run has ended,
but not longer than [the longest wait](#waiting-for-the-result). `completed` tells whether the run has ended.

A run that is queued or has ended cannot be stopped. The call fails with `invalid_tool_input`.

## Retrying a run

Without `stepName`, `retry` retries a run that has ended.

With `stepName`, it runs one step of the run again. This also works while the run is running, with the limits
of [Step retries in a running run](#step-retries-in-a-running-run).

A retry of a whole run that is running, and any retry of a run that is queued or waiting, fails with
`conflict`.

### Retrying one step

| Parameter | Type | Meaning |
| --- | --- | --- |
| `stepName` | string | The step. The other parameters of this table need it. |
| `subDAGRunId` | string | The ID of the child run that has the step, at any depth. `name` and `dagRunId` still name the root run. |
| `includeDownstream` | boolean | `true` also runs again each step that comes after it in the same run. |
| `failureId` | string | The failure to retry: the `failureId` of the step in the run details |
| `bypassPreconditions` | boolean | `true` skips the preconditions of the steps that the retry runs again. |
| `dryRun` | boolean | `true` only [shows what a retry would do](#preview-of-a-step-retry). |

**Later steps.** Without `includeDownstream`, the later steps stay as they are. When one of them is `aborted`,
the run does not succeed ([Spec 013](013-step-run.md#failed-steps-and-run-status)).

**A step in a child run.** The calling steps between the root run and the child run take part in the retry.
When such a step started several child runs in parallel, the others keep their results.

**Repeated calls.** With `failureId`, the call fails with `conflict` when that failure is no longer the latest
result of the step. A client that sends the same call twice therefore runs the step only once.

These cases fail before anything runs:

| Case | Code |
| --- | --- |
| The caller lacks the right to run the DAG of the root run, or of a child run on the way to the step. | `unauthorized` |
| The step does not exist, or is a lifecycle handler. | `resource_not_found` |
| The calling step of the child run repeats, or Dagu cannot trace the child run back to the root run. | `conflict` |

### Preview of a step retry

With `dryRun: true`, the call starts nothing and changes nothing. It needs `stepName`, and cannot have `wait:
true`. This call shows what a retry of a step in a child run would do:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "subDAGRunId": "orders-child-run",
  "stepName": "load",
  "includeDownstream": true,
  "dryRun": true
}
```

The result has `dryRun: true` and the list `retryPlan`. It has one entry for each run from the root run down
to the run of the step:

| Field | Meaning |
| --- | --- |
| `dagName`, `dagRunId`, `attemptId` | The run, and the attempt on which the plan is based |
| `rerunSteps` | Steps that run again |
| `preservedSteps` | Steps that keep their results |
| `pendingSteps` | Steps that have not started, and can run when the steps before them allow it |
| `reusedSubDAGRunIds` | Parallel child runs that keep their results |

The real retry can differ from the plan, for example because a precondition is not met or a DAG has changed
since. Handlers are not in the plan, since they depend on how the retry ends.

The preview fails in these cases:

| Case | Code |
| --- | --- |
| The run has not ended. | `conflict` |
| The DAG of a child run has changed since its attempt. | `conflict` |
| Dagu cannot check whether that DAG has changed. This is so for a separate DAG file that a worker reads, and for any separate DAG file while `dag_discovery.recursive` is on. | `conflict` |
| The step is in a build workflow, and `includeDownstream` is `true`. | `invalid_tool_input` |

### Step retries in a running run

A failed step can be retried while the rest of the run still works:

```json
{
  "action": "retry",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "stepName": "load",
  "failureId": "eb8606.1"
}
```

The step runs again in the same attempt, and then the steps that its failure blocked. Nothing else runs again,
unless `includeDownstream` adds steps in a child run that has ended, as below. It also makes
`bypassPreconditions` apply to the later steps of the run that has the step, but not to those of the runs above it.

This works for a step of the root run and of a child run at any depth, also on a worker.

**Conditions.** The step must have failed. In a run that is still running, no later step may have used its result,
or the result of the calling step that leads to it. When `continue_on` lets the run go past a failed step, the
result counts as used once a step after it starts.

**Child runs that have ended.** Such a child run gets a new attempt, and so does each ended child run above
it. The calling step keeps the results of its other child runs. The retry has two more conditions here:

- When a later step in one of these runs has used the result, the retry needs `includeDownstream: true`. In each
  of these runs, every step that comes after the retried one then runs again too, also one that succeeded.
- A calling step in a run that is still running must meet its preconditions again. A calling step in an ended
  child run must have none, because Dagu cannot check them there. `bypassPreconditions: true` lifts this
  condition for this one retry.

**Steps that must wait.** These steps cannot be retried until the root run has ended:

- a human task, a step of a build workflow, and a step of a DAG with `type: agent`
- in a child run that has ended, also an `agent.run` step and a step with `nodes`
- every step of an ended child run whose calling step repeats, has `nodes`, or is in a DAG with `type: agent`

**Start of the step.** The retry waits for a free slot under `max_active_steps`. A stop of the run cancels a
retry that still waits.

**Answer of the run.** The running run itself decides about the retry:

| Answer | What the client gets |
| --- | --- |
| The run accepts the retry. | A successful result. It does not mean that the step has run or succeeded. |
| The run refuses the retry, also because it is stopping, waits for a person, or has a worker or a coordinator of an older version. | `conflict`. Nothing changes, and `message` gives the reason in one sentence. |
| The run does not answer within a few seconds. | `resource_unavailable`. The run can still accept the retry, so read the run before you try again. |
| The run ends before it answers. | The call retries the ended run instead. |

A client can see a refusal before it calls: `retryRefusal` of the step in the run details has the same
sentence. It does not cover preconditions, since Dagu checks them only for a retry. When `retryNeedsDownstream`
is `true`, the refusal is only for a retry without `includeDownstream`.

## Deciding a waiting step

`approve`, `reject` and `push_back` decide a step that waits for a person: an approval gate or a human task.
The run details show such a step with `approval` or `humanTask`.

This call approves a step and waits for the run to go on:

```json
{
  "action": "approve",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "stepName": "publish",
  "inputs": {"ticket": "CHG-42"},
  "attemptId": "att-2",
  "wait": true
}
```

| Parameter | Type | Meaning |
| --- | --- | --- |
| `stepName` | string | The step to decide |
| `subDAGRunId` | string | The ID of the child run that has the step. `name` and `dagRunId` still name the root run. |
| `inputs` | object | Values for `approve` and `push_back` |
| `reason` | string | The reason for a rejection, which the run records |
| `attemptId` | string | The attempt that the client has read. See [Outdated decisions](#outdated-decisions). |
| `expectedIteration` | integer | The iteration that the client has read. See [Outdated decisions](#outdated-decisions). |

### Effect on an approval gate

| Action | Effect |
| --- | --- |
| `approve` | The step succeeds. `inputs` has the values that the gate asks for. |
| `reject` | The step and the run are rejected. In a running run, the steps that do not depend on the step finish first. |
| `push_back` | The step runs again, with `inputs` as feedback. |

Each value in `inputs` is a string. `approve` and `push_back` need every value that the gate lists as
required.

**A step that waits for child runs**, such as one with `dag.run`, shows as waiting also while one of its child
runs waits for a person. Its own gate opens only when every child run has succeeded or partially succeeded.
Before that, a decision fails, and `message` names a child run that is not done. Decide the waiting step of
that child run instead.

### Effect on a human task

| Action | Effect |
| --- | --- |
| `approve` | Completes the task, with `inputs` as its input |
| `push_back` | Sends the task back, with `inputs` as feedback |
| `reject` | Always fails, because a human task cannot be rejected |

`inputs` follows the rules of [typed JSON input](031-human-task.md#json-input). Without it, the
input is `{}`.

### What the run does next

A running run applies the decision itself and goes on. A run that waits resumes when the decision lets a step
run, as after the same decision in the web UI. [Spec 031](031-human-task.md#what-a-continued-run-does-again)
tells what a run does again when it resumes.

### Outdated decisions

A run can change between the read and the decision of a client. Two parameters protect against a decision
about an older result. When either is outdated, the call fails with `conflict` and changes nothing.

- `attemptId` is the attempt in the details of the run that has the step. The error gives the current one in
  `details.attemptId`.
- `expectedIteration` is the `iteration` in the `approval` or the `humanTask` of the step. It counts how often
  a push-back has run the step again.

Send both. In a running run, a push-back does not start a new attempt, so only `expectedIteration` shows that
the step has a new result.

### Errors of a decision

| Case | Code |
| --- | --- |
| The run, the child run or the step does not exist. | `resource_not_found` |
| The step does not wait. `message` names its status. | `conflict` |
| `reject` is used on a human task. `field` is `action`. | `invalid_tool_input` |
| `inputs` lacks a required value, has a value that is no string for an approval gate, or does not fit the form of a human task. | `invalid_tool_input` |
| The step waits for a message or an answer in its chat. | `invalid_tool_input` |
| The step has an approval gate, and one of its child runs has not succeeded yet. | `invalid_tool_input` |

These failures change nothing. A run that cannot take a decision at the moment, for example because it is
queued, also refuses it without a change.

In two other cases, the decision can have an effect although the call fails. Read the run before you try
again:

- **A running run does not answer within a few seconds.** It can still apply the decision. The code is
  `resource_unavailable` for an approval gate, and `conflict` for a human task.
- **Dagu has saved the decision, but could not resume the run.** The code is `resource_unavailable`, and
  `message` says so. For an approval gate in a child run, the call succeeds even then. Check the state of the
  root run in the result.

### Result of a decision

The result has `stepName`, and `subDAGRunId` when the call has it. Without `wait`, it also tells the state of
the root run after the decision:

| Field | Meaning |
| --- | --- |
| `status`, `statusLabel` | The number and the name of the status. They are missing when Dagu could not read the run. |
| `workerWait` | Only while the run waits for a worker. See below. |

A run that resumes can need a worker that is not up. It then [waits for the
worker](114-agent-conversations.md#waiting-for-a-worker). `workerWait` has `reason`, `message`, `checkedAt`
and, in `workerSelector`, the labels of the worker. The text of the result names them too. When only the child
run waits for a worker, `workerWait` is about the child run.

## Chat steps

`send_message` and `end_chat` act on a [chat step or an `ask_user` step](114-agent-conversations.md) that
waits for a person. The run details show such a step with `chat`.

| Action | Effect |
| --- | --- |
| `send_message` | Stores `message`, and the agent answers it in its next turn. A run that waits resumes. A running run does the turn beside its other steps. |
| `end_chat` | Ends the chat. The step succeeds with the outputs of its last turn. When it has an approval gate, it waits for the approval. |

`send_message` also opens an ended chat again while the approval gate of the step waits.

This call answers the question of an agent and waits for its reply:

```json
{
  "action": "send_message",
  "name": "fix-issue",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "stepName": "fix",
  "message": "Use Postgres.",
  "attemptId": "att-2",
  "wait": true
}
```

`stepName`, `subDAGRunId` and `attemptId` mean the same as for a [decision](#deciding-a-waiting-step).
`message` has at most 65,536 bytes, and the agent gets it exactly as written.

Each action does what its [API endpoint](114-agent-conversations.md#sending-a-message-and-ending-a-chat) does,
needs the same rights, and writes the same audit entry. These cases fail and change nothing:

| Case | Code |
| --- | --- |
| The step does not take the action now, for example because the agent still works. | `conflict` |
| `attemptId` is outdated. | `conflict` |
| The step is neither a chat step nor an `ask_user` step. | `invalid_tool_input` |
| `message` is empty or too long. | `invalid_tool_input` |

When a running run does not answer within a few seconds, the call fails with `resource_unavailable`. The run
can still take the action, so read the run before you try again.

### Chats in a child run

The root run waits as long as the chat in its child run goes on, so its status tells nothing about a single
turn. With `subDAGRunId`, the result is therefore about the child run:

- `subRunUri` is the URI of the child run.
- `status`, `statusLabel` and `workerWait` are those of the child run.
- `subscribe` tells how to follow the child run.
- `wait` waits for the child run.

After any other chat action, these fields are about the root run, as after a
[decision](#result-of-a-decision).

## Holding a step

`hold` keeps a step that has not started from starting, and `release` lets it start. The other steps go on.
[Spec 118](118-step-hold.md) defines which steps can be held, and what the run does meanwhile. `release` also starts a
step that waits for the conditions of its `wait_for`
([Spec 119](119-wait-for.md#starting-without-the-conditions)).

```json
{
  "action": "hold",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "stepName": "publish"
}
```

`stepName` and `subDAGRunId` mean the same as for a [decision](#deciding-a-waiting-step), and the result has the
[same fields](#result-of-a-decision). The run details show a held step with `hold`.

Each action does what its [API request](118-step-hold.md#api) does, needs the same rights, and writes the same
audit entry. A repeated call succeeds and changes nothing. These cases fail and change nothing:

| Case | Code |
| --- | --- |
| The run, the child run or the step does not exist. | `resource_not_found` |
| The step has started, or the run cannot take the action now. | `conflict` |
| The release needs the scheduler, and none runs. | `resource_unavailable` |

When a running run does not answer within a few seconds, the code is also `resource_unavailable`. The run can
still take the action, so read the run before you try again.

## Setting the status of a step

`set_status` gives a step a status by hand. It is for a failed step whose work a person has done, or whose work is
not needed:

```json
{
  "action": "set_status",
  "name": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "stepName": "load",
  "status": "succeeded",
  "outputs": {"count": "42"},
  "failureId": "eb8606.1"
}
```

| Parameter | Type | Meaning |
| --- | --- | --- |
| `stepName` | string | The step |
| `subDAGRunId` | string | The ID of the child run that has the step. `name` and `dagRunId` still name the root run. |
| `status` | string | `succeeded`, `partially_succeeded`, `skipped` or `failed` |
| `failureId` | string | The failure to replace: the `failureId` of the step in the run details. It is required while the run is running. |
| `outputs` | object | Only with `succeeded`: the values that the step would have published, by output name. Each value is a string, so write a number or a list as JSON text. |

The action follows the rules of its [API request](013-step-run.md#setting-the-status-of-a-failed-step), needs the
same rights, and writes the same audit entry. The result has the [same fields](#result-of-a-decision) as after a
decision.

- **In a running run,** only a failed step can change, and it cannot get `failed`. The steps that its failure
  blocked then go on in the same attempt.
- **In a run that has ended,** no later step starts by itself. When the run is still `failed` or `aborted`, the
  text of the result says to retry it.
- **Outputs that are read.** With `succeeded`, each output that a step, a handler or the root `outputs` reads needs
  a value. The step has stored it, or `outputs` has it, also as an empty string.

These cases fail and change nothing:

| Case | Code |
| --- | --- |
| The run, the child run or the step does not exist. | `resource_not_found` |
| The run is queued or waiting, or the step is a human task. | `invalid_tool_input` |
| `outputs` has a value that is no string, or a name that the step cannot publish. | `invalid_tool_input` |
| An output that is read has no value. `field` is `outputs`, and `details.outputs` lists these outputs. | `invalid_tool_input` |
| `failureId` is outdated, or is missing while the run is running. | `conflict` |
| The running run refuses the status. `message` gives the reason. | `conflict` |

When a running run does not answer within a few seconds, the code is `resource_unavailable`. The run can still set
the status, so read the run before you try again.

## Waiting for the result

With `wait: true`, an action on a run returns only when there is something to tell. `waitTimeoutSeconds` is
the longest wait, from 1 to 300 seconds. The default is 60, and the parameter needs `wait: true`.

The wait starts after the action has succeeded. It ends at the first of these events:

| Event | `completed` | `run` |
| --- | --- | --- |
| The run has ended, with any status. | `true` | Yes |
| The run has stopped at a step that needs a person. | `false` | Yes |
| After `send_message`, the agent has finished its turn, although the run goes on. | `false` | Yes |
| The time is over. The run goes on. | `false` | No |
| Dagu can no longer read the run, or the call is interrupted. | `false` | No |

In the last case, `waitError` gives the reason. The call still succeeds, because the action did.

These fields replace `subscribe`:

| Field | Meaning |
| --- | --- |
| `completed` | Whether the run has ended |
| `status`, `statusLabel` | The last status that Dagu read, if it could read one |
| `run` | The run details, with the status, the error and the outputs, under the rules of [Spec 021](021-mcp-read-tool.md#run-one-run) |
| `workerWait` | Only while the run waits for a worker, as after a [decision](#result-of-a-decision) |

**A run that needs a person.** It makes no progress until someone acts. `run` shows for each waiting step its
prompt, its form or its chat. A step [on hold](118-step-hold.md) counts too. A run can also have the status
`waiting` for a moment before it resumes by itself. The call then goes on waiting.

**A run that waits for a worker.** The call goes on waiting, unless a step of the run itself needs a person. A
step that waits for its child run does not count, since that child run may wait for the worker too.

**The reply in a chat.** After `send_message`, the step has `chat` in `run` with the reply, even when it no
longer waits. It then has `messages` but no `waitingFor` ([Spec
021](021-mcp-read-tool.md#waiting-chat-steps)).

## Backfills

A backfill runs a DAG for past times of its schedule. Such a time is called a slot. [Spec
086](086-backfill.md) defines how Dagu selects and runs the slots.

| Action | Effect |
| --- | --- |
| `backfill` | Plans a backfill of the DAG `name`, and submits it |
| `backfill_resume` | Runs the slots of a backfill again that have neither succeeded nor been skipped |
| `backfill_cancel` | Cancels an open backfill |

| Parameter | Type | Meaning |
| --- | --- | --- |
| `from`, `to` | string | The first and the last time of the range. `backfill` needs `from`, unless it has `slots`. Without `to`, the range ends now. |
| `by` | string | An entry of `dates` in the DAG. `from` and `to` are then dates of this entry. |
| `slots` | list of strings | Single slots to run, instead of `from`, `to`, `by` and `rerun` |
| `rerun` | string | Which slots with an earlier run run again: `none`, `failed` or `all`. The default is `none`. |
| `params`, `profile` | as for `start` | The parameters and the runtime profile of every run |
| `maxConcurrency` | integer | How many runs of the backfill can be active at once. The default is 1. |
| `onFailure` | string | `stop` or `continue` after a slot fails. The default is `stop`. |
| `backfillId` | string | The backfill to resume or cancel |
| `dryRun` | boolean | `true` returns the plan and starts nothing. |
| `revision` | string | The `revision` of a plan that the client has read. The call starts only this plan. |
| `stopRunning` | boolean | `true` also stops the running and waiting runs of the backfill. |

`backfill_resume` keeps the `maxConcurrency` and the `onFailure` of the backfill, unless the call sets them.

To check a plan first, call `backfill` with `dryRun: true`, and then without it but with the `revision` of the
plan.

The result has `action`, `targetType` with the value `dag`, `dagName`, an empty `dagRunId`, `references` and
these fields:

| Field | After | Meaning |
| --- | --- | --- |
| `plan` | `backfill`, `backfill_resume` | The plan |
| `backfill`, `backfillId` | `backfill`, `backfill_resume` | The backfill that the call submitted, or one that was already open. They are missing when there is none, as when no slot needs a run. |
| `existing` | `backfill` | `true` when a backfill with the same options was already open. The call then starts nothing. |
| `backfill` | `backfill_cancel` | The cancelled backfill |

These cases fail and change nothing:

| Case | Code |
| --- | --- |
| The plan no longer has the given `revision`. `details.plan` has the new plan. | `conflict` |
| The backfill to cancel has already ended. | `conflict` |
| `backfillId` belongs to another DAG than `name`. `field` is `backfillId`. | `invalid_tool_input` |

## Adding a worker

`add_worker` helps an administrator to let a worker on another host join. Without `address`, it only tells
whether the server is ready for such workers and what to change. With `address`, it also creates an invite,
once the server is ready. [Spec 108](108-peer-transport.md#mcp-action) defines the parameters, the result and
the errors.

## Upgrade

`upgrade` upgrades Dagu to the latest stable release, as **Update now** in the web UI does. It works only for
an installation that meets all these conditions:

- The Dagu installer installed the binary, and a service runs it and starts it again when it exits.
- Dagu can write its own binary.
- The configuration has `allow_web_upgrade: true`.
- The latest release has the same major version. A new major version can convert the data, so a person installs
  it on the host with `dagu upgrade`, after a backup.

Otherwise, the call fails with `conflict`. `message` gives the reason and another way to update. A client can
read the same text before with `dagu_read` and `target: upgrade`, as `unavailableReason`. While an upgrade is
in progress, another call fails with `conflict` too.

The result has `action`, `references` and `upgrade`. The last one is the state of the upgrade, as `dagu_read`
with `target: upgrade` returns it ([Spec 021](021-mcp-read-tool.md#upgrade)). It is usually
`downloading` at this moment.

**After the call.** The call returns when the upgrade has started. Dagu then downloads and checks the release,
replaces its binary and exits, so that its service starts the new version. The exit ends the MCP session. When
Dagu answers again, `currentVersion` in `dagu_read` is the new version. A client may never see the state
`restarting` before the session ends.

**Runs in progress.** They go on, unless the service ends them with the restart. `restartStopsRuns` in
`dagu_read` tells this before the upgrade, and the text of the result says it too.

**A failed upgrade.** `dagu_read` then has the state `failed` and an `error`. The old binary stays in place.
If `error` says that Dagu could not restore it, an administrator must repair it on the host.

The audit log has each call. A started upgrade also has the entry `self_upgrade`.

## Sandboxes

A named sandbox is an isolated Linux environment that keeps its files between the runs of steps ([Spec
117](117-sandbox.md)). `stop_sandbox` stops one and keeps its files. `delete_sandbox` deletes it with its
files.

| Parameter | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the sandbox |
| `host` | string | The host of the worker that has the sandbox: its `id` in `dagu_read` with `target: sandboxes`. Without it, the sandbox is on the host of the server. |

The rights and the audit entries are those of the same actions in the [REST
API](117-sandbox.md#ui-and-rest-api). The result has `action`, `name`, `ended`, `references`, and `host` when the
call has it.

`ended` is `false` when Dagu agreed to the action, but did not see its end within 10 seconds, for example because the
sandbox still saves its files. The action goes on. `dagu_read` with [`target:
sandboxes`](021-mcp-read-tool.md#sandboxes) then shows the state of a sandbox that stops, and no longer lists a deleted
one.

| Case | Code |
| --- | --- |
| A step or a shell uses the sandbox. Nothing changes. | `conflict` |
| The worker did not take the call. Nothing changes. | `resource_unavailable` |
| The worker took the call, but its answer whether Dagu agreed was lost. The sandbox may have changed. | `resource_unavailable` |

`message` tells the last two cases apart.

## Identities

With a [workload identity](116-workload-identity.md), a step signs in to a cloud, to Vault or to another service without
a stored key. This provider must trust the DAG first. `setup_identity` returns what makes it do so. `test_identity`
sends it the token that a run of the DAG would get, and returns the answer. The DAG does not run. For the provider
`oidc`, `test_identity` sends the token nowhere, and returns what the service must check.

```json
{
  "action": "setup_identity",
  "name": "nightly-report",
  "format": "terraform"
}
```

| Parameter | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the DAG file. It is optional when `identity` names a connection whose `scope` is `namespace` or `server`. |
| `identity` | string | Which identity, when the DAG has several: the name of an identity connection, or the target, such as the ARN of a role. Without it, the error lists the names. |
| `format` | string | Only for `setup_identity`: the document to return, `cli`, `terraform` or `keys`, as for [the setup command](116-workload-identity.md#the-setup-command). The default is `cli`, a shell script. |

Each action does what its [API request](116-workload-identity.md#rest-api) does, needs the same rights, and writes the
same audit entry. The result has `action`, `references`, `dagName` when the call has a DAG, and one of these fields:

| Field | After | Meaning |
| --- | --- | --- |
| `setup` | `setup_identity` | The [setup of the REST API](116-workload-identity.md#setup-through-the-api), with only the document that `format` names |
| `test` | `test_identity` | The [test of the REST API](116-workload-identity.md#test-through-the-api) |

- **The setup changes the cloud account of the user.** Dagu never applies it. The text of the result says so, and tells
  the client to run or apply the document only when the user asks for that.
- **A setup that Dagu cannot write** is a successful call. `setup` then has `error` and the claims that are known. An
  example is a server that is not connected to Dagu Cloud.
- **A test that fails** is a successful call too. `test` then has `ok: false`, and `error` says why the provider refused
  the token.
- No result has a token.

| Case | Code |
| --- | --- |
| The DAG or the connection does not exist. | `resource_not_found` |
| The DAG has no identity, or has several and the call names none. | `invalid_tool_input` |
| The connection has the scope `dag`, and the call has no DAG. | `invalid_tool_input` |
| `format` is `keys`, and the provider holds no keys of the server. `field` is `format`. | `invalid_tool_input` |
| The server cannot sign a token to test, for example because it is not connected to Dagu Cloud. | `conflict` |

## Namespaces

[Namespaces](102-namespaces.md) divide the DAGs and runs of a server. Two parameters choose where an action
works.

**`namespace`** is the name of the namespace in which the action works. Upper and lower case make no
difference. The default is `default`.

- Every action takes it, except `add_worker` and `upgrade`.
- A new run belongs to the namespace, and the role of the caller there decides what is allowed.
- `stop_sandbox` and `delete_sandbox` also accept the `deletedNamespaceId` or the `hostNamespaceId` of a
  sandbox, for a sandbox whose namespace the server does not have. Their result has `namespace` when the call
  has it.
- A namespace that the caller cannot see fails with `resource_not_found`, like one that does not exist.
- When the namespace has no DAG with the given name, `start`, `enqueue` and `backfill` fail with
  `resource_not_found`. `message` names the namespaces that have one, as far as the caller can see them.

**`library: true`** makes the action work on a DAG of the shared library, or on a run of one, in the namespace
([Spec 102](102-namespaces.md#runs-of-library-dags)).

- Only `start` of a stored DAG, `retry`, `stop`, `setup_identity` and `test_identity` take it. Any other use fails
  with `invalid_tool_input`.
- A library run always runs on the server and is never queued.
- A start fails with `conflict` when the namespace has a DAG with the same name.
- After a start, `dagName` and the URIs have the name that the DAG file gives the DAG. The run keeps this
  name.

The URIs in a result, its links and `subscribe` include the `namespace` and the `library` of the call. A
client that reads such a URI gets the same run.

## Calls from Dagu Cloud

Dagu Cloud can pass on the calls of a client to a server. Such a call has stricter rules:

| Action | Rule | Code when it is broken |
| --- | --- | --- |
| `add_worker`, `upgrade`, `delete_sandbox`, `test_identity` of a DAG in the library | Never allowed | `unauthorized` |
| `approve`, `reject`, `push_back`, `send_message`, `end_chat`, `release`, `set_status` | The settings of the server must let calls from Dagu Cloud complete human tasks. This also covers the other actions of this row. | `unauthorized` |
| `approve`, `reject`, `push_back`, `send_message`, `end_chat` | `attemptId` is required. | `invalid_tool_input` |

Such a call has at most the role `developer`. So `setup_identity` never creates the first key of the server. While
there is none, a setup for Google Cloud or Vault has the `errorCode` `no_key`. Only `setup_identity` needs a `manager`
to create this key. `test_identity` creates it without one, as any run that gets a token does.

## Errors

A failed call returns an MCP tool result with `isError: true` and an error object:

```json
{
  "code": "conflict",
  "message": "The DAG-run is at attempt att-3, not att-2; read the run again before deciding.",
  "action": "approve",
  "targetType": "run",
  "dagName": "nightly-report",
  "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
  "details": {"attemptId": "att-3"}
}
```

| Field | Meaning |
| --- | --- |
| `code` | Always present. A client decides by this field. |
| `message` | Always present. A text for the reader, which a client must not parse. |
| `action`, `targetType`, `dagName`, `dagRunId` | What the call was about. They can be missing, for example when a parameter is wrong. |
| `field` | The parameter that is wrong or missing |
| `reason` | A stable name for the cause, where the REST API gives one, such as `no_coordinator` for `add_worker` |
| `details` | More data, listed below |

| Code | Cause |
| --- | --- |
| `unauthenticated` | The server needs a sign-in, and the call has none. |
| `unauthorized` | The caller lacks the right for the action. |
| `invalid_tool_input` | A parameter is unknown, missing or wrong. |
| `resource_not_found` | The DAG, run, step, runtime profile, backfill, sandbox, identity connection or namespace does not exist. |
| `conflict` | The target is in a state that does not allow the action. |
| `resource_unavailable` | The target exists, but Dagu cannot act on it now or got no answer from it. |
| `internal_error` | The server failed unexpectedly. |

`details` can have these fields:

| Field | When | Meaning |
| --- | --- | --- |
| `attemptId` | `attemptId` of the call is outdated. | The current attempt |
| `stepStatus`, `stepStatusLabel` | The step to decide does not wait. | The number and the name of its status |
| `outputs` | `set_status` lacks the value of an output that is read. | A list of these outputs, with the fields of [Spec 013](013-step-run.md#outputs-that-can-be-set) |
| `plan` | `revision` of the call is outdated. | The new backfill plan |
| `didYouMean` | The DAG to start or enqueue does not exist. | Up to three DAGs with a similar name |
