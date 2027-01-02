# Spec 114: Agent Conversations

An agent conversation lets a person talk with an AI agent inside a workflow step. The agent works on a
task and replies. The step then waits, without a running process, until the person answers. The agent goes
on from there and knows everything that was said before.

## Scope

This spec defines:

- chat steps, which wait for a person after every reply of the agent
- steps whose agent asks a person only when it needs to
- conversations that several steps share
- when a run takes a message, also in child runs and on workers
- what Dagu keeps of a conversation, and what happens after a crash
- how a run takes an answer to a managed OpenCode session, which is not a chat but waits in the same way
- the API endpoints and the command `dagu chat`

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `chat.completion`, which calls a model with no agent program | [Spec 059](059-chat-completion.md) |
| `agent.run`, which runs a coding agent with settings that Dagu controls | [Spec 091](091-agent-node.md) |
| `harness.run`, which runs an agent with options that the author writes | [Spec 067](067-harness.md) |
| Human tasks, which ask a person for input without an agent | [Spec 031](031-human-task.md) |
| The tool `ask_user` in a DAG with `type: agent` | [Spec 032](032-agent-dag.md) |
| Reading and answering a chat as an MCP client | [Spec 021](021-mcp-read-tool.md#waiting-chat-steps), [Spec 036](036-mcp-execute-tool.md#chat-steps) |

## Goal

Good work with an agent often takes a few rounds. A person asks for a plan, corrects it, and only then wants
it carried out. An ordinary agent step gets one prompt and ends, so nobody can answer it.

In this workflow, a person agrees on a fix with the agent before the next step uses it:

```yaml
params:
  - ISSUE: "4711"

steps:
  - id: plan
    action: agent.run
    output: PLAN
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Propose a fix for issue ${params.ISSUE}.
      chat: true

  - id: save
    depends: [plan]
    env:
      - PLAN_TEXT: ${PLAN}
    run: printf '%s\n' "$PLAN_TEXT" > plan.md
```

1. The agent proposes a fix. The step `plan` waits, and the process of the run ends.
2. A person writes "Use the smaller fix". The run resumes, and the agent changes its proposal. The step waits
   again. The person can repeat this as often as they like.
3. The person ends the chat. The last reply becomes `PLAN`, and the step `save` starts.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Child run**: a run that a step of another run starts. That step is its **call step**.
- **Root run**: the run at the top, which no step started.
- **Agent CLI**: a coding agent that runs as a command-line program, such as Claude Code or Codex.
- **Provider**: the agent that a step names in the key `provider`, such as `claude` or `codex`.
- **Turn**: the work of the agent on one prompt, up to its reply. It includes the tools that the agent calls.
- **Message**: what a person sends to a waiting step. It is the prompt of the next turn.
- **Conversation**: all turns so far, which the agent remembers in the next turn.
- **Chat step**: a step with `chat: true`.
- **`ask_user` step**: a step with `ask_user: true`.
- **Approval gate**: the step key `approval`. After the work of the step, the run waits until a person approves
  or rejects the result, or pushes it back with feedback.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator
  is the Dagu process that sends runs to the workers.
- **Scheduler**: the Dagu process that starts scheduled and queued runs.

## Chat steps

`chat: true` in the `with` of a step makes it a chat step. It works with `chat.completion`, `agent.run` and
`harness.run`. [Supported providers and keys](#supported-providers-and-keys) lists the providers, and the keys that
it cannot have.

```text
prompt ─▶ turn ─▶ waits ─┬─ message ─▶ turn ─▶ waits ─▶ ...
                         └─ end ─────▶ the next steps start
```

### States of a chat step

| State | Status of the step | What a person can do |
| --- | --- | --- |
| The agent works on a turn. | `running` | Read the earlier messages, or stop the run |
| The step waits for a message. | `waiting` | Send a message, or end the chat |
| A message is stored, but its turn has not started. | `not_started` | Wait, or stop the run |
| The chat has ended, and an [approval gate](#approval-after-a-chat) waits. | `waiting` | Approve, reject or push back, or send a message |
| The chat has ended. | `succeeded` | Read the messages |
| The first turn failed, and no retry is left. | `failed` | Retry the run |

- The first turn runs on the prompt of the step. Each message starts one more turn.
- A step that depends on the chat step starts only after the chat has ended. Other steps go on.
- When only waiting steps are left, the run gets the status `waiting` and its process ends. It then uses no
  slot of a queue or a worker.
- A step waits without a time limit, until a person acts or the run is stopped.

### Taking part in a chat

A person can use any of these:

- the web UI. The page of the run shows the conversation, a field for the next message and a button that
  ends the chat.
- the command [`dagu chat`](#dagu-chat)
- the [API](#api)
- an MCP client

These rules hold for each of them:

- **The agent gets the message as written.** Dagu does not replace a reference such as `${PLAN}` in it, and does
  not send `stdin` of the step again.
- **A step takes one message at a time.** It refuses a message while the agent works. It does not store the
  message for later, because it would answer a reply that its sender has not read.
- **A message can have up to 65,536 bytes.** An empty one is refused.

### Result of a chat

The stdout and the outputs of the step are those of its last turn. So a person who ends the chat accepts the
last reply. Each new turn replaces the result of the turn before.

### Time limit, failure and retry

- `timeout_sec` limits each turn. The time that the step waits for a person does not count.
- When a turn fails, `retry_policy` applies first. A new attempt answers the same message. As for any step, a turn
  that exceeds `timeout_sec` is retried only with
  [`on_timeout: true`](013-step-run.md#retrying-a-step-that-timed-out). A turn whose prompt an
  [ACP agent](#acp-agents) may have seen is never retried, because Dagu never sends such a prompt again by itself.
- A failed turn that answers a message or a push-back does not end the chat. When no retry follows, the step waits
  again with the error, and no failure alert is sent. The person can send a message, or end the chat with its last
  reply.
- A first turn that fails fails the step, because no person has joined yet. The chat waits only when an ACP agent may
  have seen the prompt.
- Stopping the whole run ends the step, also during a turn.
- A turn also fails when Dagu cannot load the conversation or save the reply. So an agent never answers
  without the earlier messages.
- A person can retry a run that failed or was stopped during a turn. The conversation goes on: the turn runs
  again on its message, or on the prompt of the step when it had no message. A chat with an ACP agent runs only
  a turn that the agent cannot have seen, and otherwise waits for a message.
- A chat that waited for a message when the run was stopped waits again after a retry of the run or of the step, as
  its last turn left it. The agent gets no prompt. A message whose turn failed is not sent again. A retry of an
  earlier step with its later steps starts the chat over, with the prompt of the step.
- A failed turn leaves the logs and the outputs of the last reply as the result of the chat. They stay when the run
  is stopped, during the turn or after it, and a person retries it. A chat without a reply cannot end: before the
  first one, and after a push-back until the agent has answered it. [On a worker](#chat-steps-on-workers), the logs
  can differ.

[What an unfinished turn leaves behind](#what-an-unfinished-turn-leaves-behind) tells what the agent remembers
in the new attempt.

### Approval after a chat

Ending a chat means that the person is done talking. It does not approve the result. A step that needs both
has `approval` too:

```yaml
steps:
  - id: plan
    action: chat.completion
    output: PLAN
    with:
      provider: openai
      model: gpt-4o
      prompt: Propose a plan for the database migration.
      chat: true
    approval:
      prompt: Proceed with this plan?
      input: [FEEDBACK]
```

The approval gate opens when the chat ends:

| Action | While the chat waits for a message | While the approval gate waits |
| --- | --- | --- |
| Send a message | The next turn runs. | The chat opens again, and the next turn runs. |
| End the chat | The approval gate opens. | Refused |
| Approve | Refused | The step succeeds, and the next steps start. |
| Reject | Refused | The run ends, as for any step. |
| Push back | Refused | A turn runs on the prompt of the step, followed by the feedback. Then the chat waits for a message again. |

An approved step takes no more messages.

## Steps that ask the person

Some tasks need a person only now and then. `ask_user: true` gives the agent the tool `ask_user`, with which it
asks a question. The step waits only after a turn in which the agent asked one:

```yaml
working_dir: ./repo
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Fix the failing test. Ask me when the expected behavior is unclear.
      tools:
        builtin: { read: true, search: true, edit: true }
      ask_user: true
```

| In its turn, the agent | What the step does |
| --- | --- |
| asked a question | It waits. The answer of the person is the prompt of the next turn. |
| asked nothing | The conversation ends. The step succeeds with the outputs of this turn, or its approval gate opens. |

Everything in [Chat steps](#chat-steps) also holds for an `ask_user` step. These rules are its own:

- A question ends the turn. When the agent asks several questions in one turn, the person sees all of them, in
  order.
- The person can end the conversation without an answer. The step then succeeds with the outputs of its last
  turn.
- In a `chat.completion` step, the stdout of a turn that asked is the question. With an agent CLI, the stdout
  stays what the agent printed, and the conversation shows the question.
- An agent CLI that ends without ever connecting to the tool fails the step, because it could not ask.

In `harness.run`, the tool reaches the agent as an MCP server of Dagu. So the rules for
[MCP servers](067-harness.md#mcp-servers) hold, also for a step without `mcp_servers`. The agent sees none of
the MCP servers of its own setup.

## Conversations across steps

`conversation` gives a conversation a name. Every `agent.run` and `harness.run` step with the same name goes on
with it. So a later step knows what a person and an earlier step agreed on:

```yaml
working_dir: ./repo
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Propose a fix for the failing login test. Change no files yet.
      tools:
        builtin: { read: true, search: true }
      chat: true
      conversation: login-fix

  - id: implement
    action: agent.run
    depends: [plan]
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Implement the plan that we agreed on.
      tools:
        builtin: { read: true, search: true, edit: true }
      conversation: login-fix
```

`implement` has neither `chat` nor `ask_user`. It runs one turn and ends, like any agent step.

- The name has 1 to 64 letters, digits, `_`, `.` or `-`. It cannot contain a reference.
- The name belongs to the root run. A step of a child run that uses the name goes on with the same
  conversation. Two root runs never share one.
- A chat step or an `ask_user` step without `conversation` has a conversation of its own.
- A push-back of an approval gate goes on with the conversation. The turn runs on the prompt of the step,
  followed by the feedback.
- The API and `dagu chat show` return the whole conversation for each of its steps. Every message names the
  step that ran the turn.

### Order of the turns

A conversation runs one turn at a time.

**In one DAG,** all steps of a conversation use the same provider, and their dependencies put them in an order.
Two steps that could run at the same time are a validation error. A dependency comes from `depends` or from a
reference to the output of another step, directly or through steps between them.

**In different runs under one root,** Dagu cannot check the order when it loads the DAG. So a turn waits until
the turn of the other run has ended. Meanwhile:

- the step is `running`, and its log says that it waits
- the time counts toward `timeout_sec`
- a stop of the step ends the wait at once

When several turns wait, any of them can be the next. A turn whose process died does not block the others.

## Supported providers and keys

| Action | `chat` | `ask_user` | `conversation` |
| --- | --- | --- | --- |
| `chat.completion` | Any provider | Any provider | Not available |
| `agent.run` | `claude`, `codex`, or an ACP agent | `claude` or `codex` | `claude`, `codex`, or an ACP agent |
| `harness.run` | `claude`, or an ACP agent | `claude` | `claude`, or an ACP agent |

An ACP agent of `harnesses` works with `chat` and `conversation`, but not with
`ask_user`, `output_schema`, `session` or `fallback`. See [ACP agents](#acp-agents).

In `harness.run`, the provider must be a literal name, not a reference.

These places are validation errors for a step with any of the three keys:

- a handler of `handler_on`
- the body of a `foreach` step
- for `harness.run`, a container, set by `container` on the step or on the DAG. A remote ACP agent ignores the
  `container` of the DAG.

A [sandbox](117-sandbox.md#agents) works.

These combinations are validation errors too:

| Key | Where it is an error |
| --- | --- |
| `chat` with `ask_user` | On one step |
| `output_schema`, `repeat_policy` | On a chat step or an `ask_user` step. A step that has only `conversation` can use both. |
| `fallback`, `session` | On an `agent.run` or `harness.run` step with any of the three keys. A `chat.completion` step can still list several models, and tries them in each turn. |
| `chat`, `ask_user`, `conversation` | In the DAG-level block `llm` or `harness`, or in an entry of `fallback` |

**Options that change the session.** An agent CLI keeps a conversation as a session, and Dagu decides which
session a turn uses. These are validation errors:

- an option of `harness.run` that selects, copies, moves or turns off a session, such as `--resume`,
  `--continue` or `--worktree`
- an option of `harness.run` that makes the CLI read its prompt in another format than text
- a short option in `args` of `harness.run`, such as `-r`, when Dagu cannot tell what it means. Write the long
  form.
- an option value of `harness.run` that starts with `-`
- a variable in `env` of the step or the DAG that makes the CLI use another session

Dagu checks the options again when a turn starts, after it has replaced the references in them. The error
contains `option_conflict`.

## ACP agents

An ACP agent keeps its own session. Dagu keeps a reference to it in the head of the conversation, bound to the
provider, the endpoint or command, the working directory and the host that owns it. The user, the query and the
headers of an endpoint are not part of it, because they can hold a credential that changes, nor are the options of a
step, such as its model. Dagu never shows the session ID in outputs, errors or messages, and masks it in the logs once
the agent has told it.

- The first turn calls `session/new`, and each later turn, in a new process (a new connection for an HTTP or
  WebSocket agent), `session/load`. The agent must advertise `loadSession`, which Dagu checks before the first
  prompt.
- A turn with another provider, endpoint or command, working directory or owner fails and names the part that
  differs. A changed credential does not matter.
- Dagu stores a mark before it sends `session/prompt`, and clears it when the turn ends with `end_turn`. A turn that
  failed, timed out or was stopped after the mark leaves it, and Dagu never sends that prompt again by itself. The
  chat waits with the error, also after a retry of the run, and a message from a person continues the same session.
  Dagu decides this before it starts the agent, so it does not matter whether the agent still works.
  A person who stops the run ends the step as aborted, and it does not wait; if the agent ignores the cancellation
  until the step's `timeout_sec` expires, the step ends as failed instead.
- Dagu stores a receipt in place of the mark when the turn ends with `end_turn`, and removes it once the status of the
  run holds the end of the step. When the process of the run died in between, or a stop ended the step as aborted after
  the answer, the next attempt ends the step with that answer: its stdout, what the step wrote to `DAGU_OUTPUT_FILE`,
  and `session_id`. The agent does not start, also when a person asked for the retry. The receipt stands only for the
  prompt of its turn, so another message or a push-back goes to the agent.
- The prompt of a step can change before a retry, as when an earlier step has run again with another output. The kept
  answer is none to the new prompt, so Dagu does not restore it, and only a person decides what follows. The path of
  `DAGU_OUTPUT_FILE` in a prompt is new in each attempt and does not count as a change.
- Dagu restores an answer only as it was. It cannot when the reply is larger than 1 MiB, when the outputs are larger
  than 64 KiB or not valid UTF-8, or when one of them holds a value that Dagu masks. Such a prompt is handled like one
  that the agent may have seen: only a person decides what follows.
- A step that is no chat step fails, and only a person can send its prompt again, by a retry of the step or the run,
  or of a run that called it. This also holds when the process of the run died during the turn. A retry by
  `retry_policy` fails without sending the prompt, and so does a run that goes on after a person answered another
  step.
- Each step of the conversation has a mark of its own, which only a later turn of that step clears. The mark stops
  only the prompt that it stands for. A person can end a chat whose last message the agent may have seen. A later
  step of the conversation then sends its own prompt in the same session, a push-back sends the prompt of the
  step with its feedback, and a chat that starts over sends the prompt of the step.
- A turn that failed before its prompt leaves nothing behind, and can run again.
- When the agent cannot load the session, the error gives its reason. Dagu does not replace a lost session.
- A turn that exceeds `timeout_sec` sends `session/cancel` and waits up to `max_clean_up_time_sec` before it ends
  the agent.
- A conversation with an ACP agent runs on the host of the server. On a worker, or in a sandbox, it is refused,
  and so is a step on a worker that would continue it with an agent CLI.

## When a run takes an action

An action is a message or the end of a chat. What happens depends on the status of the run:

| Status of the run | What happens |
| --- | --- |
| `waiting` | The run resumes. |
| `running`, because other steps still work | The run takes the action at once. The turn, or the steps after the chat, run beside the other steps, within the limits of the run. |
| `queued` | Dagu waits up to seven seconds for the run to start, and then refuses the action. |
| Ended | Refused |

A refused action changes nothing.

A run that resumes starts a new process.
[Spec 031](031-human-task.md#what-a-continued-run-does-again) tells what such a run does again, for example that
it checks the preconditions of the DAG.

Two kinds of runs take an action only while they are `waiting`:

- a run of a DAG with `type: agent`
- a run on a worker, when the worker or a coordinator has an older version of Dagu that cannot take it earlier

### Chats in child runs

A step in a child run can wait for a person too. Its call step and the root run then wait with it:

```text
root run     waiting ── message ──▶ running ────────────▶ waiting, or goes on
child run    waiting ─────────────▶ running (the turn) ─▶ waiting, or ended
```

- An action in the child run resumes the root run and every run between them. When the child run waits again,
  they wait again. When it ends, its call step gets the result, and the root run goes on or fails.
- Other child runs keep their state. The root run waits until all of them have ended.
- While the root run works on other steps, a waiting child run takes an action at once, as the root run does.
- An approval, a rejection and a push-back in a child run follow the same rules.
- A child run that `dag.enqueue` started is independent. It resumes alone.

**Refusal while the root run runs.** A child run that waits cannot take an action while its root run is
`running` in these cases. Try again when the root run is `waiting`:

- A step on the way to the child run repeats or has `nodes`.
- An agent or a handler started the child run.

**Changes between turns.** Each time that a child run resumes, its call step checks its preconditions again. One
that is no longer met skips the step. The steps of the child run follow the current DAG file, but a step that
was added after the child run started does not run.

## What Dagu keeps

Dagu keeps the conversation with the root run, on the host that stores the runs. It deletes the conversation
together with the run.

- **`chat.completion`:** Dagu keeps the messages. A later `chat.completion` step that depends on the chat step
  gets them too, as after any such step. The text of `files` stays in the messages, but images go only with the
  first request ([Spec 059](059-chat-completion.md#files)).
- **An agent CLI:** Dagu keeps the prompt and the reply of each turn, and the session files of the CLI. It puts
  the files where the CLI reads them before a turn, and removes them after it. So a person who uses the same CLI
  on the host does not find the session there. A relative `CLAUDE_CONFIG_DIR` starts at the working
  directory of the CLI.

A conversation holds what was said and done. It does not hold the files that the agent changed in the project.
They stay where the agent wrote them.

### What an unfinished turn leaves behind

| How the turn ended | What the agent remembers in the next attempt |
| --- | --- |
| The turn of a `chat.completion` step failed or was stopped. | Nothing of the turn |
| The agent CLI failed by itself. | The turn, up to the failure |
| The agent CLI reached `timeout_sec`, was stopped or was killed. | Nothing of the turn |

In every case, other effects of the turn stay, such as changed files or a pushed branch. A new attempt can do
the same work again. When the agent changes something outside Dagu, write the prompt so that a repeated turn
does no harm.

### Size limit

The session files of one conversation can have up to `conversations.max_size` bytes in total, 256 MiB by
default. A turn that would exceed the limit fails, and Dagu does not keep it. For a turn on a worker, the
setting of the coordinator applies.

### Secrets

- A person sees every message with the secrets of the run masked.
- The session files stay as the CLI wrote them, because it cannot continue from changed files. They can hold a
  secret in plain text. No API returns them.
- A run masks its own secrets and those of the runs above it. So a secret that only a child run declares can
  appear in turns that other runs add to the same conversation.

## Chat steps on workers

Chat steps, `ask_user` steps and steps with `conversation` also run on workers. The conversation stays on the
host of the coordinator, and a worker keeps no part of it after a turn.

- Any suitable worker can run the next turn, and each step of a conversation can run on another one.
- The working directory does not move with the conversation. On another worker, the agent remembers its edits,
  but the files do not have them. When later turns need the files, keep all turns on one worker with a fixed
  `working_dir`, or let the agent push its work.
- The coordinator keeps one stdout and one stderr log for all turns that a step runs in an attempt of the run. What
  a failed turn wrote to a log replaces what the last reply wrote there. The messages and the outputs stay those of
  the last reply.

### Waiting for a worker

A person can act while no suitable worker is up. Dagu stores the action, and the run waits for a worker:

- The response of the API and the output of `dagu chat` name the labels of the missing worker.
- A root run that resumes by itself is `queued`. When the step is in a child run, the child run and the runs
  above it stay `waiting`.
- The turn starts within seconds after a suitable worker has started.
- The wait sends no notification, and does not run `handler_on.wait` again.
- A stop of the run ends the wait.

Only the scheduler can resume such a run. Dagu refuses the action and stores nothing when:

- no scheduler runs
- the run is one that no scheduler resumes: a run of a [library DAG](102-namespaces.md#runs-of-library-dags), or a
  child run whose root run has ended

An approval and a rejection are the exception. Dagu keeps them in these cases too.

The last suitable worker can also stop just before it takes the run. A child run then waits for another worker
for `coordinator.worker_wait_timeout`, two minutes by default. After that, it is `waiting` again, and the turn
starts when a worker is up. The action is not lost.

### Workers of an older version

A run with one of these steps goes only to a worker that supports them. When the matching workers are too old:

- A queued run stays in the queue. Its status tells to upgrade the workers.
- A run that starts directly waits for `coordinator.worker_wait_timeout`, and then fails with this error:

```text
no worker runs chat steps: upgrade the matching workers
```

A worker can support chat steps, but be too old to continue a child run that waits. The run then fails. It does
not start the child run again from its first step.

## After a crash

A step that waits has no process, so a restart of Dagu does not affect it. A crash matters in two moments.

### A crash during a turn

When the process, the host or the worker of a turn dies, the turn counts as killed. The run fails, as any run
that loses its process or its worker. A retry runs the turn again on the same message.

The session files of the turn can stay in the folders of the CLI on that host. Dagu removes them when it next
starts or runs a DAG there. It recognizes its host by the host name. So a container that keeps these folders in
a volume needs a fixed host name, or the files stay.

### Interrupted resume

The Dagu server or `dagu chat` can die after it has stored an action, but before the run resumes. The scheduler
then resumes the run:

- It starts after about one minute.
- When the resume fails, it tries again, with longer and longer waits. After six failures, it gives up and logs an
  error. The action stays stored, and a person can continue the run with `dagu retry`.
- An action never resumes its run twice.
- It does the same after an approval, a push-back, a rejection in a child run, the release of a
  [held step](118-step-hold.md), and an answer to a
  [managed OpenCode session](#questions-of-a-managed-opencode-session).

Without a scheduler, and for a run of a library DAG, a person continues the run with `dagu retry`. For a child
run, the command needs `--sub-run-id` and `--step`, the step to run.

## Questions of a managed OpenCode session

A [managed OpenCode session](067-harness.md#managed-opencode) is not a chat step, but its agent can also ask a
person a question, or ask for a permission. The run takes the answer as it takes a message, also in a child run
and while other steps work. These rules are different:

- **The session is on one host.** Only the host or the worker that started the session can continue it. While
  the root run works on another host, the answer is refused. Try again when the root run is `waiting`.
- **A session can get lost,** for example when Dagu has started another OpenCode server since the question. An
  answer is then refused, and the step keeps waiting. On a worker, the step can take the answer and fail
  instead.
- **A person can restart a lost session.** The step then runs again from its prompt, in a new session. A step
  that has ended can restart only when its run and the root run are not `running`.
- **A question takes one answer.** A second one is refused.
- A child run whose root run has ended still takes an answer or a restart, and resumes alone.

## API

| Endpoint | Purpose |
| --- | --- |
| `POST /dag-runs/{name}/{dagRunId}/steps/{stepName}/messages` | Send a message |
| `POST /dag-runs/{name}/{dagRunId}/steps/{stepName}/end-chat` | End the chat |
| `GET /dag-runs/{name}/{dagRunId}/steps/{stepName}/messages` | Read the messages |

For a step of a child run, the path is
`/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/...`, where `name` and `dagRunId` name
the root run. All endpoints work for `ask_user` steps too. The `GET` endpoint also works for a step that has only
`conversation`.

### Sending a message and ending a chat

```sh
curl -X POST "$DAGU/api/v1/dag-runs/plan/$RUN_ID/steps/plan/messages" \
  -H 'Content-Type: application/json' -d '{"message": "Take plan B."}'

# Later, when the step waits again:
curl -X POST "$DAGU/api/v1/dag-runs/plan/$RUN_ID/steps/plan/end-chat"
```

A `POST` that succeeds returns `200` with these fields:

| Field | Meaning |
| --- | --- |
| `dagRunId`, `stepName` | The run and the step that took the action |
| `resumed` | Whether the run goes on because of the action. It is `false` when the run still waits, for example for an approval. |
| `workerWait` | Only while the run [waits for a worker](#waiting-for-a-worker): the reason, and the labels of the worker |

A `POST` needs the permission to run the DAG. For a step of a child run, it also needs the permission to run the
DAG of the root run. The errors are:

| Status | Cause |
| --- | --- |
| `400` | The step is neither a chat step nor an `ask_user` step, or the message is empty or too long. |
| `404` | The run or the step does not exist. |
| `409` | The step does not wait for a message, or the run cannot take the action now. The error gives the reason. |
| `503` | Only a scheduler can resume the run, and none is running. This is so when the queue of the run is configured, or the worker that it needs is not up. Nothing changed. |
| `504` | A running run did not answer within seven seconds. It can still take the action, so read the state of the step before you try again. |

Each action writes an audit entry, `dag_step_chat_message` or `dag_step_chat_end`. For a step of a child run, the
name starts with `sub_`. The entry has the size of the message, not its text.

### Reading a conversation

For a `chat.completion` step, `GET` returns its messages, as for any `chat.completion` step. For an agent CLI, it
returns two messages for each turn: the prompt with the role `user`, and the reply with the role `assistant`.
The metadata of a message can have:

- `step`: the step that ran the turn, for an agent CLI
- `sentBy`: the name of the person who sent the message

The reply of a `harness.run` step is its stdout, up to `max_output_size`. When the agent asked a question, the
reply is the question.

The details of a run show the state of the chat of each step, but never the text of a message:

| Field | Meaning |
| --- | --- |
| `step.chat`, `step.askUser` | `true` for a chat step, and for an `ask_user` step |
| `chat.messagePending` | A message waits for the turn that answers it. |
| `chat.endedAt` | The time when the conversation ended |
| `chat.endedBy` | The person who ended it. It is missing when the agent of an `ask_user` step ended it. |

## `dagu chat`

The command talks with a step from the shell. It reads and changes the runs on its own host, so no server has to
run. It does not work with a remote context.

```sh
dagu chat show --run-id <id> [--sub-run-id <id>] --step <step> <dag>
dagu chat send --run-id <id> [--sub-run-id <id>] --step <step> <dag> "<message>"
dagu chat end  --run-id <id> [--sub-run-id <id>] --step <step> <dag>
```

`<dag>` is the name or the file of the DAG of the root run, and `--run-id` is the ID of the root run.
`--sub-run-id` selects a child run that has the step. A run of a
[library DAG](102-namespaces.md#runs-of-library-dags) needs the file.

A chat can look like this:

```text
$ dagu chat send --run-id "$RUN_ID" --step plan plan "Take plan B."
assistant:
Plan B: ...

Step plan waits for a message.
$ dagu chat end --run-id "$RUN_ID" --step plan plan
Ended the chat of step plan; DAG-run resumed.
```

- `show` prints the messages of the person and the agent, and then the state of the step. It leaves out system
  messages and tool results, which the `GET` endpoint also returns.
- `send` and `end` accept and refuse the same actions as the `POST` endpoints. They write the same audit entries
  for the local user, when audit logging is on.

**Who runs the next turn.** This decides whether `send` can print the reply:

| Case | What `send` and `end` do |
| --- | --- |
| The run is `waiting`, and the cases below do not apply. | They resume the run in the foreground, until it waits again or ends. `send` then prints the reply. |
| The run is `running`. | The run takes the action. The command returns at once, without the reply. |
| The step is in the root run and the queue of the run is configured, or the run needs a worker. | They leave the run to the scheduler, and say so. When no scheduler runs, they refuse the action. |
| The step is in a child run, and only one certain worker can run the turn. | They refuse the action. Use the web UI or the API. |

A run of a library DAG cannot go through a queue, so an action that would need one is refused.

**Exit status.** The command exits with 0 also when the run waits again. It fails when the action is refused, or
when the resumed run fails. When the run could not start at all, the step still waits for a message, as before.
`send` also fails when its turn failed and the step waits again: it prints the error in place of a reply. `show`
prints that error after the messages.
