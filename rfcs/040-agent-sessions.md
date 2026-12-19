# RFC 040: Agent Sessions

- **Status:** Proposed
- **Date:** 2026-12-19
- **Builds on:** Spec 091 (`agent.run`), Spec 067 (`harness.run`), Spec 093
  (model connections and adapters), and
  [RFC 027](027-retry-child-steps-while-root-runs.md) (requests to a running
  root)
- **Used by:** [RFC 039](039-sandboxed-agent-sessions.md) (sandboxed agent
  sessions)
- **Affected areas:** `spec` (step `session:`), `ir` (session records),
  `runtime` (turns, checkpoints, retry), `agentcli` (provider sessions),
  `runtime/builtin/agent`, `runtime/builtin/harness`, `service/coordinator`
  (checkpoint storage), `service/worker`, `proto`, `api/v1`, `ui`, `specs`,
  `conformance`, and `docs`

## Summary

Let the agent steps of one workflow talk to the same agent. Steps of a root
DAG-run that name a session continue one conversation in one workspace. A
person can send the session a message, or answer a question from the agent,
between turns.

After every turn, Dagu saves the conversation and the changed files on the
server. A session therefore continues on any host that may run it, and a
retry starts a turn again from the state that the turn started with.

The agent never waits inside a turn. When it needs a person, it asks and
ends its turn, and the answer becomes the next turn. Whenever nothing runs,
everything a session needs is at rest on the server.

## Problem statement

- `agent.run` is stateless by design. The `claude` provider runs with
  `--no-session-persistence`, and the configuration directory and working
  folder of an attempt are removed with the attempt (Spec 091). Each step
  starts with no memory, and context passes between steps only through
  outputs.
- `agent.run` and `harness.run` continue an ACP session only through an ID
  that the DAG passes by hand in `with.session` (Spec 067). The conversation
  lives with the agent, so Dagu cannot restore it when it is lost, or take
  it back to an earlier point for a retry.
- Managed sessions (managed OpenCode, `browser`, `computer`) belong to one
  step and stay on the host that started them, recorded as `OwnerWorkerID`.
  When that host is gone, the session is gone (RFC 005, Agent sessions).
- A person cannot talk to an agent step. No API sends it a message.
  `agent.run` runs its CLIs without prompts and denies permission requests.

A workflow such as "implement, review, revise" either loses the agent's
context between steps, or pins the work to one host and one step.

## Goals

1. Steps of a root DAG-run that name a session continue one conversation and
   work in one workspace.
2. A person can send a session a message, and answer the agent's questions,
   while the root run is active.
3. After every turn, the server holds everything needed to continue the
   session. Losing the host that ran a turn loses no work.
4. A retry starts a turn again from the state it started with, and earlier
   attempts stay readable.
5. One store holds session state. Existing managed sessions keep theirs.
6. Sessions work on the server's host and on workers, and RFC 039 builds
   isolation on them.

## Non-goals

- Isolation. A session runs with the same trust as an agent step today.
  RFC 039 adds isolation.
- Sessions that outlive their root DAG-run.
- Managed OpenCode, `browser`, and `computer` steps in sessions.
- Agents that hold their own state, such as remote ACP agents.
  `with.session` keeps serving them.
- Working in place in a directory that the session does not own. See
  [Open questions](#open-questions).
- Permission prompts inside a turn.

## Guarantees

- **S1.** A session is identified by its root DAG-run and its name. Nothing
  is shared between root runs.
- **S2.** A session runs one turn at a time.
- **S3.** No turn waits for a person. Waiting happens between turns, when the
  session's state is on the server.
- **S4.** The checkpoint of a turn is on the server before the next turn of
  the session starts.
- **S5.** A turn starts from the head checkpoint, or from a copy on its host
  that descends from the head checkpoint.
- **S6.** Only the session record holds session state. A step refers to its
  turns by ID.
- **S7.** A session turn never writes the step's own working directory.
  Files reach it only through `outputs.patch`.

## Design

### Terms

- **Session.** One workspace and one conversation per provider, keyed by
  root DAG-run and session name.
- **Turn.** One unit of work in a session. A step that names the session
  runs one turn, or more when the agent asks a question. A message from a
  person runs one turn.
- **Checkpoint.** The conversation and the workspace at the end of a turn,
  stored on the server.
- **Head.** The checkpoint that the next turn starts from.
- **Base.** The workspace as it was when the session started.
- **Branch.** A line of turns that a retry left behind. It stays readable.
- **Placement.** Where the turns of a session run: the server's host,
  workers, or a sandbox class of RFC 039.

### DAG syntax

```yaml
steps:
  - id: implement
    action: agent.run
    session: main
    with:
      provider: claude
      prompt: "Fix issue ${params.ISSUE} and run the tests"

  - id: review
    action: human.task
    with:
      prompt: Review the change

  - id: revise
    action: agent.run
    session: main
    with:
      provider: claude
      prompt: Address the review comments

  - id: test
    run: make test
    session: main

  - id: apply
    run: git apply ${steps.revise.outputs.patch}
```

- `session` is a name, scoped to the root DAG-run. A child DAG that names
  `main` uses the root's `main`.
- `session` is valid on `agent.run` and `harness.run` steps whose provider
  supports sessions (see [Providers](#providers)), and on `run` steps. A
  `run` step works in the session's workspace and has no conversation. Other
  steps, and other providers, reject the field with an error that names the
  supported ones.
- In a session step, Dagu continues the conversation. `with.session` is a
  validation error there. So is a provider flag that selects or turns off a
  session, such as `--resume`, `--continue`, `--session-id`, or
  `--no-session-persistence` for `claude`.
- One session may hold conversations with several providers. They share the
  workspace.
- Each session step publishes `outputs.patch`: a path on the server to the
  diff between the base and the checkpoint of the step's last turn.

### Placement

The first turn of a session fixes its placement:

| First turn runs | Placement |
| --- | --- |
| In a DAG-run on the server's host | The server's host |
| In a DAG-run on a worker | Workers that match that DAG-run's `worker_selector` |
| In a sandbox (RFC 039) | That sandbox class |

Every later turn runs in the same placement. A step whose DAG-run runs
elsewhere fails its turn with an error that names both placements.
`dagu validate` checks the steps of one DAG for the same mismatch.

The host of a turn keeps the session's workspace between turns as a cache.
When the host that ran the previous turn still has a fresh heartbeat, the
next turn goes to it with `target_worker_id`. Otherwise any host of the
placement restores the head checkpoint.

### Providers

A provider supports sessions when its adapter declares three things:

1. how to start a turn that continues a conversation by ID, and how the
   provider reports the ID of a new conversation;
2. which files hold a conversation;
3. how to place those files for a turn in another working directory.

The first providers are `claude` and `codex`, in `agent.run` and in
`harness.run`:

| Provider | Continue | Files of a conversation |
| --- | --- | --- |
| `claude` | `--resume <id>`, without `--no-session-persistence` | Its file under `projects/` of the CLI's configuration directory, in the folder named for the working directory |
| `codex` | `exec resume <id>` | Its rollout file under `sessions/` of `CODEX_HOME` |

In `agent.run`, the configuration directory is the attempt's own (Spec 093).
In `harness.run`, the CLI keeps its own configuration directory, so a
subscription sign-in still works. Dagu places the conversation's file there
before the turn, and collects and removes it after the turn.

Exact flags and paths belong to Specs 091 and 067. An adapter that follows a
new CLI version updates its declaration.

### Workspace

Each session has a workspace directory, owned by the session, on the host
that runs its turns. Turns run there, not in the step's working directory.

- **Base.** When the first turn starts, the workspace is created from the
  turn's workspace bundle on a worker, or from a copy of the step's working
  directory on the server's host. The copy is a reflink copy where the file
  system supports one.
- **Later turns** use the session's workspace. Their own working directory
  and bundle are not copied in.
- **Files back to the workflow.** A step that wants the session's changes
  reads `outputs.patch`, as the `apply` step above does.
- **Cache.** A host keeps the workspace until the root run ends, the host
  restarts, or the host's session cache exceeds its size limit, whichever
  comes first. It drops the least recently used workspace first. Every case
  is safe, since the checkpoint is the state of record.

### Checkpoints

#### Content

A checkpoint holds:

- the manifest of the workspace: each path with its mode and the digests of
  its blocks, without the paths that a `.gitignore` of a repository in the
  workspace ignores;
- the files of each conversation in the session, as their providers declare
  them;
- the patch from the base to the workspace, made by the host that ran the
  turn.

Files are stored in blocks of 1 MiB, addressed by digest. A file that grew
by one turn, as a conversation does, stores only its last block and the new
ones, so storage grows with the size of the session, not with the square of
its turns.

Caches, installed packages, ignored files, and running processes are not
part of a checkpoint.

#### When and where

The host writes a checkpoint at the end of every turn, whether the turn
succeeded, failed, or was cancelled. On a worker, it uploads the blocks that
the server does not have through the coordinator. On the server's host, it
writes them to the store directly. Checkpoints are stored with the root
DAG-run and deleted with it.

`sessions.checkpoint_max` (default 256 MiB) bounds the new content of one
checkpoint, and `sessions.session_max` (default 1 GiB) bounds a session's
total. A turn over either limit fails, naming the size and the largest
paths. The head does not move.

#### Contract

Only a checkpoint is promised to survive a turn. A host's copy of the
workspace is a cache that may be gone at any turn boundary. A turn must work
in a fresh workspace with the checkpoint restored, just as a build must work
on a fresh CI runner.

#### Masking

Checkpoints are stored unmasked, since a masked conversation cannot be
resumed. The API and the UI mask conversations and patches when they show
them, as they mask logs. Reading them needs the permission to read the
run's logs.

### Turns

#### Sources

| Source | Runs as |
| --- | --- |
| A step that names the session | The step itself, in its DAG-run |
| A message from a person | A one-step child DAG-run of the root, in the session's placement |

A message turn runs the `with` of the session's latest agent step, with the
message as the prompt. A session with no agent step refuses messages. A
message turn does not change the root run's status.

#### Session record

The session record is stored with the root DAG-run and updated by
compare-and-swap, as manual status changes are today. It holds:

- the name, the placement, and the base;
- the head checkpoint and the conversation ID of each provider;
- the turns: ID, source, step and attempt, starting checkpoint, resulting
  checkpoint, state, and any pending question, on their branches;
- the active turn and the queue of pending turns;
- the host that ran the last turn.

Node status lists the IDs of a step's turns. Nothing else holds session
state.

Managed sessions (`ir.AgentSession` on a node) are unchanged. Their steps
reject `session:`, so a provider session is never held in both places.

#### One at a time

A turn starts when a compare-and-swap moves it into `active`. Otherwise it
joins the queue. When a turn ends, the next queued turn is signalled to
start the way a stop request reaches a run (RFC 027): through the DAG-run
store for runs on the server's host, and through the coordinator for runs on
workers. Parallel branches that name one session therefore run one after
another.

#### Questions from the agent

An agent in a session turn gets a tool, `ask_person`. It reaches
`agent.run` through the tool bridge of Spec 091, and `harness.run` through
the MCP gateway of Spec 067.

1. A call records the question on the turn and tells the agent that the
   question was delivered and that it should end its turn.
2. When a turn ends with a pending question, its step waits, as a step does
   when it waits for a person today. The run's process may stop.
3. A person answers with a message that names the question in `reply_to`.
4. The step resumes, on any host of the placement, and runs a new turn whose
   prompt is the answer.
5. The step ends when one of its turns ends with no pending question.

An agent that keeps working after it asks is not stopped. Its question is
handled when its turn ends.

#### Interruption

A message with `interrupt: true` cancels the active turn, which ends with a
checkpoint of its state. The message runs next. A step whose turn was
cancelled waits, and then resumes with a new turn that tells the agent to
continue its task.

### Retry

A retry repeats a turn from the state it started with. It does not carry
over anything the failed attempt did.

```text
c0 ─t1─▶ c1 ─t2─▶ c2 ─t3─▶ ✗          (attempt 1, kept as a branch)
                       └─t3─▶ c3      (attempt 2)
```

| Retry | Starts from |
| --- | --- |
| `retry_policy` of a session step | The checkpoint at the start of the turn |
| A host lost during a turn | The checkpoint at the start of the turn |
| A manual retry of a step, with or without downstream steps | The checkpoint before the earliest turn that the retry runs again. Later turns move to a branch |
| A retry of a DAG-run that has ended | As for a manual retry |

- Each attempt is kept on its branch with its conversation, logs, and
  patch. The UI asks for confirmation when a retry moves turns that a person
  sent.
- A host may keep a reflink copy of the workspace from the start of each
  turn and retry from it. Otherwise it restores the checkpoint.
- A retry does not undo what reached the outside, such as a request the
  agent sent or the cost of model calls. Side effects outside the session
  belong in steps that read `outputs.patch`.

### Restart

`POST …/sessions/{session}/restart` starts a new conversation for each
provider, in the same workspace. The old conversations stay readable on
their branch. `agent-session/restart` keeps its meaning for managed
sessions.

### API and CLI

| Endpoint | Purpose |
| --- | --- |
| `GET /dag-runs/{name}/{dagRunId}/sessions` | List the sessions of a root run |
| `GET …/sessions/{session}` | Read the record: placement, turns, branches, queue, pending questions |
| `GET …/sessions/{session}/turns/{turn}/conversation` | Read a turn's conversation, masked and paged |
| `GET …/sessions/{session}/checkpoints/{id}/patch` | Read a checkpoint's patch, masked |
| `POST …/sessions/{session}/messages` | Send a message, with optional `reply_to` and `interrupt`. Returns the turn ID, or `409` when the session has ended |
| `POST …/sessions/{session}/restart` | Start new conversations in the same workspace |

Sending a message or restarting needs the permission to run the DAG and
writes an audit entry. Reading needs the permission to read the run's logs.

```sh
dagu session list <dag> <run-id>
dagu session show <dag> <run-id> <session>
dagu session send <dag> <run-id> <session> "<message>" [--reply-to <id>] [--interrupt]
dagu session diff <dag> <run-id> <session>
```

### UI

A session step shows its session, its turns, and any pending question with
a field to answer it. A session panel shows:

- the conversation across turns, from steps and from people;
- pending questions;
- the patch of the head checkpoint;
- branches left by retries;
- a field to send a message.

## Failure behavior

| Event | Result |
| --- | --- |
| A provider without session support, `with.session`, or a session flag in a session step | Validation error |
| A turn outside the session's placement | The turn fails, naming both placements |
| The host lost during a turn | The turn is retried from its starting checkpoint on a host of the placement. The run records the interruption |
| A checkpoint over a limit | The turn fails, naming the size and the largest paths. The head does not move |
| A provider writes no conversation file | The turn fails, since the conversation cannot continue |
| A checkpoint fails to restore | The turn fails. The head does not move |
| A message to an ended session | `409` |
| A question nobody answers | The step waits until it is answered, the run is stopped, or the session ends |

## Performance

- **Per turn.** One checkpoint, which uploads only blocks the server does not
  have, and a few compare-and-swap writes of the session record. A message
  turn adds one child DAG-run. Cost grows with turns, not with DAGs, stored
  runs, or open tabs.
- **When it stops.** Nothing runs between turns. A waiting step may stop its
  run's process, as waiting steps do today.
- **No polling.** A queued turn is signalled through the existing stop-request
  path, not by polling the record.
- **Bytes sent and stored.** Per turn, the new blocks: usually the growth of
  the conversation and the changed files. Storage per session is its
  distinct blocks, bounded by `session_max`.
- **Request and SSE paths.** Conversations and patches are read when a page
  asks for them, a page at a time. A change to a session record sends one
  invalidation on its run's topic.
- **Hosts.** Session workspaces are bounded by the session cache size of each
  host.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `session:` is a new step field. An older binary rejects a step with an
  unknown field, so it never runs a session step without its session.
- Steps without `session:` keep their behavior. `agent.run` stays stateless
  for them, and `with.session` keeps its meaning.
- A worker of an older release does not report the consumer `session`, and
  the coordinator sends DAG-runs with session steps only to workers that
  report it.
- Session records and checkpoints are new files with the root DAG-run. Older
  binaries ignore them. After a downgrade, such runs stay readable, and a
  retry of one fails validation.

Phases:

1. Sessions for `claude` and `codex` in `agent.run` and `harness.run`, and
   for `run` steps, on the server's host and on workers. Checkpoints,
   `outputs.patch`, and retry.
2. Messages, `ask_person`, interruption, the API, the CLI, and the UI.
3. Sandbox placement, in RFC 039.

## Security

- A session adds no isolation. An agent in a session can reach what an agent
  step can reach today. Its workspace is readable only by the host's Dagu
  user.
- Whatever influenced the agent stays in its conversation for later turns of
  the same session. It never crosses root runs.
- A message is a prompt. Anyone who can send one can steer the agent with
  the step's tools and connection, so sending needs the permission to run
  the DAG and is audited.
- Questions from the agent are untrusted text, shown as plain text.
- Checkpoints are sensitive, as described in [Masking](#masking).

## Verification and acceptance criteria

- Two steps that name `main` in one root run: the second agent turn recalls
  a fact from the first and sees its files.
- Two root runs that both name `main` share no files or conversation.
- A message sent during a turn waits for it. With `interrupt`, it cancels the
  turn, and the interrupted step resumes after the message turn.
- An agent that calls `ask_person` leaves its step waiting. After the run's
  process stops and the host that ran the turn is gone, an answer resumes
  the step on another host, and the agent receives it.
- Killing the host during a turn retries the turn from its starting
  checkpoint.
- A second attempt under `retry_policy` sees neither the files nor the
  conversation of the failed first attempt.
- A manual retry of an earlier step moves later turns to a branch, and they
  stay readable.
- A session turn leaves the step's own working directory unchanged, and
  `outputs.patch` applies cleanly to it.
- Storage for a 50-turn conversation grows linearly with its size.
- A provider without session support, `with.session`, or `--resume` in a
  session step fails validation.
- Conversations and patches are masked in the API, and reading them needs
  the permission to read logs.

## Alternatives considered

- **Pass session IDs by hand with `with.session`.** The agent holds the
  state, which is lost with its host and cannot be taken back for a retry.
  Every DAG must also carry the IDs between steps.
- **Store messages in Dagu and replay them.** CLIs keep state that a replay
  of messages cannot rebuild, such as tool results and compaction. The
  provider's own files are the unit to keep.
- **Let the agent wait for a person inside a turn.** The agent's process
  must stay alive, which cannot survive the loss of its host, holds a slot
  or VM while nobody answers, and leaves no clean point to retry from.
- **Work in place in the step's directory.** A restore for a retry or a
  resume would overwrite a person's files, or files would not match the
  conversation.
- **Make `ir.AgentSession` span steps.** It is the state of one step's live
  managed session. Spanning steps would copy one session's state into many
  nodes.
- **Address whole files.** A conversation that grows every turn would be
  stored again every turn.
- **Scope sessions to a DAG instead of a root run.** State would cross runs.
  See [Open questions](#open-questions).

## Consequences

- `agent.run` keeps state for the steps that ask for it. Others stay
  stateless.
- Dagu must know where each provider keeps its conversations. A CLI update
  that moves them breaks continuation until the adapter follows. Adapters
  pin CLI versions (Spec 093).
- The server stores conversations, which can be large and sensitive.
- Waiting for people moves out of turns and into steps, which agents and
  workflows must expect.

## Open questions

1. Working in place in a directory that the session does not own, for local
   use.
2. Sessions that span root runs, for long-lived agents.
3. Agents that hold their own state, such as remote ACP agents: whether Dagu
   can fork or roll them back, or they stay outside sessions.
4. More providers, and managed OpenCode.
5. A limit on how many questions one step may ask.
6. Limits on session storage per server.
