# RFC 040: Agent Conversations

- **Status:** Accepted
- **Date:** 2026-12-19
- **Builds on:** Spec 091 (`agent.run`), Spec 067 (`harness.run`), Spec 059
  (`chat.completion`), Spec 093 (model connections and adapters), and
  Spec 031 (human tasks)
- **Used by:** [RFC 039](039-sandboxed-steps.md) (sandboxed steps)
- **Affected areas:** `spec` (`with.chat` and `with.conversation`), `ir`
  (conversation records), `persis` (conversation storage), `runtime` (turns,
  waiting, retry), `agentcli` (provider conversations),
  `runtime/builtin/agent`, `runtime/builtin/harness`,
  `runtime/builtin/chat`, `service/worker`,
  `service/coordinator`, `proto`, `api/v1`, `ui`, `specs`, `conformance`,
  and `docs`

## Summary

Let a person talk with an agent inside a workflow. A chat step runs the
agent on its prompt, shows the reply, and waits. The person answers, and the
agent continues the same conversation. When the person ends the chat, the
step succeeds with the agent's last reply, and the workflow moves on.

Steps that name the same conversation continue it, so a later step works
with what the person and the agent agreed on. A `chat.completion` step can
be a chat step too, with the messages that Dagu already keeps for it.

The agent never waits inside a turn. Between turns, no process of the step
runs, and the run waits as it waits for a human task. The conversation is
stored with the root DAG-run, so any host that can run the step can run its
next turn.

## Problem statement

- No step lets a person talk with an agent. `human.task` collects a form, and
  `agent.run` runs one prompt with no person in the loop.
- The approval gate (`approval:`) lets a person judge a step's result:
  approve it, reject it, or push it back, which runs the step again from
  `Not Started`. That is a review of a result, not a conversation.
- To change an agent's work, a person pushes back to an earlier step
  (Spec 031), which runs every step after it again. An agent step then
  starts with no memory of the first round or of the person's reasons. A
  `chat.completion` step keeps its messages, but a person can answer it
  only through such a push-back.
- `agent.run` is stateless by design. The `claude` provider runs with
  `--no-session-persistence`, `codex` runs with `--ephemeral`, and the
  configuration directory of an attempt is removed with the attempt
  (Spec 091). Context passes between steps only through outputs.
- A DAG continues a session only through an ID that it carries by hand:
  `with.session` for an ACP agent, or `--resume` in `with.args` of a
  `harness.run` step (Spec 067). Nothing ties the session to its run, so
  two runs can continue the same one.
- A CLI keeps its sessions in its own configuration directory. There they
  outlive the run, mix with the user's own sessions, and exist only on the
  host that ran them.

## Goals

1. A person can talk with an agent in a step, turn by turn, and decide when
   the step is done.
2. Steps of a root DAG-run that name a conversation continue it.
3. Waiting for a person holds no process and no worker slot.
4. A conversation lives and dies with its root DAG-run, on the server, and
   no host keeps it between turns.
5. Conversations work in the sandboxed steps of RFC 039.

## Non-goals

- Isolation. A chat step runs with the same trust as an agent step today.
  RFC 039 adds isolation.
- Conversations that outlive their root DAG-run.
- Interrupting a turn that runs.
- Messages to an agent that no step waits for.
- Managed OpenCode, `browser`, and `computer` steps.
- Copying an ACP agent's own session state into Dagu, or deleting it with
  the root DAG-run. The agent keeps it until it expires it (see
  [ACP agents](#acp-agents)). `with.session` keeps serving ACP agents
  outside chat and conversation steps.

## Guarantees

- **S1.** A conversation is identified by its root DAG-run and its name. It
  is never shared between root runs.
- **S2.** A conversation runs one turn at a time.
- **S3.** No process of a chat step runs while it waits for a person.
- **S4.** A chat step ends only when a person ends it, or, with
  `ask_user`, when the agent ends a turn without a question.
- **S5.** A conversation is stored only with its root DAG-run. A host holds
  its files only during a turn.
- **S6.** A turn whose CLI does not exit on its own leaves the conversation
  as it was before the turn. An ACP conversation is the exception: the
  agent may keep part of such a turn, so the conversation cannot be
  continued unless Dagu can establish that it never sent `session/prompt`
  (see [ACP agents](#acp-agents)).
- **S7.** An ACP conversation is continued only by the agent that started
  it. If that agent cannot continue it, the step fails. Dagu starts no
  other agent in its place, and no new session unless it can establish
  that it never sent `session/prompt` (see [ACP agents](#acp-agents)).

## Design

### Terms

- **Conversation.** One agent's conversation with one provider, keyed by
  root DAG-run and name. For an ACP agent, the agent holds the session and
  Dagu holds its ID.
- **Turn.** One run of the agent's CLI on one prompt in a conversation. In
  a `chat.completion` step, one answer of the model, tool calls included.
- **Chat step.** An `agent.run`, `harness.run`, or `chat.completion` step
  that waits for a person after each turn.
- **Host.** The machine that runs a turn: the server's host or a worker.
- **Head.** The last turn that a conversation keeps.

### DAG syntax

```yaml
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      prompt: "Propose a fix for issue ${params.ISSUE}. Change no files yet."
      chat: true
      conversation: main

  - id: implement
    action: agent.run
    depends: [plan]
    with:
      provider: claude
      prompt: Implement the plan that we agreed on, and run the tests.
      conversation: main
      tools:
        builtin:
          read: true
          write: true
          edit: true
          shell:
            allow: ["make test"]

  - id: test
    run: make test
    depends: [implement]
```

- `with.chat: true` makes an `agent.run`, `harness.run`, or
  `chat.completion` step a chat step.
- `with.conversation` is a name, scoped to the root DAG-run. A child DAG
  that names `main` uses the root's `main`. A chat step without
  `conversation` has a conversation of its own.
- In `agent.run` and `harness.run`, both keys are valid only when the
  step's provider supports conversations (see [Providers](#providers)).
  Other providers reject them with an error that names the supported ones.
- `with.conversation` is a validation error in a `chat.completion` step
  (see [`chat.completion`](#chatcompletion)).
- DAG-level defaults, such as `harness:` and `llm:`, refuse both keys, since
  every step would share them.
- Steps that name one conversation use the same provider. They may mix
  `agent.run` and `harness.run`, since both run that provider's CLI.
- In a chat or conversation step of `agent.run` or `harness.run`, these are
  validation errors: `with.session`; `fallback`, since a fallback provider
  has another conversation; and an option of the CLI that the provider's
  adapter refuses (see [Providers](#providers)).
- `output_schema` is a validation error in a chat step.
- `with.ask_user: true` lets the agent end the conversation itself (see
  [Agent-led conversations](#agent-led-conversations)). It is a validation
  error beside `chat`, and with an ACP provider, which gets no `ask_user`
  tool (Spec 067): an ACP conversation is person-led.
- Steps of one DAG that name the same conversation must be ordered by
  `depends`. Two that could run at once are a validation error.

`chat`, `conversation`, and `ask_user` are keys of `harness.run` (Spec 067).
They never pass to the CLI, and a config with `with.args` can hold them.

### Chat steps

```text
start ─▶ turn (prompt) ─▶ waiting ─┬─ message ─▶ turn (message) ─▶ waiting
                                   └─ end ─────▶ succeeded
```

1. The step runs its first turn with `prompt`.
2. When a turn ends, the step waits, as a human task waits (Spec 031): its
   run becomes `waiting` when nothing else runs, its process may exit, and a
   run on a worker releases its slot. The reply is the result of the turn.
3. A person sends a message. The message waits in the step's status, as a
   human task's response does, and the run resumes on any host that can run
   it. The step runs a turn with the message as its prompt. Every turn uses
   the step's `with` as it was resolved when the step started.
4. A person ends the chat. The step succeeds, and its outputs are those of
   its last turn.

A message or an end is accepted only while the step waits. While a turn
runs, or after the chat has ended, it gets `409`.

`timeout_sec` limits each turn. A waiting chat step waits as long as a human
task does, until a person acts or the run is stopped. Stopping the run is
how a person abandons a chat.

### Chat steps and the approval gate

A chat is a conversation, and `approval:` is a judgment of a result. A step
can have both. When the chat ends, the step has succeeded, so its approval
gate opens as it does after any step:

```yaml
- id: plan
  action: agent.run
  with:
    provider: claude
    prompt: Propose a plan for issue ${params.ISSUE}.
    chat: true
  approval:
    prompt: Proceed with this plan?
```

- Approving lets the dependents run.
- Rejecting ends the run, as it does for any step.
- A push-back runs the step again in the same conversation: a turn with its
  `prompt` and the push-back's feedback, after which the chat waits for the
  person again.

### Agent-led conversations

In a chat step, the person speaks after every turn. With `with.ask_user:
true`, the agent decides instead:

```text
start ─▶ turn ─┬─ asks ─▶ waiting ─▶ answer ─▶ turn ─┬─ …
               └─ no question ─▶ succeeded            └─ no question ─▶ succeeded
```

- The agent gets a tool, `ask_user`, named as in agent DAGs (Spec 032),
  with one argument, the question. For a CLI, Dagu serves it through the
  tool bridge of Spec 091. For `chat.completion`, it joins the tool loop.
- The tool records the question and tells the agent to end its turn. When
  the turn ends, the step waits, and the question is the reply that the
  person sees.
- The person's answer is the next turn's prompt, in the same conversation.
  A person can also end the conversation while it waits, as in a chat step.
- A turn that ends without a question ends the conversation, and the step
  succeeds with that turn's outputs.

This is the form for delegating a task to an agent that asks only when it
needs to.

### Conversations across steps

A step that names a conversation continues it. In the example, `implement`
starts with the whole discussion of `plan` in its context. Turns of one
conversation may run on different hosts, such as a child DAG-run on another
worker, since each turn takes the conversation from the root DAG-run.

### `chat.completion`

A `chat.completion` step keeps its messages as it does today: Dagu builds
every request from them and writes them to the `messages/` directory of the
step's DAG-run, beside its attempts. A chat step of `chat.completion` needs
no provider files, no conversation directory, and no adapter, and any host
can run its turns.

- A turn is one request to the model, with the tool loop of `with.dags` and
  `with.mcp_servers` when the step has them.
- A message from a person becomes a user message at the end of the step's
  messages, with who sent it in its metadata. The step writes its messages
  when a turn ends, so a turn that does not end leaves them as they were.
- A `with.model` list keeps its fallback: a model that fails a turn hands
  the turn to the next entry, since the messages belong to no model.
- A later `chat.completion` step that depends on a chat step inherits all
  its messages, as dependent `chat.completion` steps do today. So
  `with.conversation` would be a second way to name the same history.
- A `chat.completion` step and an agent step never share a conversation. A
  list of messages and a CLI's files cannot be turned into each other. A
  later step reads a chat step's result through its outputs.

### Storage

A conversation is stored in its root DAG-run's directory, beside the run's
attempts, since its turns span attempts and child DAG-runs:

```text
<root DAG-run>/conversations/<name>/
  files/        the provider's files of the conversation
  turns.jsonl   one line per kept turn
  head.json     the active turn, and each file's length and hash at the head
```

- `files/` holds the files that the provider's adapter declares, as the CLI
  wrote them. They are what the CLI needs to continue the conversation. Dagu
  stores them as bytes and never parses them.
- Each line of `turns.jsonl` records one kept turn: its number, the step,
  attempt, and host that ran it, where its prompt came from (the step's
  `prompt`, or a message and who sent it), the prompt, the reply, whether
  the CLI succeeded, and when it started and ended. The API, the UI, and the
  audit read the conversation from here.
- `head.json` is written by compare-and-swap. It names the active turn, if
  any, with its attempt, and the length and hash of each file at the head.

A conversation is deleted with its root DAG-run, by retention or by hand.
`conversations.max_size` in the server's configuration (default 256 MiB)
bounds the files of one conversation.

### Turns

1. **Start.** A compare-and-swap on `head.json` makes the turn the active
   one. A turn that finds a turn of another DAG-run active tries again about
   once per second until that turn ends, its own step is stopped, or its
   `timeout_sec` passes. When that turn's attempt no longer runs, it replaces
   that turn. An ACP turn marks `head.json` before it writes
   `session/prompt`, and a stale turn with that mark is never replaced: the
   conversation is non-continuable (see [ACP agents](#acp-agents)). The mark
   is cleared only when the turn is kept, or when Dagu can establish that no
   prompt was sent.
2. **Fetch.** The host gets the files at the head. On the server's host they
   come from the run directory. A worker fetches them through the
   coordinator.
3. **Run.** The adapter places the files where the CLI reads them (see
   [Providers](#providers)), and the CLI runs.
4. **Keep.** When the CLI exits on its own, with success or failure, the
   host sends the bytes that the turn appended to each file. It sends a new
   file, or one whose earlier bytes changed, whole. Dagu appends them to
   `files/`, appends the turn's line to `turns.jsonl`, and moves `head.json`
   to the new lengths. Moving `head.json` keeps the turn.
5. **Clean up.** The host removes the files from the CLI's directory and
   keeps no copy.

A turn that ends any other way, by `timeout_sec`, by a stop, or with its
host, keeps nothing. Bytes past the lengths in `head.json` belong to no kept
turn, and the next turn cuts them off.

### Providers

A file-backed provider (not ACP, see [ACP agents](#acp-agents)) supports
conversations when its adapter declares:

1. how a turn starts a conversation, and how one continues it by ID;
2. how Dagu learns the ID of a new conversation, by a means that the
   step's options cannot change;
3. which files hold a conversation, and how to place them for a turn in
   any working directory;
4. the options of the CLI that a conversation step refuses: those that
   select, fork, or turn off a session, or move the CLI to another working
   directory.

The first providers are `claude` and `codex`:

| Provider | Start | Continue | Refused options, for example | Files of a conversation |
| --- | --- | --- | --- | --- |
| `claude` | `--session-id <id>`, with an ID that Dagu derives from the root DAG-run and the name | `--resume <id>` | `--resume`, `--continue`, `--session-id`, `--fork-session`, `--no-session-persistence`, `--worktree` | `<id>.jsonl` and the folder `<id>/` under `projects/` of the CLI's configuration directory, in the folder named for the working directory |
| `codex` | The ID of the one rollout file in the attempt's `CODEX_HOME`, recorded in the first turn's line | `resume <id>` and the prompt, after every option | `--ephemeral`, `--worktree`, `--cloud` | Its rollout file under `sessions/` of `CODEX_HOME` |

In `agent.run`, Dagu builds every option, and a conversation step leaves
out `--no-session-persistence` of `claude` and `--ephemeral` of `codex`. In
`harness.run`, the step's `with.args` keep their place among the options
(Spec 067), and the adapter adds the arguments of the conversation where
its CLI takes them.

Dagu reads the options of a conversation step as Spec 067 reads them for
the settings of MCP servers: each key that becomes a flag, as its flag, and
each long option in `with.args`, by name. It refuses each short option,
such as `-r`, since it cannot tell which setting one names, and the error
asks for the long form.

In `agent.run`, the configuration directory is the attempt's own (Spec 093).
In `harness.run`, the CLI keeps its own configuration directory, so a
subscription sign-in still works, and the files are there only during the
turn. Each turn places the conversation in the directory of its own step's
action, so a conversation may pass between the two actions from step to
step.

In `harness.run`, `codex` shares `CODEX_HOME` with other runs, so a new
rollout file there does not show which conversation it holds (see
[Open questions](#open-questions)).

### ACP agents

An ACP agent (Spec 067) keeps its own session, local over stdio or remote
over HTTP or WebSocket, so Dagu keeps no session files for it. A chat or
conversation step with an ACP provider works as follows. `opencode acp` is the
first agent to test.

- **Start.** The first turn calls `session/new`. Dagu stores the session ID
  with the root DAG-run, beside the provider, the agent's endpoint, and its
  auth context. `turns.jsonl` keeps the transcript as for any provider.
- **Continue.** Each later turn connects, calls `session/load` with the ID
  and the step's working directory, and sends the message as the prompt. This
  needs the agent's `loadSession` capability. Without it, or when the load
  fails, the step fails with the agent's error, as Spec 067 specifies for
  `with.session`. Dagu never calls `session/new` or starts a fallback
  provider in its place.
- **Replay.** The history that the agent replays during `session/load` is
  discarded. Only the new turn's updates become its reply.
- **Between turns.** A turn ends the session with `session/close` when the
  agent advertises it, then closes the process or connection. Nothing of the
  step runs while it waits (S3). A turn cancelled by a stop or timeout
  cancels the prompt turn, and Dagu keeps no turn line for it.
- **Cancelled and uncertain turns.** The agent may have recorded the prompt
  or tool results before it received the cancel, or before the host or
  connection was lost, and Dagu cannot roll its session back to the previous
  head. The same holds when the agent completed a sent prompt but Dagu could
  not commit the turn (`KeepConversationTurn` or the `head.json` update
  failed). So after such a turn the conversation cannot be continued: a later
  turn or retry of it fails with a clear error, and Dagu never replays the
  turn on its own. The exception is a turn that failed before Dagu wrote
  `session/prompt`, such as when connect, `initialize`, `session/new`, or
  `session/load` failed. Its retry or the next turn loads the stored
  session again. For a first turn, whose agent may never have saved the
  session, it calls `session/new` instead and replaces the stored ID. A
  missing turn line alone is not enough, since a cancelled turn may have
  run the prompt or a tool call.
- **Scope.** A session ID is valid only for its root DAG-run, conversation
  name, provider, endpoint, auth context, and for a local agent its resolved
  binary and command, since each DAG defines its own harnesses and a child
  DAG may continue the root's conversation. Dagu stores them with the session
  ID and checks them, and the owner, before loading. A step whose provider,
  endpoint, credentials, or local agent differ from the first turn's fails,
  and the session is never reassigned to another conversation.
- **Local agents.** The session lives on the host that ran the agent, so
  the next turn must run on the host that ran the last one. Dagu records
  that host as it does for managed OpenCode sessions, as the owner stored
  with the conversation's session: a worker ID, or the server's host for a
  local run. A server-host owner is distinct from a missing one, and its
  turns run on the server. Every step that continues the conversation,
  including a later step that names it, targets that owner. Retry and
  resume reuse the routing of `RetryAgentOwnerWorkerID`, which returns no
  worker when there are none or several owners. Failing the step then is
  Dagu's policy on top of that. A skipped or failed `session/close` changes
  neither the stored owner nor the ID, and the next turn still loads the
  session. If the worker is gone, the load fails and so does the step.
  Remote agents have no such pin.
- **Limits.** How long a session lasts is up to the agent, and a local
  agent keeps it on its own host. Dagu cannot extend either. An expired or
  lost session fails the step, and `turns.jsonl` keeps the transcript for
  reading.

Exact flags and paths belong to Specs 091 and 067. An adapter that follows a
new CLI version updates its declaration.

### Working directory

A turn runs its CLI where Spec 091 and Spec 067 run it today: in the step's
working directory, or for an `agent.run` step with no built-in tool, in a
new folder of its own. The adapter places the conversation for that
directory, so turns of one conversation may run in different directories.

A conversation keeps what the agent said and did, not the files it changed.
On the server's host, a step's working directory stays between turns. On a
worker, each dispatch of a run gets a new workspace, as today, so a turn
that resumes after a wait does not see the files that an earlier dispatch
changed. The fourth phase keeps those changes: with the turn's files, the
host sends the diff of what the turn changed in the dispatch's workspace,
and a later dispatch that continues the conversation applies the diffs in
order to its new workspace.
A sandboxed step of RFC 039 shares its working directory with the host, so the
same rules hold.

### Retry

A retry continues the conversation from its head.

- A turn whose CLI exited, with success or failure, is kept, so the agent
  sees what went wrong. So are the files it changed in the working
  directory.
- A turn that ended by timeout, by a stop, or with its host is not kept. A
  retry runs it again from the head. An ACP conversation is the exception:
  its retry fails, since the session may have changed (see
  [ACP agents](#acp-agents)), unless Dagu can establish that it never sent
  `session/prompt`.
- A retry of a chat step whose turn failed runs that turn's prompt again.
- A retry of a step that had succeeded, by hand or after a push-back of
  Spec 031, runs its `prompt` again in the same conversation.

### Masking

`files/` is unmasked, since a masked conversation cannot be continued. The
API never serves it. `turns.jsonl` holds prompts and replies masked when
the turn is kept, as a log is masked when it is written, so the API never
needs the run's secrets to serve them.

### API and CLI

| Endpoint | Purpose |
| --- | --- |
| `GET …/steps/{stepName}/messages` | Read the turns of the step's conversation, masked, each with the step that ran it |
| `POST …/steps/{stepName}/messages` | Send a message, or an answer to the agent's question, to a waiting step |
| `POST …/steps/{stepName}/end-chat` | End the conversation of a waiting step. The step succeeds |

The paths are under `/dag-runs/{name}/{dagRunId}`, and under
`…/sub-dag-runs/{subDAGRunId}` for a step of a child DAG-run. The `GET`
endpoint exists for `chat.completion` steps today, where it keeps reading
the step's messages, and now also serves agent chat steps.

Sending a message and ending a conversation need the permission to run the
DAG and write an audit entry. Reading needs the permission to read the
run's logs. The `approve`, `reject`, and `push-back` endpoints stay those of
the approval gate.

```sh
dagu chat show --run-id <id> --step <step> <dag>
dagu chat send --run-id <id> --step <step> <dag> "<message>"
dagu chat end  --run-id <id> --step <step> <dag>
```

A worker fetches a conversation's files and keeps a turn through two new
coordinator RPCs, `FetchConversation` and `KeepConversationTurn`. The
coordinator accepts them only for a step of the DAG-run that the worker's
lease covers.

### UI

A waiting chat step shows its conversation, a field to send a message, and
a button to end the chat. A step waiting on the agent's question shows
the question in the same place. While a turn runs, the step shows the turn's
log as it shows any running step, and the field is disabled. A run's status
lists its waiting chat steps, as it lists waiting human tasks.

## Failure behavior

| Event | Result |
| --- | --- |
| `chat` or `conversation` with an unsupported provider or in DAG-level defaults, `conversation` in a `chat.completion` step, steps of one conversation with different providers, or `with.session`, `fallback`, `output_schema`, an option that the adapter refuses, or a short option where they are refused | Validation error |
| Two steps of one conversation that could run at once | Validation error |
| A message or an end while a turn runs or after the conversation ended | `409` |
| `chat` and `ask_user` in one step, or `ask_user` with an ACP provider | Validation error |
| A turn's CLI fails | The turn is kept. The step fails, and its retry policy applies |
| An ACP turn completes but Dagu cannot commit it | The conversation cannot be continued. A later turn or retry fails |
| A turn times out, is stopped, or loses its host | The turn keeps nothing. The step fails, and its retry policy applies. For ACP, a retry fails unless Dagu can establish that it never sent `session/prompt` |
| A turn that starts while another turn of the conversation runs | The turn waits for it. A step that times out meanwhile fails, naming the conversation |
| The host cannot send the turn's files | The turn keeps nothing, and the step fails |
| A turn would make the conversation larger than `conversations.max_size` | The turn keeps nothing and fails, naming the limit |
| A file-backed provider writes no conversation file | The turn fails, since the conversation cannot continue |
| When continuing an ACP conversation: an agent without `loadSession`, a failed `session/load`, a lost session, or a local agent's worker that is gone | The step fails with a clear error. Dagu starts no new session or fallback |

## Performance

- **Per turn.** One run of the CLI, as an agent step does today. On the
  server, an append to `files/` and to `turns.jsonl`, and one
  compare-and-swap write of `head.json`. On a worker, one download of the
  conversation's files and one upload of what the turn appended.
- **When it stops.** Between turns, no process runs. A waiting chat step
  holds no process and no worker slot, as a human task does. Hosts keep
  nothing between turns.
- **No polling.** A message resumes the run through the API, as a human task
  completion does. Nothing reads a conversation on a tick.
- **Bytes sent and stored.** A turn stores what its CLI appended, usually
  kilobytes to a few megabytes, and one line of `turns.jsonl`. A turn on a
  worker downloads the whole conversation, at most `conversations.max_size`.
  The bytes are those that a CLI keeps on its host today, now in the run
  directory, and retention deletes them with the run.
- **Request and SSE paths.** The conversation is read from `turns.jsonl`
  when a page asks for it. A turn's end updates node status, which sends the
  existing invalidation on its run's topic.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `agent.run` and `chat.completion` have a closed `with`, so an older
  binary rejects `chat` and `conversation`.
- In `harness.run`, an older binary with `with.args` refuses `chat` and
  `conversation` beside `args` when the DAG loads. Without `args`, an older
  binary passes them to the CLI as `--chat` and `--conversation`, which
  `claude` and `codex` reject as unknown, so the step fails instead of
  running without them.
- Steps without them keep their behavior. `agent.run` stays stateless for
  them, and `with.session` and `with.args` keep their meaning.
- A worker of an older release does not report conversation support, and
  the coordinator sends DAG-runs with chat or conversation steps only to
  workers that report it.
- Conversations are new directories in the root DAG-run's directory. Older
  binaries ignore them. After a downgrade, such runs stay readable, and a
  retry of one fails validation.

Phases:

1. Chat steps for `chat.completion`, for `claude` in `agent.run` and
   `harness.run`, and for `codex` in `agent.run`, on the server's host and
   on workers, with storage, the API, the CLI, and the UI.
2. Conversations across steps.
3. Agent-led conversations with `ask_user`.
4. Changes of a conversation's turns to the workspace, kept for later
   dispatches on workers.
5. `codex` in `harness.run`, once Dagu can learn the ID of its new
   conversation.
6. Conversations in sandboxed steps, in RFC 039.
7. Chat and conversation steps of ACP agents, with `opencode acp` first.

## Security

- A chat step adds no isolation. Its agent can reach what an agent step can
  reach today.
- A message is a prompt. Anyone who can send one can steer the agent with
  the step's tools and connection, so sending needs the permission to run
  the DAG and is audited. Ending a conversation is audited too.
- Whatever influenced the agent stays in its conversation for later turns.
  It never crosses root runs.
- A conversation step refuses session options, so it cannot continue a
  conversation of another run by ID. Other steps on a host run as the same
  user and can read the files during a turn, as today. RFC 039 lets an
  author run them in a sandbox.
- A chat or conversation step of an ACP agent publishes no `session_id`
  output (Spec 067), so no other step learns the ID to load the session
  with `with.session`.
- An agent wrote the conversation's files. Dagu never parses them, and
  `conversations.max_size` bounds them.
- Replies are untrusted text, shown as plain text.
- Conversation files are stored in the run directory, readable only by the
  server's Dagu user. A worker reaches only the conversations of the run
  that its lease covers.

## Verification and acceptance criteria

- A chat step runs its first turn and waits. A foreground local run then
  exits, and a run on a worker releases its slot.
- A message resumes the step, the agent recalls the earlier turns, and the
  step waits again.
- Ending a chat succeeds the step with the outputs of its last turn, and
  the next step starts.
- A chat step with `approval:` waits for approval after its chat ends. A
  push-back reopens the chat in the same conversation.
- An `ask_user` step waits only when the agent asks, takes the answer as the
  next turn, and succeeds after a turn without a question.
- A message or an end during a turn or after the conversation ended gets
  `409`.
- For providers whose state moves with the conversation, a chat step's next
  turn runs on another worker after the first one is gone, and the agent
  recalls the earlier turns. For a local ACP agent, the step fails.
- A turn whose host is killed keeps nothing, and for such providers a retry
  runs it from the head on another host. A killed or cancelled ACP turn
  cannot be continued, and the retry fails clearly, unless Dagu can establish
  that it never sent `session/prompt`.
- After a turn, no file of the conversation is left in the CLI's directory
  on the host, `~/.claude` included for `harness.run`.
- A step that names the conversation of a finished chat step recalls the
  discussion, also when one step is `agent.run` and the other `harness.run`.
- A `chat.completion` chat step answers a message with its earlier messages
  in context, and a later `chat.completion` step that depends on it
  inherits the whole discussion.
- Two root runs that both name `main` share no conversation.
- Two steps of one conversation that could run at once fail validation, and
  so do two with different providers.
- A retry after a failed turn sees the conversation and files of the failed
  attempt.
- A turn that would pass `conversations.max_size` fails and keeps nothing.
- Deleting a root DAG-run deletes its conversations.
- `with.conversation` in a `chat.completion` step fails validation.
- `with.session`, `fallback`, `output_schema`, or `--resume` in
  `with.args` or as a key, where refused, fails validation. `-r` fails with
  an error that asks for the long form.
- A `harness.run` chat step passes its `with.args` on every turn.
- With a fake ACP agent, in tests and conformance, a chat step starts with
  `session/new`, continues with `session/load` without replayed history in the
  reply, and fails clearly without `loadSession`, on a failed load, and on a
  changed endpoint. A local agent's next turn runs on the same worker.
- With the fake ACP agent, a first turn that fails before `session/prompt`
  is written, and left no mark in `head.json`, calls `session/new` again on
  retry and replaces the stored ID. A later turn that fails the same way
  loads the stored session again on retry. A first turn that lost its host
  with a mark, or with no way to tell, fails the retry. A first turn
  cancelled after `session/prompt` was sent, or one that completed but
  could not be committed, fails the retry. A step whose resolved local
  agent differs from the stored one fails before loading.
- `opencode acp` continues a conversation across turns as the first real
  interop check.
- Prompts and replies are stored masked, and reading them needs the
  permission to read logs.

## Alternatives considered

- **A human task with push-back to an agent step.** It works today, but each
  round starts the agent with no memory, and every round runs the steps
  after the rewound one again.
- **Step-level `chat:` and `session:` fields.** Options of one action belong
  in its `with`, next to the others.
- **`with.session` for the name.** It already holds the ID of an ACP
  session. A conversation stores that ID itself.
- **Replay messages to an ACP agent.** The agent keeps its state, and a replay
  cannot rebuild it, so a lost session fails the step.
- **Messages to a conversation from outside any step.** Each message would
  run in a child DAG-run with the settings of some earlier step, turns would
  need a queue, and the workflow would not know when the person is done.
- **Build the chat on the approval gate's push-back.** A push-back judges a
  result and runs the step again from `Not Started`, as a revision. A
  message is the next utterance of a conversation that goes on. The two
  compose instead.
- **Approve and reject in a chat step.** Ending a conversation is not a
  judgment of its result. A step that needs one adds `approval:`.
- **Let the agent wait for a person inside a turn.** The agent's process
  must stay alive, which holds a slot or VM while nobody answers and ends
  with the run's process.
- **Keep a conversation on the host of its first turn.** No transfer per
  turn, but every later turn must go back to that host. A worker that is
  replaced, scaled down, or offline while a person thinks loses the
  conversation, and workers would keep state between dispatches, which they
  do not today.
- **Keep the files in the CLI's own directory.** They would outlive the run,
  mix with the user's own sessions, and stay on one host.
- **Copy the workspace to the server after every turn.** Workspaces hold
  dependencies and build output. The diff of the agent's changes is the part
  to keep, in the fourth phase.
- **Store messages in Dagu and replay them.** CLIs keep state that a replay
  of messages cannot rebuild, such as tool results and compaction. The
  provider's own files are the unit to keep.
- **Named conversations for `chat.completion`.** Its dependents already
  inherit its messages, and a name would be a second way to say the same
  thing.
- **Show the conversation from the provider's files.** Their format belongs
  to the CLI and changes with it, and an agent wrote them. `turns.jsonl`
  holds what Dagu sent and received.
- **Make `ir.AgentSession` span steps.** It is the state of one step's live
  managed session. Spanning steps would copy one session's state into many
  nodes.

## Consequences

- An agent step can wait for a person, which agents and workflows must
  expect.
- Dagu must know where each provider keeps its conversations and which
  options change that. A CLI update that moves them or adds such an option
  breaks continuation or its refusal until the adapter follows. Adapters
  pin CLI versions (Spec 093).
- The server stores the conversations of its runs until retention deletes
  the runs.
- A turn on a worker moves its conversation over the network: whole on the
  way in, and what it appended on the way out.
- An ACP conversation depends on the agent's retention, and a local one ties
  its turns to one worker.

## Open questions

1. How Dagu learns the ID of a new `codex` conversation in `harness.run`,
   where `CODEX_HOME` is shared with other runs and `with.args` can change
   the CLI's output.
2. What a workspace diff of the fourth phase holds: untracked and binary
   files, and a size limit.
3. A cache of conversation files on workers, so that a turn on the host of
   the last turn skips the download.
4. Structured output for a chat step: a final turn under `output_schema`
   when the person ends the chat.
5. Interrupting a turn that runs.
6. Conversations that span root runs, for long-lived agents.
7. More providers, and managed OpenCode. How long ACP agents keep sessions
   between turns.
