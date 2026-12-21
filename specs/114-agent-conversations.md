# Spec 114: Agent Conversations

## Status

Partially implemented. Chat steps of `chat.completion` run on the server's
host, as [Chat steps](#chat-steps), [States of a chat step](#states-of-a-chat-step),
[Turns of `chat.completion`](#turns-of-chatcompletion),
[The approval gate](#the-approval-gate), [Endpoints](#endpoints), and
[`dagu chat`](#dagu-chat) state.
Chat steps of `agent.run` and `harness.run`, conversations, chat steps on
workers, and `ask_user` are not implemented; each adds its section here.

## Scope

This spec defines chat steps: steps that run an agent turn by turn and wait
for a person between turns. It covers the key that makes a step a chat step,
the states of a chat step, how a turn of `chat.completion` builds its
request, the approval gate on a chat step, and the API endpoints and the
`dagu chat` commands that send a message and end a chat.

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
  `chat.completion` step, one answer of the model, tool calls included.
- **Message.** What a person sends to a waiting chat step. It is the prompt
  of the next turn.

## Behavior

### Chat steps

`with.chat: true` makes a `chat.completion` step a chat step.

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
  message.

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
- `GET …/messages` serves the messages of the step, as for any
  `chat.completion` step.

In the run details, a chat step's `step` has `chat: true`. Its node has
`chat` once a person acted on it: `messagePending` while a message waits
for the turn that answers it, and `endedAt` and `endedBy` once the chat
ended. The node never holds the text of a message.

### `dagu chat`

```sh
dagu chat show --run-id <id> [--sub-run-id <id>] --step <step> <dag>
dagu chat send --run-id <id> [--sub-run-id <id>] --step <step> <dag> "<message>"
dagu chat end  --run-id <id> [--sub-run-id <id>] --step <step> <dag>
```

`<dag>` is a DAG name or the path of its file, and names the DAG of the
DAG-run of `--run-id`. With `--sub-run-id`, the step is in that sub DAG-run of
the DAG-run of `--run-id`, and `<dag>` still names the root DAG, not the
DAG of the sub DAG-run. The commands read and change the runs on the host
where they run; no server is needed.

Rules:

- `show` prints the messages of the step that a person or the agent wrote,
  as stored and so masked, each as `<role>:` and its text, then the state of
  the step: `Step <step> waits for a message.`, `The chat of step <step>
  has ended.`, or `Step <step> is <status>.`
- `send` and `end` accept and refuse what the `POST` endpoints accept and
  refuse, with the same reasons, and write the same audit entries when
  audit logging is enabled, as the local OS user. The entry is written when
  the action is applied, not when the resumed run ends.
- When the run resumes, `send` and `end` run its retry in the foreground
  until the run waits again or finishes. `send` then prints the reply of the
  turn it ran and the state of the step. A root DAG-run whose queue is
  configured, or that runs on a worker, is queued for resume instead, and
  the command says so. A resume that must run on a worker and cannot be
  queued, such as a sub DAG-run or a root that resumes through the step
  that calls one, is refused and leaves the step as it was.
- The run of a library DAG is named by the path of its file, and its
  resume runs in the library's stores. A resume of it that would be queued
  is refused and leaves the step as it was, as `dagu retry` refuses it: no
  scheduler reads the queues of library DAGs.
- A resumed sub DAG-run whose chat ended, with no step waiting, resumes with
  the root DAG-run that waits on it, so that the root takes its outcome.
- A retry that fails before it starts the run leaves the step waiting for a
  message, as it was, and the command fails.
- A resumed run that fails, as `dagu retry` reports it, fails the command
  after it prints the state of the step. Otherwise the command exits with
  status 0, also when the run waits again.
- The commands work in the local context only.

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

The same chat from the shell:

```sh
$ dagu chat send --run-id "$RUN_ID" --step plan plan "Take plan B."
assistant:
Plan B: ...

Step plan waits for a message.
$ dagu chat end --run-id "$RUN_ID" --step plan plan
Ended the chat of step plan; DAG-run remains waiting.
```
