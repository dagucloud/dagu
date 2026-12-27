# Spec 111: A2A Agents

A2A, the Agent2Agent protocol, lets one agent give work to another over HTTP, whoever built the two. In this
spec, Dagu is the agent that gets the work. A team publishes a DAG as an A2A agent. Each message that another
system sends to this agent starts a run of the DAG, and the sender gets the result of the run.

## Scope

This spec defines:

- how to publish a DAG as an agent, and how to withdraw it
- how a client finds an agent, and which credentials it needs
- how a message becomes a run, and why a message that is sent twice starts only one
- what a client sees of the run: its state, its result and its progress
- the errors

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The other side: a workflow that sends work to a remote A2A agent | [Spec 099](099-a2a.md) |
| API keys, service accounts, and the access that a key gives | [Spec 112](112-api-keys-and-service-accounts.md) |
| The key `outputs` of a DAG, which names its results | [Spec 106](106-dag-outputs.md) |
| Namespaces, and the roles in them | [Spec 102](102-namespaces.md) |
| The values that a step can read about its run | [Spec 017](017-built-in-run-context.md) |

The agents of Dagu do not support:

- versions of A2A other than 1.0
- A2A over gRPC or HTTP+JSON. They use JSON-RPC, a JSON format for requests and answers.
- a task with more than one message
- a list of tasks (`ListTasks`), push notifications, and extended Agent Cards
- an Agent Card that a client can read without an API key

## Goal

An agent that another team or company built can use a DAG, with no code for the API of Dagu. The steps of the
DAG need no change. The DAG keeps its retries, approvals, logs and history.

This DAG looks for the cause of a support ticket:

```yaml
# <dags_dir>/diagnose.yaml
description: Finds the cause of a support ticket.
params:
  - name: TICKET
    type: string
    required: true
outputs:
  summary: ${diagnose.outputs.summary}
steps:
  - id: diagnose
    run: printf 'summary=%s\n' "$(./diagnose.sh "$TICKET")" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: summary
```

A second file publishes it as the agent `diagnostics`:

```yaml
# <dags_dir>/a2a/diagnostics.yaml
dag: diagnose
name: Diagnostics
text_param: TICKET
```

A client sends a message to `POST /a2a/agents/diagnostics`, with its API key:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "SendMessage",
  "params": {
    "message": {
      "messageId": "msg-1",
      "role": "ROLE_USER",
      "parts": [{ "text": "TICKET-123" }]
    }
  }
}
```

Dagu runs the DAG with `TICKET=TICKET-123`. When the run ends soon enough, the answer has its result:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "result": {
    "task": {
      "id": "4DFqKQFeipslIOufaVBtMS",
      "contextId": "4DFqKQFeipslIOufaVBtMS",
      "status": { "state": "TASK_STATE_COMPLETED" },
      "artifacts": [
        {
          "artifactId": "outputs",
          "name": "outputs",
          "parts": [{ "data": { "summary": "The disk is full." }, "mediaType": "application/json" }]
        }
      ]
    }
  }
}
```

For a longer run, the answer has a task that is still at work. The client then asks for the task again, or
follows it as a stream.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Agent**: a DAG that Dagu offers through A2A.
- **Publishing file**: the YAML file that makes a DAG an agent.
- **Client**: the program that sends messages to the agent.
- **Caller**: the user or the service account that owns the API key of the client.
- **Agent Card**: a JSON document that describes an agent and names the URL for messages.
- **Message**: a request to do work. The client gives it an ID, the `messageId`.
- **Task**: the work that a message started. In Dagu, a task is a run, and the ID of the task is the run ID.
- **Artifact**: a result that a task carries.
- **Context**: a conversation, which can hold several messages and tasks. Its ID is the `contextId`.
- **Namespace**: a part of a Dagu server with its own DAGs and agents, for example those of one team. A role
  can be limited to it.

## Publishing a DAG

### Settings

An operator turns A2A on in the configuration of the server:

| Key | Default | Meaning |
| --- | --- | --- |
| `a2a.enabled` | `false` | Offers the published DAGs as agents. |
| `a2a.max_wait` | `30s` | The longest time that [`SendMessage` waits](#waiting-for-the-task) for a run, and that a [stream](#streams) stays open. It must be more than 0. |
| `paths.a2a_dir` | The folder `a2a` in the DAG directory | The folder of the publishing files. Dagu looks for no DAG in it. |

- With `a2a.enabled: true`, the server does not start without `public_url`. The URL of each agent begins with
  it. When the server has a base path, `public_url` includes it.
- Set `a2a.max_wait` below the time after which a proxy in front of Dagu closes a request.

### The publishing file

The name of the file, without `.yaml`, is the ID of the agent. It has at most 64 letters, digits, `-` and `_`.
The file has these keys:

| Key | Meaning |
| --- | --- |
| `dag` | Required. The DAG to publish. |
| `name`, `description` | What a client sees. The default is the name and the description of the DAG. |
| `tags` | A list of words that help a client find the agent. Dagu does not take over the labels of the DAG. |
| `text_param` | The parameter of the DAG that gets the text of a message. Without it, clients must [send JSON](#the-message). |
| `text_output` | The output that a client gets as plain text. See [Result as text](#result-as-text). |
| `stream_progress` | `true` shows clients the tool calls of a coding agent. See [Tool progress](#tool-progress-stream_progress). The default is `false`. |
| `retired` | `true` stops new messages. See [Retiring and removing an agent](#retiring-and-removing-an-agent). The default is `false`. |

A new, changed or deleted file counts from the next request on. The server needs no restart.

When Dagu searches subfolders for DAGs, a request about an existing task can use a list of the DAG files that is up
to 30 seconds old. Such a request can miss a new DAG file, or a new file with the name of another, for that long. A
new message, the Agent Card and the AI Catalog always use a current list.

### Invalid files

An invalid file publishes nothing. A file is invalid when:

- it has an unknown key, or a value of the wrong type
- its name ends in `.yml`, or is not a valid ID
- `dag` does not name exactly one DAG, or the DAG fails validation
- `text_param` is not a parameter of the DAG
- `text_output` breaks [its rules](#result-as-text)
- another file publishes the same DAG. Both files are then invalid. Two DAGs with the same name also count as
  the same DAG, in upper or lower case.

For a client, the agent of an invalid file does not exist. Its earlier tasks are out of reach until the file is
valid again. `dagu validate` with the path of the file or of the folder shows an operator what is wrong. The
server also logs it when a client reads the [AI Catalog](#ai-catalog).

### Retiring and removing an agent

| Change | New messages | Agent Card and AI Catalog | Tasks from before |
| --- | --- | --- | --- |
| `retired: true` | [Refused](#when-an-agent-takes-no-new-message) | The card answers 404. The catalog leaves the agent out. | Clients can read and cancel them. |
| The file is deleted | Answer 404 | The same | Answer 404 |

Neither change stops or deletes a run.

A workflow on another Dagu server cannot read a task of a retired agent. Its action `a2a.get_task`
[reads the Agent Card first](099-a2a.md#finding-the-agent).

## Endpoints

| Method and path | Purpose |
| --- | --- |
| `GET /a2a/agents/{namespace}/{id}/.well-known/agent-card.json` | The [Agent Card](#agent-card) |
| `POST /a2a/agents/{namespace}/{id}` | The methods of A2A, as JSON-RPC |
| `GET /.well-known/ai-catalog.json` | The [AI Catalog](#ai-catalog), which lists the agents |

`{namespace}` is the name of the [namespace](#namespaces), and `{id}` is the ID of the agent. A path without
`{namespace}/` means the default namespace. When the server has a base path, all paths are below it. While A2A
is off, they answer 404.

An agent has these methods:

| Method | Effect |
| --- | --- |
| [`SendMessage`](#sendmessage) | Starts a run, and answers with its task. |
| [`SendStreamingMessage`](#sendstreamingmessage) | Starts a run, and streams its task. |
| `GetTask` | Reads a [task](#tasks). |
| [`SubscribeToTask`](#subscribetotask) | Streams a task that has not ended. |
| [`CancelTask`](#canceltask) | Stops a task. |

Every other method of A2A 1.0 fails with `UnsupportedOperationError`.

## Access

### Credentials

Every request needs an API key, in the header `Authorization: Bearer <key>`. The key must have the surface
`a2a`. A surface is a part of Dagu that a key can open, such as the REST API or MCP.

- A key has the surface `a2a` only when somebody chose it for the key. The surface opens A2A and nothing else.
- API keys need the built-in authentication of Dagu. With any other kind of authentication, every request
  answers 401.
- A session of the UI, a user name with a password, and a key in the URL do not work.

### Who can do what

| Request | What the caller needs |
| --- | --- |
| Read the Agent Card, see the agent in the AI Catalog, send a message | Permission to run the DAG |
| `GetTask`, `SubscribeToTask` | The task is the caller's own, and the caller has access to the namespace of the run. |
| `CancelTask` | The task is the caller's own, and the caller has permission to run the DAG. |

A task belongs to the caller that sent the message, not to the API key. All keys of one service account, or of
one user, work with the same tasks. So a client keeps its tasks when it gets a new key.

An agent or a task that the caller has no access to looks like one that does not exist.

## Finding an agent

The Agent Card and the AI Catalog depend on the caller. Dagu marks both as not to be cached.

### Agent Card

The card tells a client how to use one agent:

| Field | Content |
| --- | --- |
| `name`, `description` | Those of the publishing file, or else of the DAG |
| `version` | A short text that changes whenever the keys of the publishing file or the DAG file change |
| `supportedInterfaces` | One entry: JSON-RPC with A2A 1.0, at the URL `<public_url>/a2a/agents/{namespace}/{id}` |
| `skills` | One skill, with the ID, the name, the description and the tags of the agent |
| `defaultInputModes` | `application/json`, and `text/plain` when the agent has a `text_param` |
| `defaultOutputModes` | `application/json`, and `text/plain` when the agent has a `text_output` |
| `capabilities` | Streaming, no push notifications, and the extension below |
| `securitySchemes`, `securityRequirements` | An API key as a `Bearer` token |

A2A has no field for the parameters and the results of an agent. Dagu adds them as the extension
`urn:dagu:a2a:workflow:v1`. For the agent `diagnostics`, it is:

```json
{
  "uri": "urn:dagu:a2a:workflow:v1",
  "params": {
    "inputSchema": {
      "type": "object",
      "properties": { "TICKET": { "type": "string" } },
      "required": ["TICKET"]
    },
    "outputs": { "summary": "string" },
    "maxWaitSeconds": 30
  }
}
```

- `inputSchema` is a JSON Schema of the parameters. When the schema of the DAG is too complex to show, this
  one is simpler. Dagu still checks a message against the full schema.
- `outputs` gives each output of the DAG its type, `string` or `json`. An output that its step does not
  declare under [`outputs`](012-step-outputs.md) has the type `json`.
- `maxWaitSeconds` is `a2a.max_wait`.

### AI Catalog

The catalog lists every agent that the caller can use, in the format AI Catalog 0.9:

```json
{
  "specVersion": "0.9",
  "host": { "displayName": "Dagu" },
  "entries": [
    {
      "identifier": "https://dagu.example.com/a2a/agents/default/diagnostics/.well-known/agent-card.json",
      "type": "application/a2a-agent-card+json",
      "url": "https://dagu.example.com/a2a/agents/default/diagnostics/.well-known/agent-card.json",
      "displayName": "Diagnostics",
      "description": "Finds the cause of a support ticket.",
      "tags": []
    }
  ]
}
```

- `identifier` and `url` are both the URL of the Agent Card.
- The entries are in the order of the namespace names, and then of the agent IDs. With no agent, `entries` is
  an empty list.

## SendMessage

`SendMessage` starts a run of the DAG and answers with its task. The run waits in the queue of the DAG, like
any run that is enqueued through the REST API.

### The message

| Field | Rule |
| --- | --- |
| `messageId` | Required. At most 256 characters. The client chooses it. See [Sending a message again](#sending-a-message-again). |
| `role` | Required. `ROLE_USER`. |
| `parts` | Required. Exactly one part, which gives the parameters of the run. |
| `contextId` | Optional. At most 256 characters. See [Conversations](#conversations). |
| `taskId` | Not allowed, since a message cannot continue a task. It fails with `UnsupportedOperationError`. |
| `referenceTaskIds` | Dagu ignores it. |

The part holds JSON or text:

| Part | Example | Parameters of the run |
| --- | --- | --- |
| Data | `{ "data": { "TICKET": "TICKET-123" } }` | The JSON object |
| Text | `{ "text": "TICKET-123" }` | The text, in the parameter that `text_param` names. Without `text_param`, a text part is an error. |

- Dagu checks the parameters like those of any run. When they are not valid, no run starts. The error does not
  say which value is wrong, since that could show private values. The server log has the reason.
- A whole number over 2^53 in a data part loses its last digits. Send it as a string.

### When an agent takes no new message

A new message fails with `UnsupportedOperationError`, and starts no run, while:

- the agent is retired
- the DAG has `disabled: true`
- the DAG is a service, kept running by its [`restart_policy`](080-restart-policy.md), and already runs
- the configuration has `queues.enabled: false`
- Dagu takes no new runs, for example because it stops

### Waiting for the task

By default, `SendMessage` answers when the first of these happens:

- the run ends
- the run waits for a person, for example for an approval
- `a2a.max_wait` has passed since the run was queued

The answer has the task as it is at that moment. After `a2a.max_wait`, the task can still be at work, although
A2A 1.0 expects the call to wait for the end. So a client must check the state, and go on with `GetTask`.

With `"configuration": { "returnImmediately": true }` in the `params`, Dagu answers as soon as the run is
queued.

The run goes on when the client closes the connection. Dagu does not limit how many calls wait at the same
time, and each one holds a connection.

### Sending a message again

When the answer to a message gets lost, the client can safely send the message again, with the same
`messageId`. Dagu recognizes it by the caller, the agent and the `messageId`, on the day (UTC) that it
received the message first and on the next day:

| Second message | Answer |
| --- | --- |
| The same parameters | The task of the first message. No second run starts. |
| Other parameters | `InvalidParamsError` |

This also works after the task has ended, and while the agent takes no new message.

- **Defaults.** Dagu compares the parameters after it has filled in the defaults that the DAG has now. The
  same message can fail when a default has changed, or when a command computes the default (`eval`). Values
  that Dagu computes only when the run starts, such as dates, do not count.
- **Later copies.** A copy that arrives two or more days after the first message starts a new run, and so does
  a copy that arrives after Dagu has deleted the run.
- **A crash.** When Dagu crashes while it queues the run, the run may never start. The task then stays at
  `TASK_STATE_SUBMITTED`, or every copy of the message fails with `InternalError`. Send the work again with a
  new `messageId`.

## Tasks

A task is a view of its run, so it exists as long as Dagu keeps the run. Dagu finds the run by the name of the
DAG. After you rename a published DAG, clients do not find the earlier tasks.

A task never contains the history of its messages.

### Task states

| Run | State of the task |
| --- | --- |
| Queued, or about to start | `TASK_STATE_SUBMITTED` |
| Running | `TASK_STATE_WORKING` |
| Waiting for a person | `TASK_STATE_WORKING`, with the status message `The run waits for a person in Dagu.` |
| Succeeded or partially succeeded | `TASK_STATE_COMPLETED` |
| Failed | `TASK_STATE_FAILED` |
| Aborted | `TASK_STATE_CANCELED` |
| Rejected by a person | `TASK_STATE_REJECTED` |

A client cannot answer for the person, who decides in Dagu.

### Result

A completed task has one artifact with the name `outputs`. It holds the [outputs of the DAG](106-dag-outputs.md)
as one JSON object, as in the [example](#goal). A later change of the DAG does not change the result of a task.

| Case | What the client gets |
| --- | --- |
| An output has no value, for example because its step was skipped | The object without this output |
| Dagu masked a secret in an output | The object without this output |
| No output is left, or the DAG has none | No artifact |
| The object is larger than the `max_output_size` of the DAG | No artifact. The status message says so. |
| The task failed, was canceled or was rejected | No artifact. The status message is a fixed text. |

A client never sees the error, a log, a path or the name of a step. People read these in Dagu.

### Result as text

Some clients show only text, for example a chat program. For them, `text_output` names the output that the
artifact holds as plain text instead of JSON:

```yaml
# <dags_dir>/a2a/diagnostics.yaml
dag: diagnose
text_param: TICKET
text_output: summary
```

| Publishing file | Part of the artifact |
| --- | --- |
| Without `text_output` | `{ "data": { "summary": "The disk is full." }, "mediaType": "application/json" }` |
| With `text_output: summary` | `{ "text": "The disk is full.", "mediaType": "text/plain" }` |

The file is valid only when both of these are true:

- **The DAG has no other output.** The client would never get it.
- **The output is a string.** The step that makes the output must declare this, for example in these ways:

| How the step makes the output | It is a string when |
| --- | --- |
| `outputs` | Its `type` is `string`, or it has no `type`. |
| `output_schema` | The property has `type: string`. |
| `stdout.outputs` with `field` | `decode` is `text`, or is not set. |
| `outputs.write`, `output` as a map, or `stdout.outputs` with `fields` | Never. The values can be any JSON. |

All methods return the same part. The rules for the size, for secrets and for missing values stay the same.

An older run can come from a DAG that did not meet the two conditions. Its result stays JSON. So does a result
that is not a string after all, such as `null`.

### CancelTask

| Run | Effect |
| --- | --- |
| Queued | Dagu takes it out of the queue. The task is canceled. |
| Running, or waiting for a person | Dagu stops it. The answer can still say `TASK_STATE_WORKING`. Read the task again until it is canceled. |
| About to start, for example while its container is set up | Fails with `TaskNotCancelableError`. Try again when the run works. |
| Ended | Fails with `TaskNotCancelableError`. |

A canceled task stays readable, also when its run never started.

### No retry of a task that has ended

In A2A, a task that has ended never changes. So nobody can retry such a run, in the UI, the API or the CLI. The
`retry_policy` of the DAG does not apply to it either. To repeat the work, the client sends a new message with
a new `messageId`.

The `retry_policy` of a step works as usual, since it acts before the run ends.

## Streams

A streaming method keeps the connection open and sends an event for each change of the task, as server-sent
events. Dagu looks at the run every 2 seconds or more often, so a stream can miss a state that passes quickly.

### SendStreamingMessage

This method takes the same message as [`SendMessage`](#sendmessage), with the same rules and errors. It streams
the task from the start:

```text
task             TASK_STATE_SUBMITTED
statusUpdate     TASK_STATE_WORKING
artifactUpdate   outputs
statusUpdate     TASK_STATE_COMPLETED
```

1. The first event is the task as it is. When it has already ended, it is the only event.
2. A status update follows each change of the state or of the status message.
3. When the run succeeds, its result comes before the last status update.

The stream ends with the task. It also ends:

- after `a2a.max_wait`. The run goes on, and the client continues with `SubscribeToTask` or `GetTask`.
- with an error, when the caller loses access to the task

### SubscribeToTask

This method opens a stream for a task that exists. The stream begins with the task as it is now, and does not
repeat earlier events. The rest is the same as for `SendStreamingMessage`.

A task that has ended has nothing to stream. It fails with `UnsupportedOperationError`. Read it with `GetTask`.

### Tool progress (`stream_progress`)

A step can run a coding agent that speaks ACP, the [Agent Client Protocol](067-harness.md#acp-agents). With
`stream_progress: true` in the publishing file, a stream also shows when this agent starts and ends a tool
call. Each change is a status update, whose message has these parts:

```json
[
  { "text": "Running read" },
  { "data": { "toolCall": { "id": "tool-1", "kind": "read", "title": "read", "status": "in_progress" } } }
]
```

- `status` is `in_progress`, `completed` or `failed`. The `id` is the same in all updates of one call.
- `kind` is the kind of tool as ACP names it, such as `read`, `edit`, `search` or `execute`. It is `other` for
  an unknown kind.
- The stream has nothing else of the agent: no names, inputs or results of tools, and no text of the agent.
- When the agent makes many quick calls, the stream can leave some out.
- A new stream can repeat the last status of a recent call.
- A failed tool call does not mean that the task fails.
- Tool calls in a child run, a run that a step started, are not shown.

## Conversations

A client can give several messages the same `contextId`, to say that they belong to one conversation. Each
message still starts its own run, and Dagu does not connect these runs. A DAG that needs the earlier messages
stores what it needs itself.

A step can read two values for this:

| Reference | Value |
| --- | --- |
| `${context.a2a.context_id}` | The `contextId` of the message, or the run ID when the message has none. The task has the same `contextId`. The environment variable `DAGU_A2A_CONTEXT_ID` holds it too. |
| `${context.a2a.context_key}` | A key for the data of this conversation |

Store data under the key, not under the ID. The client chooses the ID, so two callers can use the same one. The
key is different for each caller, namespace, agent and `contextId`. It stays the same when the caller uses
another API key.

This DAG remembers the last ticket of the conversation, with the [state actions](068-state.md):

```yaml
params:
  - name: TICKET
    type: string
    required: true
steps:
  - id: last
    action: state.get
    with:
      scope: custom
      store: ${context.a2a.context_key}
      key: ticket
      default: none
  - id: save
    depends: [last]
    action: state.set
    with:
      scope: custom
      store: ${context.a2a.context_key}
      key: ticket
      value: ${params.TICKET}
```

- The key only names a conversation. It does not prove who the caller is.
- Use the key only when every server, coordinator and worker has a version of Dagu that supports it. An older
  one can lose the key, or keep the data of all callers in one shared store.
- The upgrade from a v2 server with namespaces off changes the value for the agents that already exist. New
  runs do not find the data under the old value.

## Namespaces

[Namespaces](102-namespaces.md) divide the DAGs and runs of a server. Each namespace has its own agents, and
they run its DAGs:

```text
<a2a_dir>/diagnostics.yaml                      ──▶  /a2a/agents/default/diagnostics
                                                     /a2a/agents/diagnostics
<namespaces_dir>/billing/a2a/diagnostics.yaml   ──▶  /a2a/agents/billing/diagnostics
```

- **Folder.** The publishing files are in the folder `a2a` of the namespace's DAG directory. Git sync takes them
  along with the DAGs. The default namespace has its files in `paths.a2a_dir`.
- **Paths.** A path names the namespace before the agent, in upper or lower case. A path without a namespace
  means the default one. Agent Cards and the AI Catalog always give the path with the namespace.
- **IDs.** Two namespaces can have an agent with the same ID. They are two agents, each with its own tasks.
- **DAGs.** `dag` names a DAG of the namespace. A DAG of the shared library cannot be published, since its runs
  cannot be queued.
- **Runs.** A run belongs to the namespace of its agent, and waits in the queue there.
- **Access.** The role of the caller in the namespace decides. To run a DAG, the caller needs permission there.
  To read a task, the caller needs any role there.
- **No access.** A namespace that the caller cannot see answers 404, like one that does not exist or is being
  deleted.
- **AI Catalog.** The catalog has the agents of all namespaces that the caller can use, in the order of the
  namespace names. When Dagu cannot read the publishing files of one namespace, it leaves that namespace out
  and logs why.

`dagu validate` checks a publishing file against the DAGs of its own namespace, whatever namespace the command
names.

## Audit

The audit log, when the server has one, records:

| Event | Entry |
| --- | --- |
| A message that Dagu accepts, also when it is a repeated one | `a2a_send_message` |
| A task that is canceled | `a2a_cancel_task`, and the entry of the REST API for a stop or a dequeue |
| A request that is refused with 401 | `api_key_request_denied` when it had an API key, or else `auth_request_denied` |

The entries have the source `a2a`. The first two name the agent, the DAG, the run, the caller and the API key,
and the namespace. The entry for a refused request has the path and the reason. No entry has the secret of a
key or the content of a message.

## Errors

A request can fail before it reaches the agent. It then gets one of these HTTP codes:

| Code | Cause |
| --- | --- |
| 401 | The request has no valid API key with the surface `a2a`. |
| 404 | A2A is off, the agent does not exist, or the request [needs a permission](#who-can-do-what) to run the DAG that the caller does not have. The Agent Card of a retired agent also answers 404. |
| 413 | The body is over 1 MiB. |
| 500 | Dagu cannot read the publishing files. |
| 503 | The server is starting or stopping, or is not ready to serve the namespace. |

Every other failure is an error of A2A, in a JSON-RPC answer:

| Error | Code | Cause |
| --- | --- | --- |
| `InvalidParamsError` | -32602 | The message or its parameters are not valid, or the `messageId` was used with other parameters. |
| `UnsupportedOperationError` | -32004 | The agent [takes no new message](#when-an-agent-takes-no-new-message), the message has a `taskId`, a stream was asked for a task that has ended, or Dagu does not support the method. |
| `TaskNotFoundError` | -32001 | The agent has no such task, or the caller [has no access](#who-can-do-what) to it. |
| `TaskNotCancelableError` | -32002 | The task has ended, or its run is about to start. |
| `InternalError` | -32603 | Dagu failed. The cause is only in the server log. |

After `InternalError`, a client can safely [send the same message again](#sending-a-message-again).
