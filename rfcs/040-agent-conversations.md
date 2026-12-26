# RFC 040: Agent Conversations

- **Status:** Accepted
- **Date:** 2026-12-19
- **Builds on:** Spec 091 (`agent.run`), Spec 067 (`harness.run`), Spec 059
  (`chat.completion`), Spec 093 (model connections and adapters),
  Spec 031 (human tasks), and [RFC 046](046-run-control.md) (commands to a
  running DAG-run)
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

While a turn runs, the person sees what the agent does, can stop it, and
decides on what it asks permission for. A turn that fails or is stopped does
not end the chat: the person reads what happened and goes on.

The agent never waits for the next message inside a turn. Between turns, no
process of the step runs, and the run waits as it waits for a human task. The
conversation is stored with the root DAG-run, so any host that can run the
step can run its next turn. An ACP agent keeps its own session, so its next
turn goes back to that agent.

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
6. During a turn, a person sees what the agent does, and can stop it and
   answer it.
7. No failure of a turn costs a person the conversation.

## Non-goals

- Isolation. A chat step runs with the same trust as an agent step today.
  RFC 039 adds isolation.
- Conversations that outlive their root DAG-run.
- A message to a turn that runs. A person stops the turn and then sends.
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
- **S3.** No process of a chat step runs while it waits for a message.
  Inside a turn, an agent waits 10 minutes at most for each permission.
- **S4.** A chat step succeeds only when a person ends it, or, with
  `ask_user`, when the agent ends a turn without a question.
- **S5.** A conversation is stored only with its root DAG-run. A host holds
  its files only during a turn.
- **S6.** A turn whose CLI does not exit on its own leaves the conversation
  as it was before the turn. An ACP agent keeps its own session, so there
  such a turn is kept with its outcome instead.
- **S7.** An ACP conversation is continued only by the agent that started
  it. Dagu starts no other agent in its place. It starts a new session only
  before the agent got a prompt, or when a person restarts the chat.
- **S8.** Dagu never sends a prompt again on its own when an ACP agent may
  have run it. Only a person can.
- **S9.** A turn that a person asked for never ends the chat by failing. The
  step waits again, and the earlier turns stay. When the host of the turn is
  lost, the run ends, and a retry goes on with the chat.

## Design

### Terms

- **Conversation.** One agent's conversation with one provider, keyed by
  root DAG-run and name. For an ACP agent, the agent holds the session and
  Dagu holds its ID.
- **Turn.** One run of the agent's CLI on one prompt in a conversation. In
  a `chat.completion` step, one answer of the model, tool calls included.
- **Chat step.** An `agent.run`, `harness.run`, or `chat.completion` step
  that waits for a person after each turn.
- **Outcome.** How a turn ended: `succeeded`, `failed`, `stopped`,
  `timed_out`, or, for an ACP agent, `unknown`, when Dagu cannot tell what
  the agent did with the prompt.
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
   its last turn that succeeded. Until a turn has succeeded, the chat has no
   result to go on with, and an end gets `409`.

A message or an end is accepted only while the step waits. While a turn
runs, or after the chat has ended, it gets `409`. A person can stop the turn
instead (see [During a turn](#during-a-turn)).

`timeout_sec` limits each turn. A waiting chat step waits as long as a human
task does, until a person acts or the run is stopped. Stopping the run is
how a person abandons a chat.

### During a turn

```text
turn runs ─┬─ the reply and the tool calls show as they come
           ├─ stop ─────────────────────▶ the turn ends ─▶ waiting
           └─ the agent asks permission ─┬─ allow or reject ─▶ the turn goes on
                                         └─ no answer in 10 minutes
                                            ─▶ the turn ends ─▶ waiting
```

These rules hold for `ask_user` steps too.

**Live.** The reply of a `chat.completion` step reaches the step's log as the
model writes it. So does the reply of an ACP agent: a chat or conversation
step has no `fallback`, so no other attempt can need the log to be empty. An
ACP agent also reports its tool calls, its plan, and how full its context is.
The step's status holds the latest of them while the turn runs, and the
turn's line in `turns.jsonl` keeps the tool calls. For `claude` and `codex`,
the step's log shows during a turn, as today.

**Stop.** A person can stop a turn without stopping the run:

- The turn ends, and the step waits again. No retry policy applies.
- A stop names the turn that the person sees. When that turn has ended, the
  stop changes nothing and gets `409`, so a late stop never ends the next
  turn. A turn that ends on its own first keeps its own outcome.
- A stop is a `deliver` command of RFC 046 to the running step, so it reaches
  a child DAG-run and a run on a worker as a message does. It is not
  `set stop`, which ends a step. An owner that does not know it refuses it.

**Permissions.** An ACP agent can ask before it runs a tool. In a chat step, a
person answers. `with.acp_permission` (Spec 067) gets the value `ask` for
this. It is the default of a chat step with an ACP provider, unless the DAG's
`harness` defaults set `allow` or `deny`. Anywhere else it is a validation
error, since no person is there to answer.

- The step's status holds the request: the title and the kind of the tool
  call, and the command or the diff that the agent sent, up to 16 KiB,
  masked. A request that is cut says so. The step stays `running`.
- The person allows it once or rejects it, and the turn goes on. Dagu takes
  the agent's options `allow_once` and `reject_once` alone, since the agent
  decides how long a lasting one holds, and that can be past the run. What
  the agent does not offer has no button.
- The first answer counts, and a second one is refused.
- A rejection is an answer, not a failure. It never fails the turn of a chat
  step, and nor does one that `acp_permission: deny` gives. Outside chat
  steps, a denial fails the step, as Spec 067 states.
- With no answer in 10 minutes, Dagu stops the turn. Silence is no rejection,
  after which an agent may look for another way to do the same. The step
  waits, and shows what the agent asked. After the person's next message, the
  agent can ask again. An answer to the old request is refused.
- The time that a request waits does not count toward `timeout_sec`, so the
  person is not cut short while reading.
- Tools of Dagu's own MCP gateway are allowed without a request, as today.

### Turns that do not succeed

Who asked for a turn decides what its failure does:

- **The workflow**, with the first turn of the step: the step fails, and its
  retry policy applies, as for any step.
- **A person**, with a message or a push-back: the retry policy applies
  first. When it leaves no retry, the step waits again and shows the error.

A turn that a person stopped, and a turn of a chat step whose outcome is
`unknown`, leave the step waiting whoever asked for them.

What the agent still knows depends on who keeps the conversation:

| How the turn ended | `claude`, `codex` | `chat.completion` | ACP agent |
| --- | --- | --- | --- |
| The agent ended it with a failure | Kept | Not kept | Kept as `failed` |
| Stopped or timed out | Not kept | Not kept | Kept as `stopped` or `timed_out` |
| Its host or connection was lost, or the agent did not confirm the cancel | Not kept | Not kept | Kept as `unknown` |
| It failed before the agent got the prompt | Not kept | Not kept | Not kept |

When a turn is not kept, the agent does not know the message that it was to
answer. The step keeps that message, and the person can edit it and send it
again. When it was the step's first turn, the step's `prompt` goes before the
person's next message, as it goes before the feedback of a push-back. Files
that the turn changed stay changed in each case.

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
  head.json     the active turn, each file's length and hash at the head,
                and for an ACP agent its session
```

- `files/` holds the files that the provider's adapter declares, as the CLI
  wrote them. They are what the CLI needs to continue the conversation. Dagu
  stores them as bytes and never parses them.
- Each line of `turns.jsonl` records one kept turn: its number, the step,
  attempt, and host that ran it, where its prompt came from (the step's
  `prompt`, or a message and who sent it), the prompt, the reply, the
  outcome, and when it started and ended. A turn of an ACP agent also has its
  tool calls, at most the last 200: the title, up to 200 characters, the
  kind, and the status of each. It has no input and no output of a tool. The
  API, the UI, and the audit read the conversation from here.
- `head.json` is written by compare-and-swap. It names the active turn, if
  any, with its attempt, and the length and hash of each file at the head.
  For an ACP agent it also holds the session and what the session is bound to
  (see [ACP agents](#acp-agents)).

A conversation is deleted with its root DAG-run, by retention or by hand.
`conversations.max_size` in the server's configuration (default 256 MiB)
bounds the files of one conversation.

### Turns

1. **Start.** A compare-and-swap on `head.json` makes the turn the active
   one. A turn that finds a turn of another DAG-run active tries again about
   once per second until that turn ends, its own step is stopped, or its
   `timeout_sec` passes. When that turn's attempt no longer runs, it replaces
   that turn. An ACP turn marks `head.json` before it writes
   `session/prompt`. A stale turn with that mark is not dropped: it is kept
   as `unknown` before another turn starts (see [ACP agents](#acp-agents)).
   The mark is cleared only when the turn is kept, or when Dagu can establish
   that no prompt was sent.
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
host, keeps nothing. An ACP turn is the exception, since the agent keeps what
it did (see [ACP agents](#acp-agents)). Bytes past the lengths in `head.json` belong to no kept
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
over HTTP or WebSocket, so Dagu keeps no session files for it. Dagu holds the
session's ID and the transcript. A chat or conversation step with an ACP
provider works as follows. `opencode acp` is the first agent to test.

```text
connect ─▶ new, resume, or load ─▶ mark ─▶ prompt ─┬─ answered ─▶ keep
   │                │                 │            └─ no answer ─▶ keep as
   └────────────────┴─────────────────┘                            unknown
     failed here: no prompt was sent,
     the turn may run again
```

- **Start.** The first turn calls `session/new`. Dagu stores the session ID in
  `head.json` before it sends the prompt. The agent must advertise
  `session/resume` or `loadSession`. Without either, the first turn fails
  before its prompt, not after the person has invested in a chat that cannot
  go on.
- **Continue.** Each later turn connects, calls `session/resume` with the ID
  and the session's working directory, and sends the message as the prompt.
  An agent that does not advertise `session/resume` gets `session/load`.
  `session/resume` sends no history, so a long chat does not slow its next
  turn, and ACP v2 has no `session/load`. The history that `session/load`
  replays is discarded.
- **Between turns.** A turn ends the session with `session/close` when the
  agent advertises it, then closes the process or connection. Nothing of the
  step runs while it waits (S3). A skipped or failed `session/close` changes
  nothing: the next turn continues the session.
- **Cancel.** A stop of the turn or of the run, and a timeout, send
  `session/cancel` and answer each open permission request as cancelled. Dagu
  then waits for the agent to end the prompt, for `max_clean_up_time_sec` at
  most. ACP requires the agent to answer `cancelled` once its work has ended,
  so the turn has a known end, and the session takes the next prompt. The
  wait matters beyond the conversation: a killed agent can leave its commands
  running, and a cancelled one ends them.
- **Unknown turns.** When no answer to a sent prompt arrives, Dagu cannot
  tell what the agent did, and cannot roll its session back. It does not
  need to: the agent goes on from what it recorded. A remote agent may even
  still be at work, and decides itself what the next prompt does meanwhile.
  - The mark in `head.json` holds the turn's prompt, masked. The turn is kept
    as `unknown` by its host or, when that died, by the next turn or retry
    that finds the mark of an attempt that no longer runs. The same holds for
    a turn that the agent finished and Dagu could not commit.
  - In a chat step, the step waits for the person. A retry, by hand or not,
    that finds such a turn sends nothing: it opens the chat again and waits.
    The person asks the agent what it finished, sends the message again, or
    ends the chat.
  - In a conversation step without `chat`, the step fails with an error that
    says that the agent may have run the prompt. An automatic retry fails the
    same way. A retry by a person sends the prompt again in the same session,
    where the agent sees the turn that broke off.
- **Not sent.** A turn that failed before the mark, such as in connect,
  `initialize`, or `session/resume`, sent no prompt and may run again. A
  retry of a first turn, whose agent may never have saved the session, calls
  `session/new` and replaces the stored ID. A missing turn line alone does
  not show that no prompt was sent.
- **Binding.** Dagu stores with the session ID what the session belongs to,
  masked as a log is:
  - the provider's name;
  - for a remote agent, the transport, the URL, and `cwd`;
  - for a local agent, `binary` and `prefix_args` as the harness definition
    gives them, the working directory, and the owner.

  A step that differs fails before it connects, with an error that names the
  difference. The session is never given to another conversation.
- **Not bound.** Two things may change between turns:
  - The path that `binary` resolves to. An upgrade of the agent changes it.
  - Credentials. Dagu neither compares them nor stores anything derived from
    them. A token that lives for minutes changes while a person thinks. A
    session ID is no credential: the agent authorizes each connection, and
    one that serves several users has to keep a session to its owner.
- **Working directory.** A session belongs to the directory that it started
  in, and ACP has a client send that directory on every resume. A step of the
  conversation with another one fails.
- **Local agents.** The session lives on the host that ran the agent, so the
  next turn must run there. Dagu records that host as the owner: a worker ID,
  or the server's host, which is distinct from a missing owner. Every step
  that continues the conversation targets the owner. Retry and resume reuse
  the routing of `RetryAgentOwnerWorkerID`, which returns no worker when there
  are none or several owners. Failing the step then is Dagu's policy on top of
  that. Remote agents have no such pin.

  On a worker, the session alone is not enough: the turn also needs its
  working directory with the files that the agent changed, and each dispatch
  gets a new workspace. Until the ninth phase settles this, a chat or
  conversation step with an ACP provider, local or remote, is refused on a
  worker before its first turn.
- **Lost sessions.** How long a session lasts is up to the agent, and Dagu
  cannot extend it. When the agent cannot continue one, the step says so in
  its own words, followed by the agent's error, since agents report it in
  different ways. The transcript stays readable. In a chat step, the step
  waits, and the person can:
  - send the message again, as the agent may only have been down;
  - end the chat with its last reply;
  - start over. This is the restart that managed agent sessions have: a new
    session runs the step's `prompt`, and the thread shows where the agent's
    memory begins.

  A step without `chat` fails.
- **Sign-in.** An agent that asks for a sign-in fails the turn before its
  prompt. The error names the agent and the host to sign in on.

These rules follow what `opencode acp` 1.18.32 did in tests with a local
stand-in for the model:

| Case | Result |
| --- | --- |
| Cancel during a reply, or during a command | It answered `cancelled` within 0.1 seconds and ended the command |
| Cancel, new process, `session/resume`, next prompt | The model got the whole history, with the partial reply |
| Kill during a reply, then the same | The model got the history and the prompt that broke off, without the partial reply |
| Kill of its process group during a command | The command kept running. After a resume, the model saw it as interrupted |
| A rejected permission | The turn ended with `end_turn` and no text. The next prompt worked |
| Kill while a permission waited | The request was gone after a resume |
| Resume in another directory | It ran commands in the old one, and a turn that asked for a permission did not go on after the answer |
| Resume of an unknown session | `-32603`, "OpenCode service failure" |

Exact flags and paths belong to Specs 091 and 067. An adapter that follows a
new CLI version updates its declaration.

### Working directory

A turn runs its CLI where Spec 091 and Spec 067 run it today: in the step's
working directory, or for an `agent.run` step with no built-in tool, in a
new folder of its own. The adapter places the conversation for that
directory, so turns of one conversation may run in different directories. An
ACP conversation keeps to one (see [ACP agents](#acp-agents)).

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
  retry runs it again from the head. An ACP agent keeps such a turn, so a
  retry goes on after it.
- A retry of a chat step whose turn failed runs that turn's prompt again.
- Dagu does not send the prompt of an `unknown` turn again on its own (S8).
  A retry of a chat step then opens the chat and waits, and an automatic
  retry of another step fails (see [ACP agents](#acp-agents)).
- A retry of a step that had succeeded, by hand or after a push-back of
  Spec 031, runs its `prompt` again in the same conversation.

### Masking

`files/` is unmasked, since a masked conversation cannot be continued. The
API never serves it. `turns.jsonl` holds prompts, replies, and the titles of
tool calls masked when the turn is kept, as a log is masked when it is
written, so the API never needs the run's secrets to serve them. The live
state of a turn, a permission request, and the mark and the binding in
`head.json` are masked before they are stored.

### API and CLI

| Endpoint | Purpose |
| --- | --- |
| `GET …/steps/{stepName}/messages` | Read the turns of the step's conversation, masked, each with the step that ran it |
| `POST …/steps/{stepName}/messages` | Send a message, or an answer to the agent's question, to a waiting step |
| `POST …/steps/{stepName}/end-chat` | End the conversation of a waiting step. The step succeeds |
| `POST …/steps/{stepName}/stop-turn` | Stop the turn that runs. The step waits again |
| `POST …/steps/{stepName}/agent-interactions/{interactionId}/respond` | Allow or reject what the agent asks permission for. Managed agents have this endpoint today |
| `POST …/steps/{stepName}/agent-session/restart` | Start over with a new session, when the agent lost its own. Managed agents have this endpoint today |

The paths are under `/dag-runs/{name}/{dagRunId}`, and under
`…/sub-dag-runs/{subDAGRunId}` for a step of a child DAG-run. The `GET`
endpoint exists for `chat.completion` steps today, where it keeps reading
the step's messages, and now also serves agent chat steps.

All of the `POST` endpoints need the permission to run the DAG and write an
audit entry. The entry of an answer to a permission request holds the
decision and the masked title of the tool call. Reading needs the permission
to read the run's logs. The `approve`, `reject`, and `push-back` endpoints
stay those of the approval gate.

```sh
dagu chat <dag>

dagu chat show --run-id <id> --step <step> <dag>
dagu chat send --run-id <id> --step <step> <dag> "<message>"
dagu chat stop --run-id <id> --step <step> <dag>
dagu chat end  --run-id <id> --step <step> <dag>
```

`dagu chat <dag>` is for a person at a terminal, and the others are for
scripts:

- It opens the chat of the latest run. `--run-id` and `--step` choose another.
  When several steps could be meant, it lists them and exits.
- It prints the thread, takes a message, and prints the reply as it comes. A
  permission request is a prompt with the command or the diff.
- Ctrl-C stops the turn that runs. While the step waits, it leaves the
  command and the chat stays open. `/end` ends the chat.
- Without a terminal it fails and names the other commands.

A worker fetches a conversation's files and keeps a turn through two new
coordinator RPCs, `FetchConversation` and `KeepConversationTurn`. The
coordinator accepts them only for a step of the DAG-run that the worker's
lease covers.

### UI

A chat is one thread with one field under it, the same for every provider. At
any time it shows what the agent does, what it needs, and how to go on.

```text
plan · opencode                                     Working 0:42   [Stop]

  ✓ Read   internal/auth/token.go
  ✓ Edit   internal/auth/token.go
  The refresh path dropped the expiry. It is kept now, and …
  ● Run    git push origin fix/token

  ┌─────────────────────────────────────────────────────────────────┐
  │ The agent asks to run                                           │
  │   git push origin fix/token                                     │
  │ The turn stops in 9:41 without an answer  [Reject] [Allow once] │
  └─────────────────────────────────────────────────────────────────┘

  Ask for a change …                                [Stop and send]
```

**While a turn runs:**

- The reply shows as it comes. Each tool call has one row with its title and
  status, and the agent's plan is a checklist. When the turn ends, the rows
  fold into one line, such as "12 tool calls".
- Stop is always in the same place. The field stays open for the next message.
  With text in it, "Stop and send" stops the turn and sends the message once
  the step waits.
- A permission request shows at the end of the thread. The list of runs and
  the run's status show that the run needs an answer.

**While the step waits:**

- The field sends a message. "Continue to `implement`" ends the chat and names
  the step that comes next. When the last turn did not succeed, it says that
  it goes on with an earlier reply.
- A step waiting on the agent's question shows the question in the same place.
- A run's status lists its waiting chat steps, as it lists waiting human
  tasks.

**After a turn that did not succeed**, the thread says what happened, and each
case has a way on:

| Case | The thread says | Ways on, beside a new message |
| --- | --- | --- |
| Stopped | You stopped this turn. Files that it changed stay changed. | |
| Timed out | The turn reached its limit of 30 minutes. | |
| Nobody answered a request | The turn stopped, since nobody answered. It shows the request. | "Go on" |
| Unknown | The connection was lost. The agent may have finished some of this work. | "Ask what it finished", "Send again" |
| Not kept | The error, and that the agent does not know this message | The message is back in the field |
| Session lost | The agent no longer has this chat. | "Send again", "Start over" |
| Ended with no text | The turn ended without a reply. | |

"Go on", "Ask what it finished", and "Send again" send ordinary messages, so
the API and the CLI need nothing for them. "Send again" warns that work can
happen twice.

A small line under the thread shows how full the agent's context is and what
the chat cost, when the agent reports them. A change of the turn's state and a
permission request are announced to screen readers, and each action works from
the keyboard.

## Failure behavior

| Event | Result |
| --- | --- |
| `chat` or `conversation` with an unsupported provider or in DAG-level defaults, `conversation` in a `chat.completion` step, steps of one conversation with different providers, or `with.session`, `fallback`, `output_schema`, an option that the adapter refuses, or a short option where they are refused | Validation error |
| Two steps of one conversation that could run at once | Validation error |
| A message or an end while a turn runs or after the conversation ended | `409` |
| An end before a turn has succeeded | `409` |
| A stop of a turn that has ended | `409`. No other turn is stopped |
| `chat` and `ask_user` in one step, or `ask_user` with an ACP provider | Validation error |
| A turn's CLI fails | The turn is kept, and the retry policy applies. Then the step fails, or waits again when a person asked for the turn |
| A person stops a turn | The step waits again. An ACP agent keeps the turn; the others keep nothing of it |
| A turn times out | An ACP agent keeps the turn; the others keep nothing of it. The retry policy applies. Then the step fails, or waits again when a person asked for the turn |
| A turn loses its host | The run ends, as any run whose process died. A retry runs the turn again from the head. For ACP, the turn is `unknown` |
| An ACP turn is `unknown`: its connection is lost, the agent does not confirm a cancel in time, or Dagu cannot commit the turn | A chat step waits for the person, after a retry too. Another step fails, and only a retry by a person sends the prompt again |
| Nobody answers a permission request for 10 minutes | The turn is stopped, and the step waits again |
| `acp_permission: ask` outside a chat step with an ACP provider, or in DAG-level defaults | Validation error |
| A turn that starts while another turn of the conversation runs | The turn waits for it. A step that times out meanwhile fails, naming the conversation |
| The host cannot send the turn's files | The turn keeps nothing and fails |
| A turn would make the conversation larger than `conversations.max_size` | The turn keeps nothing and fails, naming the limit |
| A file-backed provider writes no conversation file | The turn fails, since the conversation cannot continue |
| An ACP agent with neither `session/resume` nor `loadSession`, or any ACP agent on a worker before the ninth phase | The first turn fails before its prompt |
| An ACP session that the agent cannot continue, or whose worker is gone | The error says so. A chat step waits, and a person can start over. Another step fails. Dagu starts no new session or fallback on its own |
| An ACP step with another endpoint, command, or working directory than the session's | The step fails before it connects, naming the difference |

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
- **Live state.** Only a running turn of an ACP agent has it. It goes with
  the progress update that such a turn already sends, at most once per second:
  the last 8 tool calls and a plan of at most 20 entries, with titles of up to
  200 characters, so a few kilobytes. It ends with the turn. The reply goes to
  the step's log, which a page follows only while it is open. The turn's line
  keeps at most 200 tool calls, under 200 KiB.
- **Permissions.** Two status writes for each request, with up to 16 KiB that
  the status drops with the answer. A request that waits holds the agent's
  process and a worker slot, for 10 minutes at most.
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
- From the eighth phase on, a turn that answers a person no longer fails the
  step of a released provider: the run waits where it failed before, and runs
  `handler_on.wait`, not `handler_on.failure`. The first turn of a step fails
  it as today.
- `outcome` in `turns.jsonl` is new. A line without it reads as `succeeded` or
  `failed` from the present `succeeded`, which stays. An older binary refuses
  chat and conversation steps of ACP providers, so it never writes such a
  conversation.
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
7. Chat and conversation steps of ACP agents on the server's host, with
   `opencode acp` first. The live reply, stop, permissions, and unknown turns
   belong to it, since a chat without them leaves a person in front of a
   silent page, or without the conversation after one lost connection.
8. Stop, and turns that do not end the chat, for `claude`, `codex`, and
   `chat.completion`, and `dagu chat <dag>` for all.
9. ACP agents on workers. For a local agent, this first needs a working
   directory that outlives a dispatch, with the changes of the fourth phase.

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
  output (Spec 067), so no other step continues the session with
  `with.session` by mistake. The ID is no secret: the run details and the logs
  may show it, which finding a session on the agent's side needs.
- The agent decides who may use a session. Dagu decides who may use the chat,
  and connects with the credentials of the step that runs the turn.
- An agent wrote the text of a permission request and of a tool call. The UI
  shows them as plain text, and marks a request that was cut. Allowing one is
  a decision on what the agent says that it will do, and Dagu cannot check it.
- An agent wrote the conversation's files. Dagu never parses them, and
  `conversations.max_size` bounds them.
- Replies are untrusted text. The UI renders their Markdown without HTML, and
  shows images as links.
- Conversation files are stored in the run directory, readable only by the
  server's Dagu user. A worker reaches only the conversations of the run
  that its lease covers.

## Verification and acceptance criteria

- A chat step runs its first turn and waits. A foreground local run then
  exits, and a run on a worker releases its slot.
- A message resumes the step, the agent recalls the earlier turns, and the
  step waits again.
- Ending a chat succeeds the step with the outputs of its last turn that
  succeeded, and the next step starts.
- A chat step with `approval:` waits for approval after its chat ends. A
  push-back reopens the chat in the same conversation.
- An `ask_user` step waits only when the agent asks, takes the answer as the
  next turn, and succeeds after a turn without a question.
- A message or an end during a turn or after the conversation ended gets
  `409`.
- For providers whose state moves with the conversation, a chat step's next
  turn runs on another worker after the first one is gone, and the agent
  recalls the earlier turns. A local ACP agent continues on its owner alone.
- A turn whose host is killed keeps nothing, and for such providers a retry
  runs it from the head on another host.
- A stop ends the turn that it names and leaves the step waiting. A stop of a
  turn that has ended changes nothing, also when the next turn runs.
- A turn that answers a message and fails, times out, or is stopped leaves the
  step waiting, and the next message continues the conversation. The first
  turn of a step fails the step.
- Ending a chat whose last turn did not succeed gives the outputs of the last
  one that did. Ending one with none gets `409`.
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
- With a fake ACP agent, in tests and conformance:
  - A chat step starts with `session/new` and continues with
    `session/resume`, or with `session/load` when the agent has only that,
    without replayed history in the reply. An agent with neither fails before
    its first prompt.
  - The reply and the tool calls show before the turn ends.
  - A permission request shows its command. Allowing it runs the tool.
    Rejecting it lets the turn go on, also when the agent then ends the turn
    without text. Without an answer in time, the turn stops and the step
    waits.
  - After a cancel that the agent confirms, the next message continues the
    session. A stop does not end the agent's process before the agent
    confirmed or the wait passed.
  - When the connection, the process, or the host is lost after the prompt, or
    the turn cannot be committed, the prompt is not sent again by a retry
    policy or by a retry of the chat step, and the next message continues the
    session.
  - A turn that fails before the mark runs again on a retry: with
    `session/new` for a first turn, and with the stored session for a later
    one. A crash between the mark and the prompt gives an `unknown` turn.
  - Another endpoint, command, or working directory fails before the agent
    is reached. A new token, or a new path of the same `binary`, does not.
  - A lost session leaves the chat step waiting. A restart runs the step's
    prompt in a new session.
- `opencode acp` continues a conversation across turns, after a cancel, and
  after a kill as the first real interop check.
- Prompts, replies, titles of tool calls, and permission requests are stored
  masked, and reading them needs the permission to read logs.

## Alternatives considered

- **A human task with push-back to an agent step.** It works today, but each
  round starts the agent with no memory, and every round runs the steps
  after the rewound one again.
- **Step-level `chat:` and `session:` fields.** Options of one action belong
  in its `with`, next to the others.
- **`with.session` for the name.** It already holds the ID of an ACP
  session. A conversation stores that ID itself.
- **Replay messages to an ACP agent.** The agent keeps its state, and a replay
  cannot rebuild it. After a lost session, a person can start over instead.
- **End an ACP conversation after a turn with an unknown outcome.** It is safe
  against a second run of the prompt, but so is not sending it again. One lost
  connection would cost a person the whole chat.
- **Bind an ACP session to its credentials,** by a keyed hash of them. A new
  token would end the chat, and the hash needs a key on every host. The agent
  checks the credentials of each connection anyway.
- **Queue messages during a turn.** A queued message would answer a reply that
  its sender has not read. Stopping the turn and sending says what the person
  means.
- **Offer "Always allow".** The agent decides what that covers and where it is
  kept, which can be the user's own settings. An author who trusts the agent
  sets `acp_permission: allow` or configures the agent.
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
  with the run's process. A permission request has to be answered inside the
  turn, as ACP cannot carry it over to the next one, so it alone waits, and
  for 10 minutes at most.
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
  its turns to one host and one directory.
- A failed message leaves a run waiting, where a failed step would have ended
  it. A run that nobody comes back to is found by its wait, not by a failure.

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
5. Conversations that span root runs, for long-lived agents.
6. More providers, and managed OpenCode. How long ACP agents keep sessions
   between turns.
7. An answer that allows the same tool call for the rest of a chat, held by
   Dagu and not by the agent.
8. Questions with choices from an ACP agent, through ACP elicitation, beside
   its permission requests.
9. How `claude` and `codex` ask a person for a permission during a turn.
