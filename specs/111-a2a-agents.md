# Spec: A2A Agents (Inbound)

## Status

Implemented.

## Scope

This spec defines how Dagu serves a published DAG as an A2A 1.0 agent over the JSON-RPC binding: the endpoints, the authenticated Agent Card, the AI Catalog, the `a2a` API-key surface and its access checks, `SendMessage` admission and deduplication, the task a run projects to, `GetTask`, `CancelTask`, the task streams of `SendStreamingMessage` and `SubscribeToTask`, and the failure answers. [RFC 023](../rfcs/023-a2a-agents.md) holds the rationale.

It does not define the publishing files and their loader (`a2a.enabled`, `a2a.max_wait`, `paths.a2a_dir`), DAG outputs (Spec 106), run ownership and retry refusal, or outbound delegation (Spec 099). It does not define `ListTasks`, push notifications, extended or public cards, or multi-turn tasks.

## Behavior

### Endpoints

All paths are under the server's base path.

| Method and path | Purpose |
| --- | --- |
| `GET /a2a/agents/{namespace}/{id}/.well-known/agent-card.json` | Agent Card |
| `POST /a2a/agents/{namespace}/{id}` | A2A 1.0 JSON-RPC |
| `GET /a2a/agents/{id}/.well-known/agent-card.json`, `POST /a2a/agents/{id}` | the same, for an agent of the default namespace |
| `GET /.well-known/ai-catalog.json` | AI Catalog v0.9 |

- While `a2a.enabled` is false, every path under `/a2a/` and the AI Catalog path answer HTTP 404, not the UI.
- `{id}` is the base name of a publishing file. An unknown agent, an invalid publishing file, and a deleted file answer HTTP 404 on both paths, so a client cannot tell an invalid file from a missing agent; an operator finds the reason with `dagu validate` on the file or in the server log. A request loads the agent's DAG as a REST enqueue does. Deleting the file revokes both paths and deletes no run.
- Agent lookup precedes the body limit: an unknown agent answers 404 whatever the body. For an existing agent, a request body over 1 MiB is refused with HTTP 413 before any parsing or admission, except that a caller who may not run the agent gets 404.
- The JSON-RPC handler is the SDK's `a2asrv.NewJSONRPCHandler` with a Dagu-owned `RequestHandler`. The server keeps no task state of its own.

### Credentials

- A request carries `Authorization: Bearer <API key>`. Sessions, JWTs, Basic credentials, and query tokens are not accepted.
- Only built-in API keys are accepted, so the server must run with built-in authentication; with any other authentication mode every request answers 401.
- The key must allow the `a2a` surface. A key whose surfaces are empty or legacy (`rest_api`, `mcp`) does not. A missing, invalid, or wrong-surface key answers HTTP 401 with `WWW-Authenticate: Bearer`. Authentication precedes every other check, so 401 does not reveal whether an agent exists.
- The `a2a` surface does not open the REST API or MCP, and adding it to a key changes nothing else about that key. Existing keys keep their surfaces.
- The subject of a request is the owner user of a `user_owned` key (type `user`) or the service account of a `service_account` key (type `service_account`). It is never the key. The access of the subject, as [Spec 112](112-api-keys-and-service-accounts.md) defines it, is read on each request.

### Access

| Operation | Needs |
| --- | --- |
| Agent Card, AI Catalog entry, `SendMessage` | permission to run the agent's DAG, as REST enqueue |
| `GetTask`, `SubscribeToTask` | the run's `triggerSubject` equals the subject, and access to the run's namespace |
| `CancelTask` | the run's `triggerSubject` equals the subject, and permission to run the DAG |

- A card, `SendMessage`, or any request other than a single `GetTask`, `SubscribeToTask`, or `CancelTask` without permission to run the DAG answers HTTP 404 (a batch or malformed body included). A body over 1 MiB answers 413 and an unreadable one 400.
- A card or `SendMessage` without permission answers HTTP 404. A `GetTask`, `SubscribeToTask`, or `CancelTask` without ownership or permission answers `TaskNotFoundError`. A task of another agent's DAG is not found through this agent. Runs are found by DAG name, so two publishing files are both invalid when their DAGs are one file or keep their runs under one name. Names are compared as run storage keeps them, without a YAML extension, and without regard to letter case on every system. A DAG that fails validation publishes nothing, so it makes no other file invalid. A DAG name that the DAG store cannot resolve to one file publishes no agent. A DAG that takes the name of a deleted or renamed DAG inherits its tasks, each still readable only by its own subject.
- `GetTask` and `SubscribeToTask` do not require permission to run the DAG.

### Agent Card

The card is `application/json` with `Cache-Control: private, no-store`. A retired agent has none (HTTP 404).

- One JSON-RPC interface, protocol version `1.0`, at the absolute URL `public_url` + `/a2a/agents/{namespace}/{id}`, as [Namespaces](#namespaces) defines it. `public_url` includes the base path, as in every link Dagu generates.
- `version` is a short digest of the publication fields, the DAG's parameter schema, its output types, and its YAML, so any change to the DAG other than leading or trailing whitespace changes it.
- One skill with the agent's ID, name, description, and tags. Name and description default to those of the DAG. Tags come only from the publishing file and are empty when it sets none.
- `defaultInputModes` is `application/json`, plus `text/plain` only when the publication sets `text_param`. `defaultOutputModes` is `application/json`, plus `text/plain` only when the publication sets `text_output`.
- `capabilities` set `streaming` to true and `pushNotifications` to false and carry the extension `urn:dagu:a2a:workflow:v1` with `inputSchema` (the DAG's parameter schema as Dagu keeps it: the schema of the params its UI can render, else one built from the parameter definitions; a richer schema is still enforced by `SendMessage` but not shown), `outputs` (name to type; `json` for an output whose step does not declare it, since its source keeps the JSON value it published), and `maxWaitSeconds` (`a2a.max_wait`).
- `securitySchemes` is one HTTP `Bearer` scheme, required by `securityRequirements`.

### AI Catalog

`GET /.well-known/ai-catalog.json` (under the base path) answers an AI Catalog v0.9 document as `application/json` with `Cache-Control: private, no-store`. It needs the same credentials as the Agent Card.

- The document is `{"specVersion":"0.9","host":{"displayName":"Dagu"},"entries":[...]}`. `entries` is `[]` when there is none, never null.
- Each entry has `identifier` and `url`, both the absolute Agent Card URL (`public_url` + `/a2a/agents/{namespace}/{id}/.well-known/agent-card.json`), `type` `application/a2a-agent-card+json`, `displayName` and `description` as on the card, and `tags` (`[]` when none). Entries are ordered by namespace name, then by agent ID.
- It lists only agents the caller may run. A retired agent, an invalid or missing-DAG publishing file, and an agent the caller may not run are left out. Invalid files are never reported to the client; the server logs a warning once for each problem of a file, and again when the problem changes.
- A namespace whose publishing folder cannot be read is left out, as [Namespaces](#namespaces) defines it.
- A request that ends while the publishing files and their DAGs are read, as on server shutdown, answers HTTP 503 and logs no invalid file.

### SendMessage

Admission rules: A new message answers `UnsupportedOperationError` while the DAG sets `disabled: true` or is a service (`restart_policy`) that already runs, as REST enqueue answers 409, while `queues.enabled` is false, and while Dagu admits no new runs, such as while it stops; the answer then carries the reason REST answers with 503. Admissions of one message are serialized within a server process, so a replay answers only after the first request committed or rolled back its run.

1. **Validate.** The message has `messageId`, role `ROLE_USER`, and exactly one part. A data part holds a JSON object and becomes the params, as compact JSON. Numbers in a data part pass through the SDK's JSON decoder as 64-bit floats, so an integer beyond 2^53 loses precision; send such values as strings. A text part becomes `{"<text_param>": "<text>"}` and is invalid when the publication has no `text_param`. `taskId` answers `UnsupportedOperationError`. `referenceTaskIds` is ignored. `messageId` and `contextId` are at most 256 characters. Any other failure, including params that fail ordinary enqueue validation, answers `InvalidParamsError` and starts no run. A refusal by ordinary enqueue validation names no cause, since parameter evaluators may print private output.
2. **Run ID.** The run ID is the base62 form of the UUIDv5 over the JSON array `[subject type, subject ID, messageId]`, 22 characters. Run IDs are scoped to the DAG.
3. **Admit.** The run is enqueued as REST enqueue does, with `triggerType: a2a`, `triggerSubject`, `retryDisabled: true`, and `a2aContextId`: the message's `contextId`, else the run ID. The run also records `a2aContextKey`, the lowercase hexadecimal SHA-256 digest of the JSON string array `[subject type, subject ID, namespace ID, agent ID, effective context ID]`. The namespace ID is the registered immutable UUID. The agent ID is the publishing file's ID. Every attempt of the run keeps this key. Other messages in the same authenticated context derive the same key, independent of the credential or process. Workflows read it as `${context.a2a.context_key}` (Spec 017); it is not an authorization credential. Enabling namespaces changes the identity of the default namespace for new admissions.
4. **Duplicate.** When the run ID exists, its stored `triggerSubject` must equal the subject, and the resolved params of the message must equal the stored ones. Equal params answer with the existing task. Params resolve against the DAG as it is when the replay arrives, so a replay after the DAG's parameter defaults changed, or one whose parameter default is computed when the DAG loads (an `eval`), can read as other params. Params the run computes as it starts (deferred params, dates) are left out of the comparison. Other params answer `InvalidParamsError`. A replay never enqueues a run. A replay that finds a run still being admitted waits up to 5 seconds for its status, then answers `InternalError`. A crash after the queued status was written but before the queue item was inserted leaves a run that replays as its submitted task and never starts; only an attempt with no status at all answers `InternalError`. An attempt left with no status is never enqueued again: the replay answers `InternalError` with no cause in the message, and so does every later replay of that message.
5. **Retired agent.** A matching replay answers as above. A new message answers `UnsupportedOperationError` and starts no run.
6. **Answer.** The answer is always the task variant. With `returnImmediately: true` it answers at once. Otherwise it polls the run's status (100 ms, doubling to 2 s) until the task is terminal or waits for a person, or `a2a.max_wait` passes, and answers with the task as it is. It stops when the client disconnects. Answering a task that is still running at the limit deviates from A2A 1.0, which expects a blocking call to wait. The response write deadline is extended to `a2a.max_wait` plus 15 seconds.
7. **Failure.** A store or queue failure answers `InternalError` with no cause in the message. The cause is logged.

### Context key deployment

Before using `context.a2a.context_key`, upgrade every server, coordinator and
worker that can admit, execute or write status for the affected runs. Older
executors can treat the unresolved binding as a shared literal state store;
older status writers can discard the stored key. Mixed-version execution of
key-dependent workflows is not supported. Before rollback, stop new keyed
admissions and finish or isolate existing keyed runs (including waiting runs)
from older status writers. Upgrading again does not restore keys discarded by
older writers or separate state already written to a shared literal store.

### Task

`GetTask` reads the latest attempt of the run. The task `id` is the run ID, `contextId` is `a2aContextId` or the run ID, and history is omitted. Nothing but the run is stored. The run's steps read the task's `contextId` as `${context.a2a.context_id}` and `DAGU_A2A_CONTEXT_ID` ([Spec 017](017-built-in-run-context.md)).

| Run status | Task state |
| --- | --- |
| `not_started`, `queued` | `TASK_STATE_SUBMITTED` |
| `running` | `TASK_STATE_WORKING` |
| `waiting` | `TASK_STATE_WORKING`, status message "The run waits for a person in Dagu." |
| `succeeded`, `partially_succeeded` | `TASK_STATE_COMPLETED` |
| `failed` | `TASK_STATE_FAILED` |
| `aborted` | `TASK_STATE_CANCELED` |
| `rejected` | `TASK_STATE_REJECTED` |

- A completed task of a DAG with `outputs` carries one artifact, `outputs`, with one `application/json` data part built by `ir.ProjectDAGOutputs` (Spec 106) from the DAG stored with the run. Missing, skipped, and masked results are omitted, and when none is left the completed task has no artifact. JSON and string types are kept.
- The publishing file may set `text_output`, the name of a DAG output. It is valid only when the DAG declares exactly that one output and its step declares it as a string: a value output (Spec 012) of type `string` or of no type, or a captured output of type `string`, such as a `type: string` property of `output_schema` or the `field` of `stdout.outputs` when its `decode` is omitted or `text`. An unknown name, an output that is not such a string, such as a `json` output or an `outputs.write` value, or any other DAG output makes the file invalid, so no result is dropped. With it, the `outputs` artifact holds one text part (`{"text": "...", "mediaType": "text/plain"}`) instead of the JSON data part. Projection, masking, omission, and `max_output_size` are those of the JSON artifact, and the same representation is returned by `SendMessage`, `SendStreamingMessage`, `GetTask`, and `SubscribeToTask`. A run saved with a DAG that declares other outputs or does not declare the output as a string keeps the JSON artifact, and so does a result that is not a JSON string. Without `text_output` the card, its version, and the artifact are unchanged, even for a DAG with one string output.
- When the encoded result is larger than the DAG's `max_output_size`, the artifact is omitted and the status message says so.
- Failed, canceled, and rejected tasks carry no artifact and a fixed status message. No step, path, log, or error text is exposed.
- Cost: a blocking `SendMessage` holds one connection and one goroutine while it polls for at most `a2a.max_wait`, which starts after admission, so the whole call can last somewhat longer. It reads the status every 100 ms, doubling to 2 s: about twenty reads in the default 30 s, the one at the limit included, and one more every 2 s beyond that, so a long `a2a.max_wait` raises the reads in proportion. Concurrent blocking calls multiply both, and `a2a.max_wait` is the only bound; the server adds no cap or per-key limit.
- A task's availability and the deduplication window last as long as the run is retained.

### CancelTask

- A queued run is dequeued as REST dequeue does. A running or waiting run is stopped as REST stop does. The answer is the task, which can still be `TASK_STATE_WORKING`.
- A run that is still starting (`not_started`, for example while its container or SSH connection is set up) answers `TaskNotCancelableError`, as REST stop refuses it. The client can cancel it once it runs.
- A dequeued run stays visible as `TASK_STATE_CANCELED`, and a replay of its message answers that task.
- A terminal task answers `TaskNotCancelableError`. When the run ends while the cancel is on its way, the same answer applies.
- A run with `retryDisabled` is refused any retry once terminal, on every surface. A run waiting for a person still resumes.

### SendStreamingMessage

- Admission, deduplication, access, and errors are those of `SendMessage`.
- The stream is the task, then one status update for each change of task state or status message, then, for a completed run, the `outputs` artifact, then the terminal status update. It ends there, when the client disconnects, or after `a2a.max_wait`; the client continues with `SubscribeToTask` or `GetTask`. No history is replayed.
- The stream reads the run status with the polling of a blocking `SendMessage`.

### SubscribeToTask

- Access, ownership, and errors are those of `GetTask`. A terminal task answers `UnsupportedOperationError`, as A2A 1.0 requires, since it has nothing left to stream.
- The stream is that of `SendStreamingMessage`, from the task as it is when the subscription starts. Each poll applies the access of `GetTask`. A client follows a run longer than `a2a.max_wait` by subscribing again.

### Tool progress (`stream_progress`)

- The publishing file may set `stream_progress: true` (default false). A Dagu version without this key rejects a file that contains it, even with `false`, so remove the key before a downgrade. It is independent of the `streaming` capability. When false, a stream forwards no ACP data and the ACP converter is never invoked.
- Source: an ACP step of an A2A run (found by the run's stored contextId, so a run resumed after a human task still qualifies) keeps up to 8 sanitized tool snapshots in its node status (`toolProgress`: opaque ID unique within the task, even across the processes of a resumed run, a known ACP kind else `other`, a known ACP status), written with the executor's existing throttled status updates and cleared when the step ends. Only `tool_call` and `tool_call_update` notifications are read; plans, thoughts, assistant text, tool titles, inputs, results, files, and agent IDs are never stored. Sparse updates are merged; updates of unknown calls are ignored. History replay and notifications after the turn are ignored.
- Stream: with the flag, each status poll of a stream of either method first sends any lifecycle update and then compares the snapshots of the run's nodes with what it already sent and, for each status change, builds a new snapshot (opaque ID, kind as both kind and title, status), converts it with the official A2A Go SDK (`a2aacp.ConvertUpdate`), and sends the SDK's parts unchanged as a working status message. A conversion that yields nothing, such as `pending`, sends nothing. A stream keeps no record of what an earlier stream sent, so it first reports the current status of each snapshot the run still holds; the `toolCall` ID correlates the reports. Progress is sent only while the run is `running`, so a waiting-for-a-person message is never replaced. No progress follows the terminal status.
- Latency and coalescing: a change shows after one status write and one stream poll tick (100 ms backing off to 2 s). Quick calls can coalesce, because only the latest 8 are kept.
- Distributed runs: the snapshots travel in the status a worker already pushes, so they work as on one host. A sub-DAG run has its own node status and is not forwarded to its parent's stream.
- A tool failure is not a task failure.

### Other methods

`ListTasks`, `GetExtendedAgentCard`, and the push-notification methods answer `UnsupportedOperationError`.

### Audit

`SendMessage` and `CancelTask` record the audit entries `a2a_send_message` and `a2a_cancel_task` (category `dag`, source `a2a`) with the agent ID, DAG name, run ID, and subject. Audit entries are best-effort: none is written while the audit service is absent or not licensed, or when a write fails. The entries name the key's ID and name as the credential, and hold no key secret and no message content. A cancellation also records the REST dequeue or stop entry, so it leaves two entries.

A request refused with HTTP 401 records the entry REST records for its own refusals: `api_key_request_denied` (category `api_key`) when it presented an API key, else `auth_request_denied` (category `system`), with source `a2a`, resource type `a2a_request`, the request path, and the denial reason. A key that validated is named in the entry.

### Namespaces

Each namespace ([Spec 102](102-namespaces.md)) publishes its own agents from its own folder, and its agents run its DAGs.

```text
paths.a2a_dir/hello.yaml               ──▶  /a2a/agents/default/hello
                                            /a2a/agents/hello
<namespaces_dir>/billing/a2a/hello.yaml  ──▶  /a2a/agents/billing/hello
```

- **Folder.** A namespace's publishing folder is `a2a` in its DAG directory, so the namespace's git sync syncs it with the namespace's DAG files. The default namespace's is `paths.a2a_dir`, so a configured path keeps working. `dagu validate` checks a namespace's folder, and each file directly in it, as that namespace's publishing files, against its DAGs, whatever namespace the command addresses.
- **Endpoints.** The Agent Card is at `GET /a2a/agents/{namespace}/{id}/.well-known/agent-card.json`, and JSON-RPC at `POST /a2a/agents/{namespace}/{id}`. `{namespace}` matches a namespace's name without regard to case. The paths without `{namespace}` reach the default namespace's agents, so v2 clients keep working.
- **IDs.** An agent ID is unique within its namespace. Two namespaces may each publish an agent of the same ID; they are two agents with their own tasks.
- **Access.** A card, a catalog entry, and `SendMessage` need permission to run the DAG in the agent's namespace: the caller's role there, from a server-wide role or a grant on the namespace, as REST enqueue checks it for a request that names the namespace. `GetTask` and `SubscribeToTask` need a role in the namespace. The `a2a` surface of a key reaches the namespaces the key's access reaches.
- A namespace the caller cannot see, one that does not exist, and one marked deleting answer HTTP 404 on every path, as an unknown agent does. A namespace whose stores are not open yet answers HTTP 503.
- **Runs and tasks.** A publishing file's `dag` is looked up in the namespace's DAG directory, then in the library, as `dag.run` does. A run an agent starts belongs to the agent's namespace and waits in its queue. `GetTask`, `SubscribeToTask`, and `CancelTask` find tasks in the agent's namespace alone, so the same message to the agents of two namespaces makes two tasks. Audit entries name the agent's namespace.
- **Library DAGs.** A publishing file whose `dag` is a library DAG is invalid, since a library DAG's runs cannot be queued: it answers HTTP 404, as a missing DAG does, and the server log and `dagu validate` say the DAG is a library DAG.
- **Agent Card.** The card's JSON-RPC URL is `public_url` + `/a2a/agents/{namespace}/{id}`, with the namespace's name as Dagu stores it, also for a card read at a path without `{namespace}`. The card is otherwise unchanged.
- **AI Catalog.** The catalog lists the agents of every namespace the caller may run, ordered by namespace name, then by agent ID, and each entry's URLs name the namespace. A namespace marked deleting, or whose stores are not open yet, is left out. A namespace whose publishing folder cannot be read is left out too, and the server logs why, so it does not hide the agents of other namespaces. Each request reads the publishing folder of each namespace the caller can see once, a few namespaces at a time.

## Failure Answers

| Case | Answer |
| --- | --- |
| No key, invalid key, or key without the `a2a` surface | HTTP 401 |
| Unknown, retired (card), deleted, or not permitted agent | HTTP 404 |
| Body over 1 MiB | HTTP 413 |
| Invalid message or params, or `messageId` reused with other params | `InvalidParamsError` |
| `taskId`, a new message to a retired agent or one the admission rules refuse, a subscription to a terminal task, or an unsupported method | `UnsupportedOperationError` |
| Unknown, foreign, or not permitted task | `TaskNotFoundError` |
| Cancel of a terminal task | `TaskNotCancelableError` |
| Store or queue failure | `InternalError` |

## Verification

- `internal/a2ainbound` tests: run-ID derivation, message validation, state mapping, output projection, endpoints, concurrent duplicates, unsupported methods, both streams, and tool progress.
- `internal/intg` `TestA2A*`: disabled routes, the credential matrix and its audit entries, the task lifecycle against real runs with the `contextId` a step reads and a replay after the run ended, closed admission, cancellation of queued and active runs, ownership with narrowed permissions, failed tasks, retirement and deletion, the body limit, concurrent duplicates, an agent of a namespace and its run there, one agent ID in two namespaces, a namespace the caller cannot see, and the AI Catalog of the namespaces a key can see.
- `conformance/spec111_a2a_agents`: against the binary, the endpoints, the credential matrix, the AI Catalog, the task lifecycle, both streams, the tool progress of a real ACP agent, retirement and deletion, two publishing files whose DAGs share a name, and a task that a second key of the same service account reads and cancels, also after the first key is deleted, while a key of another account gets `TaskNotFoundError`, the namespace endpoints and the paths without a namespace, a run in the agent's namespace, a namespace hidden from a key, the AI Catalog by namespace, and a library DAG that publishes nothing.
