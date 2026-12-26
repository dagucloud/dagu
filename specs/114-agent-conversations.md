# Spec 114: Agent Conversations

## Status

Implemented. `harness.run` chat steps of `codex` are not defined here yet:
they wait for RFC 040 open question 1, how Dagu learns the ID of a new
`codex` conversation, and will add their own section.

## Scope

This spec defines chat steps: steps that run an agent turn by turn and wait
for a person between turns. It covers the key that makes a step a chat step,
the states of a chat step, how a turn of `chat.completion` builds its
request, how a turn of an agent CLI continues the conversation that Dagu
keeps, steps whose agent asks the person only when it needs to, steps
that continue a conversation that they name, the approval gate on a chat
step, and the API endpoints and the `dagu chat` commands that send a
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
  step, or of the steps that name the conversation, and the record of each
  turn.
- **Conversation step.** An `agent.run` or `harness.run` step whose
  `with.conversation` names a conversation.
- **Message.** What a person sends to a waiting chat step. It is the prompt
  of the next turn.
- **Ask_user step.** A step whose `with.ask_user` is `true`. It waits for
  the person only after a turn in which its agent asked a question.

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
- A DAG with a chat step runs where any DAG runs: on the server's host, or
  on a worker as the execution mode, its `worker_selector`, or its worker
  node places it ([Chat steps on workers](#chat-steps-on-workers)).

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
  The run also resumes when the process that stored the message dies before
  the run does ([Interrupted resume](#interrupted-resume)).
- While the run still runs other steps, it takes a message and the end of a
  chat itself, at once. The turn, or the steps after the chat, run beside those
  steps, within the limits of the run.
- A message is for the turn that waits when a person sends it, and is answered
  once. When another turn has run since, the message is refused and never given
  to that turn.
- An agent DAG takes a message and the end of a chat only once it waits, and so
  does a run on a worker when the worker or a coordinator is of an older version.
  A queued run refuses them when it neither runs nor waits within seven seconds.
- A message to a step of a sub DAG-run resumes the sub DAG-run with the runs
  that wait on it ([Chat steps in sub DAG-runs](#chat-steps-in-sub-dag-runs)).
- Ending the chat succeeds the step with the outputs of its last turn, and
  the run resumes, so the steps that depend on it start. A step with an
  approval gate waits for its approval instead
  ([The approval gate](#the-approval-gate)).
- `timeout_sec` limits each turn. A waiting chat step waits until a person
  acts or the run is stopped.

### Chat steps in sub DAG-runs

```text
root      waiting ─ message ─▶ running ───────────────▶ waiting, or goes on
sub-run   waiting ───────────▶ running (the turn) ────▶ waiting, or ended
```

Rules:

- A message, the end of a chat, an approval, and a push-back in a sub DAG-run
  resume its root DAG-run through the steps that call the sub DAG-run, at any
  depth. The root and each run in between are `running` during the turn.
- A sub DAG-run that waits again leaves the steps that call it `waiting`, and
  so its root. One that ends, as after the last answer of an ask_user step or
  a turn that fails, gives them its outcome: the root goes on, or fails.
- The other sub DAG-runs of the root keep their state. Those that wait still
  wait, and the root waits until each of them has ended.
- While the root runs, every waiting step, in the root as in its sub DAG-runs,
  takes a message, the end of a chat, an approval, a rejection, and a push-back
  at once, and so does a human task of the root. Turns of different steps can
  run side by side.
- In a sub DAG-run that waits, these are refused while the root runs if a step
  above it that calls DAGs repeats or has `nodes`, or if an agent or a handler
  called it: a message and the end of a chat with `409`, the others with `400`. Its
  root first gets 5 seconds, from when the sub DAG-run began to wait, to wait too.
- An answer to a coding agent, and a restart of the session of a waiting step,
  are taken and refused as a message is, also while the run or its root runs. A
  second answer to the same question is refused with `400`, also once the run has
  ended. A sub DAG-run whose root has ended still takes both, and resumes alone.
- While the root runs, the running run that takes the answer first looks for the
  session on its host: the root, or the innermost running run above a sub DAG-run
  that waits. An answer to a session that is gone is refused with `409`. The step
  keeps waiting, and the restart of the session is still taken.
- An OpenCode session is also gone when Dagu has started another OpenCode server
  since the question, as only the server that asked knows it. On the server's own
  host, an answer to it is refused with `409` also when the run waits. On a worker,
  the step of a run that waits takes the answer and fails.
- The run that takes the answer can be on another host than the session, as when the
  root runs on the server's host and the sub DAG-run ran on a worker. The answer is
  then refused with `409` until the root waits too. The restart is taken, since it
  needs nothing of the old session.
- A running run that cannot reach its OpenCode server refuses the answer and the
  restart with `409`. A run in a process of its own keeps the connection that it was
  started with. When Dagu has started another server since, it takes the restart only
  once it waits. A run on a worker uses the current server of the worker, so it takes
  the restart at once.
- The restart of the session of a step that has ended is refused with `409` while
  the run, or the root of a sub DAG-run, runs.
- The rules are the same wherever the runs run: on the server's host, on a
  worker, or in the process of their caller on one. A sub DAG-run that waits
  on a worker, and each run that calls it, ends its process and holds no
  lease or slot. A sub DAG-run that was dispatched to a worker is dispatched
  again for each turn ([Chat steps on workers](#chat-steps-on-workers)). One
  that a coding agent's answer resumes goes back to the worker that holds
  the session.
- Each time, the steps that call the sub DAG-run evaluate their preconditions
  again, and one that is not met skips the step. The steps of the sub DAG-run
  run as its DAG defines them now, without those added since it started.
- A human task of the root that waits does not hold a sub DAG-run back, and
  keeps waiting.
- A sub DAG-run that `dag.enqueue` started is a run of its own and resumes
  alone. So does one whose root waits, but not on it.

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
CLI writes and a record of each turn. No file of it outlives its turn where
the CLI wrote it. When the process of a turn or its host dies, the next
start of Dagu on that host, under the same host name, removes the files
([Files of a turn that died](#files-of-a-turn-that-died)).

```text
start turn ─▶ record and place ─▶ CLI runs ─┬─ exits on its own ─▶ keep
              the files                     └─ timeout, stop, kill ─▶ keep nothing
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
- A turn in a [sandbox](117-sandbox.md#agents) follows the same rules. Its
  files are in the sandbox only while the CLI runs.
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
  interactive rewind only. Dagu never follows a link. A state folder that a
  link holds is not removed. What a turn cannot remove stays recorded, as
  the files of a turn that died do. The next turn of the step on the host
  does not start its CLI while a file of the conversation stays.
- The record of a turn holds its prompt and its reply, masked with the
  run's secrets: the result text of `agent.run`, or the stdout of
  `harness.run` up to the step's output limit. It also holds the person
  who sent the message, the step, and the session ID.
- A message is the prompt of its turn as written: Dagu adds no list of
  skills to it, passes no `with.stdin` with it, and does not evaluate
  `${...}` in it. The step's prompt and its `with.stdin` go to the first
  turn and to a push-back turn. The CLI reads the prompt of every turn
  where it never takes it as an option: `claude` and `codex` on stdin. A
  message that starts with `-`, such as `- Postgres`, is the prompt.
- A `harness.run` turn checks its options again after references resolve,
  and fails with the `option_conflict` of the load.
- The CLI of a turn does not get a variable that, by its name, makes it
  select, fork, or move a session, such as
  `CLAUDE_CODE_RESUME_FROM_SESSION`. The list is best-effort: the CLIs do
  not document these variables, and the `env` block of a settings file of
  the CLI, such as `~/.claude/settings.json` or `.claude/settings*.json` of
  the working directory, can still set one.

### Files of a turn that died

A turn whose process is killed, or whose host stops, cannot remove its
files. Each host therefore records what a turn places before it places it,
in `agent-turns/` of its data directory, which only its owner can use. A
`dagu test` case records it there too, not in its temporary directory.

```text
entry on disk ─▶ files placed ─▶ CLI runs ─▶ files removed ─▶ entry removed
                      │
                      └─ process or host dies ─▶ next start or turn on the host
                                                 removes the files, then the entry
```

Rules:

- The entry is on stable storage before the first file of the conversation
  is in a folder of the CLI. It holds the name of the CLI, the ID of the
  conversation, the folders of [Turns of `agent.run` and
  `harness.run`](#turns-of-agentrun-and-harnessrun), the host, and the
  process of the CLI. It holds no prompt, reply, or content of a file. A
  turn that cannot write its entry fails before its CLI starts.
- The process of a turn locks its entry until the turn ends. The operating
  system releases the lock when the process dies, so an entry of the host
  with no lock belongs to a turn that died.
- `dagu server`, `dagu scheduler`, `dagu worker`, and `dagu start-all`
  remove what the entries of dead turns name as they start. So does each
  process that runs a DAG-run on the host, such as `dagu start`, and each
  turn before it places its files. Nothing scans for such files
  periodically.
- The removal takes the files that the end of the turn would have removed,
  and nothing else: the files and the state of the conversation, and the
  folders that the turn made. When the CLI ran on a private folder of the
  attempt, as `agent.run` on a model connection does, it takes that folder.
- The removal does not touch the files of a turn that runs. It leaves an
  entry to a later start or turn while the CLI of the dead turn still runs,
  or while a turn of the same conversation runs in any folder.
- The removal follows no link. An entry whose folder a link replaced stays,
  and so does one whose files cannot be removed. Dagu logs a warning, and a
  later start or turn tries again.
- Hosts can share a data directory. A host removes the files of its own
  entries alone, by its host name: a free lock does not prove that a turn of
  another host died, since some shared file systems keep a lock on one host.
  It also keeps the files of a dead turn whose conversation has an entry of
  another host.

Limits:

- The files and the entry of a host that never starts Dagu again under the
  same host name stay. A container that is recreated with a new host name is
  such a host. Give a container that keeps the folders of the CLI in a
  volume a fixed host name. An operator can delete such an entry once its
  files are gone.
- A power loss right after a turn ended can undo the removal of its files
  and not that of its entry. The files of a turn that died under a release
  that kept no entries have none either. Only the next turn of the step on
  that host removes such files.

### Steps that ask the person

`with.ask_user: true` on a `chat.completion`, `agent.run`, or `harness.run`
step gives its agent the tool `ask_user`. The step waits for the person
only after a turn whose agent called it.

```yaml
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      prompt: Fix issue ${params.ISSUE}.
      ask_user: true
```

```text
turn ─┬─ asked ───────▶ waiting ─┬─ message ─▶ turn
      │                          └─ end ─────▶ succeeded
      └─ asked nothing ─▶ succeeded
```

Rules:

- `ask_user` is a boolean. A step cannot set both `chat` and `ask_user`.
  Every rule of a chat step in [Chat steps](#chat-steps), and its errors,
  holds for an ask_user step: its keys, the actions and providers that hold
  a conversation, where it runs, and the refused options, variables, and
  defaults.
- The tool is named and shaped as in agent DAGs (Spec 032): `ask_user`,
  with one string argument, `question`. A call records the question and
  answers that the person will see it and that the agent ends its turn. A
  call with no question fails as a tool call. The tool counts against
  `max_tools` (Spec 090), and no other tool of the step can take its name.
- In `chat.completion`, `ask_user` joins the step's tools (Spec 059). The
  response that calls it ends the turn: the calls of that response run,
  then the questions are the assistant message that ends the turn and its
  stdout. No further request is sent.
- In `agent.run` and `harness.run`, the CLI reaches `ask_user` through the
  tool bridge of Spec 091, also in a step without `dags`. Each turn has its
  own bridge, which ends with the turn. The reply in the record of a turn
  that asked is its questions; the step's stdout and outputs stay those of
  the CLI.
- In `harness.run`, the bridge is another MCP server of the attempt, beside
  the gateway of `mcp_servers`, and `ask_user` holds the step to the rules
  of `mcp_servers` (Spec 067 "MCP servers"), also without `mcp_servers`:
  - The CLI runs with `--strict-mcp-config` and the MCP config of the
    attempt, so it loads none of its own MCP servers, such as those of
    `.mcp.json` or `~/.claude.json`, and `--allowedTools` allows
    `mcp__dagu__ask_user`.
  - The step refuses the options `mcp_config`, `strict_mcp_config`,
    `allowedTools`, `disallowedTools`, and `permission_prompt_tool`, in any
    spelling and in `args`, a short option in `args`, and an option value
    that starts with `-`.
  - A CLI that exits with 0 without reaching the bridge fails the step.
- A turn that asks more than once has every question as its reply, in the
  order of the calls, separated by a blank line. Each call told the agent
  that the person sees its question, so the reply keeps them all: the agent
  waits for an answer to each.
- A turn that asked leaves the step `waiting`, as a turn of a chat step
  does. The person's message, sent as to a chat step, is the prompt of the
  next turn, in the same conversation. Ending the conversation succeeds the
  step with the outputs of its last turn.
- A turn that asked nothing ends the conversation: the step succeeds with
  the outputs of that turn, and its node has `chat.endedAt` with no
  `endedBy`. A step with an approval gate waits for its approval instead.

### Conversations across steps

`with.conversation` names a conversation of the root DAG-run that an
`agent.run` or `harness.run` step continues. A later step works with what
an earlier one and a person agreed on.

```yaml
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      prompt: Propose a fix. Change no files yet.
      chat: true
      conversation: main

  - id: implement
    action: harness.run
    depends: [plan]
    with:
      provider: claude
      prompt: Implement the plan that we agreed on.
      conversation: main
```

Rules:

- The name has 1 to 64 letters, digits, `_`, `.`, or `-`, and no
  reference. It is a key of Dagu, never an option of the CLI.
- The name is scoped to the root DAG-run. A step of a child DAG-run that
  names `main` continues the root's `main`. Two root DAG-runs never share a
  conversation. A chat step or an ask_user step that names none has a
  conversation of its own, which no conversation step shares.
- A step may have `chat: true` or `ask_user: true` beside `conversation`.
  Its turns are turns of the named conversation.
- A conversation step without `chat` or `ask_user` runs one turn, as
  [Turns of `agent.run` and `harness.run`](#turns-of-agentrun-and-harnessrun)
  states, and ends as an agent step does: the turn continues the
  conversation from its last kept turn, is kept when its CLI exits on its
  own, and keeps nothing on a timeout, a stop, or a kill. A turn that
  cannot be kept, such as one whose CLI wrote no file of the conversation
  or one past the conversation's size limit, fails the step. A retry runs
  the step's prompt again from the last kept turn, so the agent repeats
  what the failed turn did; a step whose agent changes things outside Dagu
  must be safe to repeat.
- A push-back of its approval gate runs a turn on the step's prompt and the
  push-back's feedback in the same conversation. The prompt does not name
  the stdout log of the earlier turn.
- A conversation step has the provider rules of a chat step: a
  conversation adapter, no `session`, no `fallback`, no option or variable
  that selects, forks, or moves a session, and for `harness.run`, no
  container. `output_schema` and `repeat_policy` stay valid.
- The steps of a DAG that name one conversation use one provider, and may
  mix `agent.run` and `harness.run`. Each depends, through `depends` or a
  reference to the output of another step, at any depth, on the one before
  it, so no two run at once.
- A conversation step cannot be a `handler_on` step or a step in
  `foreach.steps`.
- A conversation step runs where a chat step runs: on the server's host,
  or on a worker that runs chat steps, as
  [Chat steps on workers](#chat-steps-on-workers) states. The steps of one
  conversation may run on different hosts.
- Steps of different DAG-runs of one root are not ordered when the DAG
  loads. A turn that starts while a turn of another DAG-run of the
  conversation is active waits, and tries again about once per second. Once
  the attempt of the active turn no longer runs, the new turn replaces it. An
  active turn of the turn's own DAG-run is always replaced: its steps run
  turns one at a time.
- A turn that waits is `running` and holds the slot of its step, and its step
  log says once that it waits. It ends at once when the step is stopped. The
  wait counts toward `timeout_sec`, and the error of a step that times out
  meanwhile names the conversation. When several turns wait, any of them may
  start next.
- The host that starts a turn tells whether the attempt of the active turn
  runs. The server's host runs it while that attempt is the latest of its
  DAG-run and its status, with a stale local run repaired, is `running`.
  The coordinator, for a turn on a worker, runs it while that holds and,
  when a worker runs the attempt, the worker holds a fresh lease of the
  claim the attempt's status names. A sub DAG-run in a worker's process
  names the claim of the DAG-run the worker was dispatched.
- A turn of a child DAG-run continues a named conversation only when the
  child DAG-run is in the workspace of the root DAG-run. Otherwise it fails,
  naming the conversation and both workspaces, since its reply could carry
  what earlier turns saw into another workspace. The server's host checks
  a turn that it runs; the coordinator checks a turn on a worker as it
  starts it.
- A secret that only a child DAG-run declares is not masked in the turns
  of other DAG-runs of the conversation, since the conversation's files
  are unmasked and a run masks only its own secrets and those of its
  parents ([Spec 103](103-step-secrets.md)).
- `GET …/messages` of a conversation step, and `dagu chat show` with it,
  serve the kept turns of the whole conversation, each with the step that
  ran it. `GET …/messages` leaves out a turn whose DAG-run is in a
  workspace the caller cannot see.

### Chat steps on workers

A DAG-run with a chat step, an ask_user step, or a conversation step runs
on a worker that runs chat steps, and every rule of this section holds for
an ask_user step and a conversation step as for a chat step. The
conversation stays with the root DAG-run on the coordinator's host, as on
the server's host. A worker keeps no file of it after a turn. A worker that
dies during a turn removes the files when it starts again
([Files of a turn that died](#files-of-a-turn-that-died)).

```text
worker                         coordinator
turn ── FetchConversation ───▶ start the turn, send the files of the head
CLI runs
     ── KeepConversationTurn ─▶ keep the appended bytes and the turn's record
waiting: the run ends on the worker and holds no slot of it
message ─▶ queued ─▶ any worker that runs chat steps runs the next turn
```

Rules:

- A worker reports in `Poll` and `Heartbeat`, among the connection
  consumers it runs, `chat`. A DAG-run with a chat step goes only to a
  worker that reports it. While the matching workers run every other
  consumer of the run but not chat steps, as workers of an older release
  do, the run waits with the conditions `Runnable` and `WorkerReady` false
  and the reason `NoMatchingWorker`, or the dispatch fails with
  `no worker runs chat steps: upgrade the matching workers`.
- A turn of an `agent.run` or `harness.run` chat step on a worker reads and
  keeps its conversation through two coordinator calls. `FetchConversation`
  starts the turn or reads the head, and streams the files of the head in
  chunks of 64 KiB; the worker checks each file against its size and
  SHA-256. `KeepConversationTurn` streams the turn's masked record and the
  bytes that the turn appended to each file, or releases the turn. The
  coordinator applies both to the store of the root DAG-run, and enforces
  `conversations.max_size` there.
- The coordinator decides whether the active turn that blocks a start is
  stale, by the rule of a turn on the server's host, as
  [Conversations across steps](#conversations-across-steps) states.
- The coordinator accepts a call only from the worker of a DAG-run's
  attempt, with the claim token of its dispatch or the worker's certificate,
  while the attempt's lease is fresh. A call reaches the conversations of
  the root DAG-run of that lease alone. A turn that a call starts, keeps,
  or releases belongs to the attempt of the lease, or to a sub DAG-run
  under the lease's root, never the root itself of a sub DAG-run's lease,
  whose latest status names the caller's worker. Its attempt is the one
  that the latest status of its DAG-run names, checked again when a start
  meets an active turn, so an attempt that a retry replaced cannot
  displace the turn of its successor. It starts only for a step of its
  DAG-run that holds a conversation, a chat, ask_user, or conversation
  step: a node of the latest status, or a step of the attempt's DAG before
  the run reports its nodes. It starts only in that step's conversation,
  and a turn of a named conversation in a sub DAG-run only in the
  workspace of the root DAG-run. Any other turn is refused with
  `PermissionDenied`.
- Before a turn starts, a run on a worker, a sub DAG-run in the worker's
  process included, makes sure that the coordinator holds a status of its
  attempt: until the coordinator accepted one, it pushes the run's status
  first, and the turn fails when that push fails.
- While a kept turn streams its files, the coordinator checks the lease
  again every 10 seconds and once more when the stream ends. A lease that
  is no longer fresh ends the call and keeps nothing.
- Keeping a turn twice keeps it once: a keep of the last kept turn returns
  the head. When the answer to a keep is lost, the worker reads the head,
  which names the last kept turn.
- Each call reads the lease and the conversation's head, and finds the
  root DAG-run's folder as a status report does: it lists the DAG's date
  folders, newest first, until one holds the run. A turn makes three or
  four calls. A start, and a keep or release of the active turn, also
  reads the status of the turn's DAG-run.
- A turn on another worker starts from the files of the last kept turn
  alone: edits that an earlier turn made to the workspace of the run do
  not carry over.
- A `chat.completion` chat step on a worker sends the coordinator its
  messages once after each turn changes them, with the status of the
  step. The coordinator writes them to the run's messages before it
  accepts the status, and fails the report when it cannot. A resumed run
  on a worker gets them with the status that it retries.
- A sub DAG-run in the process of its caller on a worker reads the status
  that it continues from, with those messages, from the coordinator. It does
  so once each time an attempt that retries or resumes its caller runs it.
  The coordinator gives the messages only to the worker of an attempt of the
  same root DAG-run, with the claim token or certificate that a turn needs.
- A worker of a release that cannot continue such a sub DAG-run would start
  it again from its first step. The coordinator refuses its report that the
  sub DAG-run waits, and its reports on one that waited, so the run fails
  there and no turn runs twice.
- A waiting run on a worker ends its process, as on the server's host, and
  releases its lease and slot. The next turn runs on whichever worker that
  runs chat steps claims the resumed run.
- An action on a run that needs a worker is stored also while no such worker
  is up. The run then waits for one: it takes no run slot, starts no process,
  and repeats no `handler_on.wait`, mail, or notification. Its `WorkerReady`
  condition names the labels of the worker, and the answer to the action has
  the same condition as `workerWait`. A stop ends the wait, and the action
  resumes nothing.
  - A root DAG-run that resumes on its own waits as `queued`, in its queue.
  - A root DAG-run that resumes through a sub DAG-run waits as `waiting`, and
    so does each run in between and the sub DAG-run, all in their attempts,
    until a worker is up for the root and for each sub DAG-run on the way that
    runs on a worker of its own. That one needs a worker that matches the
    selector with which its caller last started it, and that can run its
    steps. The scheduler resumes them, through a
    [resume watch](#interrupted-resume), within seconds after such a worker
    starts. A sub DAG-run that resumes alone waits in the same way, alone.
- Without a running scheduler an action that has to wait for a worker is
  refused and undone, and an approval stays stored. The same holds for a run
  that no scheduler resumes: the run of a library DAG, a run that has ended,
  and a sub DAG-run whose root has ended.
- A worker is up while it sends heartbeats and is not being removed. One that
  stopped no longer counts after 5 seconds.
- When the last such worker stops after that check, a resumed sub DAG-run on a
  worker of its own waits for one for `coordinator.worker_wait_timeout`,
  2 minutes by default, while its root runs, as at its first start. It then
  waits again, and so does each run that calls it, with the action stored and
  the other waiting steps unchanged, until a worker is up. The same holds for a
  sub DAG-run between the root and the one that the person acted on. A root
  DAG-run that was dispatched to that worker stays `queued` for the next one
  and keeps its run slot, as any DAG-run dispatched from a queue does. A sub
  DAG-run that only the worker of its agent session can continue fails instead.
- An attempt that fails or is stopped before a worker reports its status
  keeps the message, and a retry answers it.

### The approval gate

A chat step or an ask_user step may have `approval:`. Its gate opens when
the conversation ends: when the chat ends, or after a turn that asked
nothing.

Rules:

- While the chat waits for a message, the step's `approve`, `reject`, and
  `push-back` endpoints fail with `400`.
- Ending the chat leaves the step `waiting` for its approval. A message to
  it then opens the chat again: its next turn answers the message, and the
  chat waits for a message after it. Once the step is approved, a message
  fails with `409`.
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
resumed or, when it was running, went on. While the run [waits for a worker](#chat-steps-on-workers), the
answer also has `workerWait`, the run's `WorkerReady` condition.

Rules:

- A `POST` needs the permission to run the DAG, and for a step of a sub
  DAG-run also the permission to run the root DAG-run, which it can resume.
  It writes an audit entry:
  `dag_step_chat_message` or `dag_step_chat_end`, prefixed with `sub_` for a
  step of a sub DAG-run. The entry of a message holds its size in bytes,
  not its text.
- A `POST` while the step does not wait for a message fails with `409`: a turn
  is pending or runs, or the chat or the run has ended. So does one that the run
  cannot take now, with the reason. A message is pending until its turn ends,
  also while no worker is up for it.
- A `POST` that a running run does not answer within seven seconds fails with
  `504`. The run can still take the action, so a person checks the step first.
- A `POST` whose run needs a worker that is not up, while no scheduler runs to
  resume the run later, fails with `503` and changes nothing.
- A `POST` to a step that is not a chat step fails with `400`. So does a
  message that is empty or longer than 65,536 bytes.
- A run or step that does not exist answers `404`.
- `GET …/messages` serves the messages of a `chat.completion` step, as for
  any `chat.completion` step. For an `agent.run` or `harness.run` chat step
  or conversation step, it serves each kept turn of its conversation as a
  user message, its prompt, and an assistant message, its reply, each with
  `metadata.step`, the step that ran the turn. It leaves out a turn whose
  DAG-run is in a workspace the caller cannot see. It never serves the
  files of a conversation.

The endpoints serve an ask_user step as they serve a chat step.

An MCP client reads what a waiting step waits for and its latest messages with
`dagu_read` `target=run` ([Spec 021](021-mcp-read-tool.md) §Waiting chat
steps), and sends a message or ends the chat with `dagu_execute`
`send_message` and `end_chat` ([Spec 036](036-mcp-execute-tool.md) §Chat
steps), which act as the `POST` endpoints do.

In the run details, a chat step's `step` has `chat: true`, and an ask_user
step's has `askUser: true`. Its node has `chat` once a person acted on it:
`messagePending` while a message waits for the turn that answers it, and
`endedAt` and `endedBy` once the chat ended. An ask_user step whose agent
ended the conversation has `endedAt` alone. The node never holds the text
of a message.

### Interrupted resume

A message, the end of a chat, an approval, a push-back, a rejection in a sub
DAG-run, and an answer to a coding agent's question are each stored before
the run resumes. The process that stores one, the server or `dagu chat`, can
die before the resumed run starts.

Rules:

- The process first places a resume watch, and only then stores the action.
  The watch names the waiting attempt and the step. It holds no part of the
  action. It is kept apart from the queues: it does not queue the run, takes
  no run slot, and appears in no queue list, count, or limit.
- The watch is removed when the action is refused or undone, when the action
  leaves the run waiting, and when a queue, a coordinator, or a retry process
  has taken the resumed run.
- A scheduler leaves a watch alone for one minute, unless the process hands the
  resume over since no worker is up for it. It then reads the run. A
  run whose status shows the action, with no attempt that took it, is
  resumed as the action would have resumed it: a root DAG-run through its
  queue, a sub DAG-run with the runs that wait on it. Any other run is left as
  it is. The watch is then removed.
- A sub DAG-run resumes only while its root waits. While the root runs, the
  watch is kept. Once the root was stopped or has finished, the watch is
  removed, and a sub DAG-run that was left `queued` becomes `aborted`.
- A resume that fails, or whose retry exits before it claims the run, leaves
  the run `waiting` with the action stored. The scheduler tries again after
  30 seconds and doubles each further wait. After six failures it logs an
  error and removes the watch. A person can then continue the run with
  `dagu retry`, and a sub DAG-run with `dagu retry --sub-run-id --step`,
  which names the step to run. A resume under way is not started again.
- A resume that finds no worker for the run is no failure: the watch stays,
  however long that lasts. While such a watch exists, the scheduler reads the
  heartbeats of the workers every 3 seconds, and resumes the run once a worker
  is up for it.
- The run's status alone decides, so an action resumes its run at most once,
  and a stale watch resumes nothing.
- An approval whose resume fails stays stored, and its watch stays with it.
- The scheduler writes no audit entry for the resume. The entry of an action
  is written at most once: a process that dies before it writes the entry
  leaves none.
- Placing a watch is best effort. When its store refuses it, the action
  applies without one.
- The recovery needs a running scheduler that knows resume watches; an older
  one ignores them. No scheduler settles watches of library DAGs, so their
  runs have none. In both cases a person continues the run the same way.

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

- `show` prints the user and assistant messages of the step that
  `GET …/messages` serves, as stored and so masked, each as `<role>:` and
  its text: for an `agent.run` or `harness.run` chat step, the prompt and
  the reply of each kept turn. It then prints the state of the step:
  `Step <step> waits for a message.`, `The chat of step <step> has ended.`,
  or `Step <step> is <status>.` When the run waits for a worker, a line after
  it says so and names the labels of the worker.
- `send` and `end` accept and refuse what the `POST` endpoints accept and
  refuse, with the same reasons, and write the same audit entries when
  audit logging is enabled, as the local OS user. The entry is written when
  the action is applied, not when the resumed run ends.
- When the run resumes, `send` and `end` run its retry in the foreground
  until the run waits again or finishes. `send` then prints the reply of the
  turn it ran and the state of the step. A root DAG-run whose queue is
  configured, or that runs on a worker, is queued for resume instead, and
  the command says so.
- A run that still runs other steps takes the action itself. The command says so
  and returns at once, without the reply.
- The scheduler resumes a run that `send` and `end` cannot: one that waits for
  a worker, and a root DAG-run or a sub DAG-run on a worker that the queue
  cannot resume, as a root that resumes through the step that calls a sub
  DAG-run. The command says so, and which worker the run waits for.
- A resume that is left to the scheduler, in the queue or not, is refused and
  leaves the step as it was when no scheduler runs. So is one that only one
  worker can run, such as the worker of an agent session or of the node that
  the run is bound to, unless it is queued.
- The run of a library DAG is named by the path of its file, and its
  resume runs in the library's stores. A resume of it that would be queued
  is refused and leaves the step as it was, as `dagu retry` refuses it: no
  scheduler reads the queues of library DAGs.
- A sub DAG-run resumes with the root DAG-run that waits on it, so the command
  returns once the root waits again or finishes.
- A retry that fails before it starts the run leaves the step waiting for a
  message, as it was, and the command fails.
- A resumed run that fails, as `dagu retry` reports it, fails the command
  after it prints the state of the step. Otherwise the command exits with
  status 0, also when the run waits again.
- The commands work in the local context only.

## Errors

`dagu validate` refuses the following. For an ask_user step, an error that
names a chat step names an ask_user step.

| Case | Error |
| --- | --- |
| `chat` in a DAG-level `llm` block, with any value | `chat is not valid in a DAG-level llm block` |
| `ask_user` in a DAG-level `llm` block | `ask_user is not valid in a DAG-level llm block` |
| `chat` and `ask_user` on one step | `chat and ask_user cannot be set together` |
| `conversation` in a `chat.completion` step or a DAG-level `llm` block | `conversation is not valid in a chat.completion step` |
| `output_schema` on a chat step | `output_schema is not valid in a chat step` |
| `repeat_policy` on a chat step | `repeat_policy is not valid in a chat step` |
| A chat or ask_user step in `handler_on` | `chat and ask_user steps cannot be used in handler_on.<handler>` |
| A chat or ask_user step in `foreach.steps` | `chat and ask_user steps cannot be used inside foreach.steps` |
| `chat` in DAG-level `harness` defaults | `chat is not valid in DAG-level harness defaults` |
| `ask_user` in DAG-level `harness` defaults | `ask_user is not valid in DAG-level harness defaults` |
| `chat` or `ask_user` in a `fallback` entry | `declare <key> on the step itself` |
| A provider with no conversation adapter | `the provider "<name>" cannot hold a conversation in <action>; use ...` |
| `session` or `fallback` on an `agent.run` or `harness.run` chat step | `<key> is not valid in a chat step` |
| A `harness.run` chat step option or `args` option that selects, forks, or turns off a session | `option_conflict: option "<key>" can select, fork, or turn off a session ...` |
| `--input-format` other than `text` on a `harness.run` chat step, as a key or in `args`: the CLI would ignore the message of each turn | `option_conflict: option "--input-format" makes the CLI read its stdin as other than the text of the prompt ...` |
| A short option in `args` of a `harness.run` chat step that Dagu cannot tell apart | `option_conflict: Dagu cannot tell whether the short option "<option>" ...` |
| An option value of a `harness.run` chat step that starts with `-` | `option_conflict: a value of option "<key>" starts with "-" ...` |
| A variable in `env` or DAG `env` that makes the CLI select, fork, or move a session | `the variable <name> can make the CLI select, fork, or move a session ...` |
| A `harness.run` chat step in a container | `a chat step of harness.run cannot run in a container` |
| A `harness.run` ask_user step option or `args` option that sets the MCP servers or the tool permissions | `option_conflict: option "<key>" can change the MCP servers or the tool permissions of the CLI ...` |
| A short option in `args` of a `harness.run` ask_user step | `option_conflict: Dagu cannot tell whether the short option "<option>" changes the MCP servers ...` |
| An option value of a `harness.run` ask_user step that starts with `-` | `option_conflict: a value of option "<key>" starts with "-" ...` |
| A `conversation` that is no name of 1 to 64 letters, digits, `_`, `.`, or `-` | `conversation must be a name of 1 to 64 letters, digits, '_', '.', or '-' ...` |
| `conversation` in DAG-level `harness` defaults | `conversation is not valid in DAG-level harness defaults` |
| `conversation` in a `fallback` entry | `declare conversation on the step itself` |
| `session` or `fallback` on a conversation step | `<key> is not valid in a conversation step` |
| Two steps of one conversation with different providers | `steps "<a>" and "<b>" name the conversation "<name>" with the providers "<p>" and "<q>" ...` |
| Two steps of one conversation that no `depends` orders | `steps "<a>" and "<b>" name the conversation "<name>" and could run at once ...` |
| A conversation step in `handler_on` | `conversation steps cannot be used in handler_on.<handler>` |
| A conversation step in `foreach.steps` | `conversation steps cannot be used inside foreach.steps ...` |

A turn fails at run time:

| Case | Error |
| --- | --- |
| A child DAG-run in another workspace than its root DAG-run names a conversation | `the conversation "<name>" belongs to the workspace "<root's>" of the root DAG-run, and the DAG-run of the turn is in the workspace "<its own>"`, after `chat:` on the server's host and after `conversation access denied:` on a worker |
| The host cannot record the files of the turn in its data directory | `chat: record the files of the turn: ...` |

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
