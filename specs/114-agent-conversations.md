# Spec 114: Agent Conversations

## Status

Partially implemented. Chat steps of `chat.completion`, `agent.run`, and
`harness.run` run on the server's host, as [Chat steps](#chat-steps),
[States of a chat step](#states-of-a-chat-step),
[Turns of `chat.completion`](#turns-of-chatcompletion),
[Turns of `agent.run` and `harness.run`](#turns-of-agentrun-and-harnessrun),
[The approval gate](#the-approval-gate), and [Endpoints](#endpoints) state.
Named conversations, chat steps on workers, `harness.run` chat steps of
`codex`, and `ask_user` are not implemented; each adds its section here.

## Scope

This spec defines chat steps: steps that run an agent turn by turn and wait
for a person between turns. It covers the key that makes a step a chat step,
the states of a chat step, how a turn of `chat.completion` builds its
request, how a turn of an agent CLI continues the conversation that Dagu
keeps, the approval gate on a chat step, and the API endpoints that send a
message and end a chat.

The design and its reasons are in
[RFC 040](../rfcs/040-agent-conversations.md). The request, response, and
tool loop of `chat.completion` are in
[Spec 059](059-chat-completion.md). The approval gate is in
[Spec 031](031-human-task.md).

## Goal

A person can talk with an agent in a step, turn by turn, and decide when the
step is done. While the step waits for the person, no process of the run
runs.

## Terms

- **Chat step.** A step whose `with.chat` is `true`.
- **Turn.** One run of the step's agent on one prompt. In a
  `chat.completion` step, one answer of the model, tool calls included. In
  an `agent.run` or `harness.run` step, one run of the CLI.
- **Conversation.** The files in which an agent CLI keeps a session, which
  Dagu stores between the turns of an `agent.run` or `harness.run` chat
  step, and the record of each turn.
- **Message.** What a person sends to a waiting chat step. It is the prompt
  of the next turn.

## Behavior

### Chat steps

`with.chat: true` makes a `chat.completion`, `agent.run`, or `harness.run`
step a chat step.

```yaml
steps:
  - id: plan
    action: chat.completion
    output: PLAN
    with:
      provider: openai
      model: gpt-4o
      prompt: Propose a fix for issue ${params.ISSUE}.
      chat: true

  - id: implement
    depends: [plan]
    run: ./apply.sh "${PLAN}"
```

Rules:

- `chat` is a boolean. `false` and an absent key leave the step as it is.
- A chat step cannot be a `handler_on` step or a step in `foreach.steps`,
  and cannot have a `repeat_policy`.
- In `agent.run` and `harness.run`, `chat` is a key of Dagu, never an
  option of the CLI. It is not valid in DAG-level `harness` defaults or in a
  `fallback` entry.
- A chat step runs on the server's host, in every execution mode. A DAG with
  a chat step is not dispatched to a worker, even when the default execution
  mode is `distributed`. A DAG with a chat step and a `worker_selector` fails
  validation, as a DAG with an approval gate does. A call of such a DAG
  fails when it would run on a worker: with a `worker_selector`, bound to a
  worker node, or from a run on a worker. A chat step that a worker runs
  fails.

### States of a chat step

```text
start ─▶ turn (prompt) ─▶ waiting ─┬─ message ─▶ turn (message) ─▶ waiting
                                   └─ end ─────▶ succeeded
```

Rules:

- The step runs its first turn on its prompt.
- A turn that succeeds leaves the step `waiting`. The turn's reply is its
  stdout, and its outputs are those of the turn. The run becomes `waiting`
  when no other step runs, and its process exits, as for an approval gate.
  Steps that depend on the chat step do not start.
- A turn that fails fails the step, and its retry policy applies. A retry
  of a turn that answered a message answers the same message.
- Each attempt of a turn continues the step's stored messages. An attempt
  whose earlier messages cannot be read, or whose messages cannot be saved,
  fails as a failed turn does: its retry policy applies, and the step keeps
  the message it answers.
- A retry of the run or of the step continues the conversation: a retry of a
  turn that answered no message runs the step's prompt again after the
  step's messages.
- A message is stored in the step's status before the run resumes. The step
  becomes `not started` until the resumed run starts its turn, which
  answers the message. That turn's success leaves the step `waiting` again.
- Ending the chat succeeds the step with the outputs of its last turn, and
  the run resumes, so the steps that depend on it start. A step with an
  approval gate waits for its approval instead
  ([The approval gate](#the-approval-gate)).
- `timeout_sec` limits each turn. A waiting chat step waits until a person
  acts or the run is stopped.

### Turns of `chat.completion`

A `chat.completion` chat step keeps its messages as any `chat.completion`
step does (Spec 059): the step's messages are written when a turn succeeds,
and a later `chat.completion` step that depends on it inherits them.

Rules:

- The first turn sends the request that Spec 059 defines.
- A turn that answers a message sends the step's messages, then the message
  as a user message. The message is sent as written: its text is not
  evaluated for `${...}` references. The stored user message has
  `metadata.sentBy`, the name of the person who sent it.
- A `with.model` list keeps its fallback for each turn.
- The step's status does not hold its messages. `GET …/messages` serves
  them from the run's messages.

### Turns of `agent.run` and `harness.run`

An `agent.run` or `harness.run` chat step holds one conversation of its CLI.
Dagu keeps the conversation with the root DAG-run, in the files that the
CLI writes and a record of each turn. After a turn, no file of it stays
where the CLI wrote it, unless its removal fails or the host stops during
the turn; the next turn of the step on that host removes those files.

```text
start turn ─▶ place the files ─▶ CLI runs ─┬─ exits on its own ─▶ keep
                                           └─ timeout, stop, kill ─▶ keep nothing
                                                            ▼
                                       remove the files where the CLI wrote them
```

Rules:

- The provider needs a conversation adapter: `claude` or `codex` in
  `agent.run`, `claude` in `harness.run`. The adapter names the files of a
  session, where the CLI reads them, and the options that start or resume
  one.
- A turn starts only while no other turn of the conversation runs. A turn
  of the step that an ended process left active is replaced.
- Before the CLI runs, Dagu copies the files of the conversation, as the
  last kept turn left them, to the folder where the CLI reads them, owner
  only. The first turn starts a session, and each later turn resumes it.
  `agent.run` leaves out `--no-session-persistence` and `--ephemeral`;
  `harness.run` passes the options of the turn after its own arguments.
- A turn whose CLI exits on its own, with success or failure, is kept: Dagu
  stores what the CLI appended to each file and each file it rewrote, and
  the turn's record. A turn whose CLI Dagu ended keeps nothing, whatever its
  exit code: the step's timeout, a stop, or the stop of an `agent.run` CLI
  that did not reach its MCP servers. Nor does a CLI that a signal ended.
  A retry then runs from the last kept turn.
- A turn whose CLI wrote no file of its session, or whose files would pass
  `conversations.max_size` (256 MiB by default), keeps nothing and fails.
- After every turn, Dagu removes the files of the session from the folder
  of the CLI, and each folder that this leaves empty. A folder that the
  turn made for the files, such as `projects/` of a new config directory,
  goes too when it is empty at the end of the turn; one that was there
  before the turn stays.
  Dagu also removes the state that the CLI keeps of the session outside
  those files, which no turn keeps: for `claude`, the folders
  `session-env/<id>`, `file-history/<id>`, and `tasks/<id>` of its config
  directory. The transcript holds what a resumed session needs;
  `file-history` holds copies of the files that the agent edited, for an
  interactive rewind only. Dagu never follows a link. What a turn cannot
  remove, the next turn of the step on the host removes before its CLI
  starts. A state folder that a link holds is not removed.
- The record of a turn holds its prompt and its reply, masked with the
  run's secrets: the result text of `agent.run`, or the stdout of
  `harness.run` up to the step's output limit. It also holds the person
  who sent the message, the step, and the session ID.
- A message is the prompt of its turn as written: Dagu adds no list of
  skills to it, passes no `with.stdin` with it, and does not evaluate
  `${...}` in it. The step's prompt and its `with.stdin` go to the first
  turn and to a push-back turn.
- A `harness.run` turn checks its options again after references resolve,
  and fails with the `option_conflict` of the load.
- The CLI of a turn does not get a variable that, by its name, makes it
  select, fork, or move a session, such as
  `CLAUDE_CODE_RESUME_FROM_SESSION`. The list is best-effort: the CLIs do
  not document these variables, and the `env` block of a settings file of
  the CLI, such as `~/.claude/settings.json` or `.claude/settings*.json` of
  the working directory, can still set one.

### The approval gate

A chat step may have `approval:`. Its gate opens when the chat ends.

Rules:

- While the chat waits for a message, the step's `approve`, `reject`, and
  `push-back` endpoints fail with `400`.
- Ending the chat leaves the step `waiting` for its approval. A message to
  it then fails with `409`.
- Approving lets the steps that depend on it start. Rejecting ends the run,
  as for any step.
- A push-back runs a turn with the step's prompt and then the push-back's
  feedback, after the step's messages, and the chat then waits again for a
  message. In an `agent.run` or `harness.run` step, the turn continues the
  conversation, and its prompt does not name the stdout log of the earlier
  turn.

### Endpoints

| Endpoint | Purpose |
| --- | --- |
| `POST /dag-runs/{name}/{dagRunId}/steps/{stepName}/messages` | Send a message to a waiting chat step |
| `POST /dag-runs/{name}/{dagRunId}/steps/{stepName}/end-chat` | End the chat of a waiting chat step |
| `GET /dag-runs/{name}/{dagRunId}/steps/{stepName}/messages` | Read the step's messages |

A step of a sub DAG-run has the same endpoints under
`/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}`.

The body of a message is `{"message": "<text>"}`. A successful `POST`
answers `200` with `dagRunId`, `stepName`, and `resumed`, whether the run
resumed.

Rules:

- A `POST` needs the permission to run the DAG, and for a step of a sub
  DAG-run also the permission to run the root DAG-run, which it can resume.
  It writes an audit entry:
  `dag_step_chat_message` or `dag_step_chat_end`, prefixed with `sub_` for a
  step of a sub DAG-run. The entry of a message holds its size in bytes,
  not its text.
- A `POST` while the step does not wait for a message fails with `409`: the
  run is not `waiting`, a turn is pending or runs, or the chat has ended.
- A `POST` to a step that is not a chat step fails with `400`. So does a
  message that is empty or longer than 65,536 bytes.
- A run or step that does not exist answers `404`.
- `GET …/messages` serves the messages of a `chat.completion` step, as for
  any `chat.completion` step. For an `agent.run` or `harness.run` chat step,
  it serves each kept turn as a user message, its prompt, and an assistant
  message, its reply, each with `metadata.step`, the step that ran the turn.
  It never serves the files of a conversation.

In the run details, a chat step's `step` has `chat: true`. Its node has
`chat` once a person acted on it: `messagePending` while a message waits
for the turn that answers it, and `endedAt` and `endedBy` once the chat
ended. The node never holds the text of a message.

## Errors

`dagu validate` refuses:

| Case | Error |
| --- | --- |
| `chat` in a DAG-level `llm` block, with any value | `chat is not valid in a DAG-level llm block` |
| `conversation` in a `chat.completion` step or a DAG-level `llm` block | `conversation is not valid in a chat.completion step` |
| `output_schema` on a chat step | `output_schema is not valid in a chat step` |
| `repeat_policy` on a chat step | `repeat_policy is not valid in a chat step` |
| A chat step in `handler_on` | `chat steps cannot be used in handler_on.<handler>` |
| A chat step in `foreach.steps` | `chat steps cannot be used inside foreach.steps` |
| A DAG with a chat step and a `worker_selector` | `DAG with chat steps cannot be dispatched to workers` |
| `chat` in DAG-level `harness` defaults | `chat is not valid in DAG-level harness defaults` |
| `chat` in a `fallback` entry | `declare chat on the step itself` |
| A provider with no conversation adapter | `the provider "<name>" cannot hold a conversation in <action>; use ...` |
| `session` or `fallback` on an `agent.run` or `harness.run` chat step | `<key> is not valid in a chat step` |
| A `harness.run` chat step option or `args` option that selects, forks, or turns off a session | `option_conflict: option "<key>" can select, fork, or turn off a session ...` |
| A short option in `args` of a `harness.run` chat step that Dagu cannot tell apart | `option_conflict: Dagu cannot tell whether the short option "<option>" ...` |
| An option value of a `harness.run` chat step that starts with `-` | `option_conflict: a value of option "<key>" starts with "-" ...` |
| A variable in `env` or DAG `env` that makes the CLI select, fork, or move a session | `the variable <name> can make the CLI select, fork, or move a session ...` |
| A `harness.run` chat step in a container | `a harness.run chat step cannot run in a container` |

## Examples

A plan agreed with a person, then approved:

```yaml
steps:
  - id: plan
    action: chat.completion
    output: PLAN
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Propose a plan.
      chat: true
    approval:
      prompt: Proceed with this plan?
      input: [FEEDBACK]

  - id: record
    depends: [plan]
    run: printf '%s\n' "${PLAN}"
```

```sh
curl -X POST "$DAGU/api/v1/dag-runs/plan/$RUN_ID/steps/plan/messages" \
  -H 'Content-Type: application/json' -d '{"message": "Take plan B."}'
curl -X POST "$DAGU/api/v1/dag-runs/plan/$RUN_ID/steps/plan/end-chat"
curl -X POST "$DAGU/api/v1/dag-runs/plan/$RUN_ID/steps/plan/approve" \
  -H 'Content-Type: application/json' -d '{}'
```
