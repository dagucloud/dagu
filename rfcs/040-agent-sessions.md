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
  `runtime` (turns, retry), `agentcli` (provider sessions),
  `runtime/builtin/agent`, `runtime/builtin/harness`, `service/coordinator`,
  `service/worker`, `proto`, `api/v1`, `ui`, `specs`, `conformance`, and
  `docs`

## Summary

Let the agent steps of one workflow talk to the same agent. Steps of a root
DAG-run that name a session continue one conversation in one workspace. A
person can send the session a message, or answer a question from the agent,
between turns.

A session lives on the host that ran its first turn, and its later turns run
there. A retry continues the session from where the failed attempt stopped.

The agent never waits inside a turn. When it needs a person, it asks and
ends its turn, and the answer becomes the next turn. Between turns, no
process of the session runs.

## Problem statement

- `agent.run` is stateless by design. The `claude` provider runs with
  `--no-session-persistence`, and the configuration directory and working
  folder of an attempt are removed with the attempt (Spec 091). Each step
  starts with no memory, and context passes between steps only through
  outputs.
- `agent.run` and `harness.run` continue an ACP session only through an ID
  that the DAG passes by hand in `with.session` (Spec 067). The DAG must
  carry the ID between steps, and Dagu keeps neither the conversation nor
  the files that go with it.
- Managed sessions (managed OpenCode, `browser`, `computer`) belong to one
  step and stay on the host that started them, recorded as `OwnerWorkerID`
  (RFC 005, Agent sessions). A later step cannot continue them.
- A person cannot talk to an agent step. No API sends it a message.
  `agent.run` runs its CLIs without prompts and denies permission requests.

A workflow such as "implement, review, revise" either loses the agent's
context between steps, or keeps all of its work in one step.

## Goals

1. Steps of a root DAG-run that name a session continue one conversation and
   work in one workspace.
2. A person can send a session a message, and answer the agent's questions,
   while the root run is active.
3. A retry continues the session, and earlier attempts stay readable.
4. One store holds session state. Existing managed sessions keep theirs.
5. Sessions work on the server's host and on workers, and RFC 039 builds
   isolation on them.

## Non-goals

- Isolation. A session runs with the same trust as an agent step today.
  RFC 039 adds isolation.
- Sessions that outlive their root DAG-run.
- Keeping a session when its host is lost, and rolling a session back for a
  retry. See [Alternatives considered](#alternatives-considered).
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
- **S3.** No turn waits for a person. Waiting happens between turns, when no
  process of the session runs.
- **S4.** Only the session record holds session state. A step refers to its
  turns by ID.
- **S5.** A session turn never writes the step's own working directory.
  Files reach it only through `outputs.patch`.

## Design

### Terms

- **Session.** One workspace and one conversation per provider, keyed by
  root DAG-run and session name.
- **Turn.** One unit of work in a session. A step that names the session
  runs one turn, or more when the agent asks a question. A message from a
  person runs one turn.
- **Base.** The workspace as it was when the session started.
- **Host.** The host that keeps a session's workspace and conversations: the
  server's host or one worker.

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
- Each session step publishes `outputs.patch`: a path to the diff between
  the base and the workspace at the end of the step's last turn.

### Host

The first turn of a session fixes its host:

| First turn runs | Host |
| --- | --- |
| In a DAG-run on the server's host | The server's host |
| In a DAG-run on a worker | That worker |
| In a sandbox (RFC 039) | The worker that runs the sandbox |

Every later turn runs on the same host. A message turn, and a step that
resumes after an answer, go to it with `target_worker_id`, as a managed
session resumes today. A step whose DAG-run runs on another host fails its
turn with an error that names both hosts.

### Providers

A provider supports sessions when its adapter declares two things:

1. how to start a turn that continues a conversation by ID, and how the
   provider reports the ID of a new conversation;
2. which files hold a conversation.

The first providers are `claude` and `codex`, in `agent.run` and in
`harness.run`:

| Provider | Continue | Files of a conversation |
| --- | --- | --- |
| `claude` | `--resume <id>`, without `--no-session-persistence` | Its file under `projects/` of the CLI's configuration directory, in the folder named for the working directory |
| `codex` | `exec resume <id>` | Its rollout file under `sessions/` of `CODEX_HOME` |

In `agent.run`, the configuration directory is the attempt's own (Spec 093).
In `harness.run`, the CLI keeps its own configuration directory, so a
subscription sign-in still works. In both, Dagu places the conversation's
files in that directory before the turn, and moves them back to the
session's directory on the host after the turn.

Exact flags and paths belong to Specs 091 and 067. An adapter that follows a
new CLI version updates its declaration.

### Workspace

Each session has a workspace directory, owned by the session, on its host.
Turns run there, not in the step's working directory.

- **Base.** When the first turn starts, the workspace is created from the
  turn's workspace bundle on a worker, or from a copy of the step's working
  directory on the server's host. The copy is a reflink copy where the file
  system supports one. The host keeps the base to make patches.
- **Later turns** use the session's workspace. Their own working directory
  and bundle are not copied in.
- **Patches.** At the end of every turn, the host makes the diff from the
  base to the workspace, without the paths that a `.gitignore` of a
  repository in the workspace ignores. It stores the diff with the turn's
  DAG-run, as it stores artifacts. A step that wants the session's changes
  reads `outputs.patch`, as the `apply` step above does.
- **Lifetime.** The host keeps the workspace and the conversation files
  until the root run ends, also across its own restarts. When the host is
  lost, the session is lost.

### Masking

The workspace and the conversation files on the host are unmasked, since a
masked conversation cannot be resumed. The API and the UI mask
conversations and patches when they show them, as they mask logs. Reading
them needs the permission to read the run's logs.

### Turns

#### Sources

| Source | Runs as |
| --- | --- |
| A step that names the session | The step itself, in its DAG-run |
| A message from a person | A one-step child DAG-run of the root, on the session's host |

A message turn runs the `with` of the session's latest agent step, with the
message as the prompt. A session with no agent step refuses messages. A
message turn does not change the root run's status.

#### Session record

The session record is stored with the root DAG-run and updated by
compare-and-swap, as manual status changes are today. It holds:

- the name, the host, and the base;
- the conversation ID of each provider;
- the turns: ID, source, step and attempt, state, and any pending question;
- the active turn and the queue of pending turns.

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
4. The step resumes on the session's host and runs a new turn whose prompt
   is the answer.
5. The step ends when one of its turns ends with no pending question.

An agent that keeps working after it asks is not stopped. Its question is
handled when its turn ends.

#### Interruption

A message with `interrupt: true` cancels the active turn. The message runs
next. A step whose turn was cancelled waits, and then resumes with a new
turn that tells the agent to continue its task.

### Retry

A retry of a session step runs a new turn on the session as it is. The
workspace and the conversation keep what the failed attempt did, so the
agent sees what went wrong. This holds for `retry_policy`, a manual retry,
and a retry of a DAG-run that has ended.

- Each attempt's turns stay readable with their logs and patches.
- A retry undoes nothing, inside the session or outside it.

### Restart

`POST …/sessions/{session}/restart` starts a new conversation for each
provider, in the same workspace. The old conversations stay readable.
`agent-session/restart` keeps its meaning for managed sessions.

### API and CLI

| Endpoint | Purpose |
| --- | --- |
| `GET /dag-runs/{name}/{dagRunId}/sessions` | List the sessions of a root run |
| `GET …/sessions/{session}` | Read the record: host, turns, queue, pending questions |
| `GET …/sessions/{session}/turns/{turn}/conversation` | Read a turn's conversation, masked and paged |
| `GET …/sessions/{session}/turns/{turn}/patch` | Read a turn's patch, masked |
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
- the patch of the latest turn;
- a field to send a message.

## Failure behavior

| Event | Result |
| --- | --- |
| A provider without session support, `with.session`, or a session flag in a session step | Validation error |
| A turn on a host other than the session's | The turn fails, naming both hosts |
| The session's host is unavailable | A turn sent to it fails, naming the host. The session continues when the host returns with its workspace |
| The host restarts during a turn | The turn fails. A retry continues the session |
| The session's workspace is gone | The turn fails, and the session is lost |
| A provider writes no conversation file | The turn fails, since the conversation cannot continue |
| A message to an ended session | `409` |
| A question nobody answers | The step waits until it is answered, the run is stopped, or the session ends |

## Performance

- **Per turn.** One patch and a few compare-and-swap writes of the session
  record. A message turn adds one child DAG-run. Cost grows with turns, not
  with DAGs, stored runs, or open tabs.
- **When it stops.** Nothing runs between turns. A waiting step may stop its
  run's process, as waiting steps do today.
- **No polling.** A queued turn is signalled through the existing stop-request
  path, not by polling the record.
- **Bytes sent and stored.** Per turn, one patch from the base, which grows
  with the session's changes. Workspaces and conversations stay on their
  host and are not sent.
- **Request and SSE paths.** Conversations and patches are read when a page
  asks for them, a page at a time. A change to a session record sends one
  invalidation on its run's topic.
- **Hosts.** Each session keeps its workspace, its base, and its
  conversation files on its host until the root run ends.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `session:` is a new step field. An older binary rejects a step with an
  unknown field, so it never runs a session step without its session.
- Steps without `session:` keep their behavior. `agent.run` stays stateless
  for them, and `with.session` keeps its meaning.
- A worker of an older release does not report the consumer `session`, and
  the coordinator sends DAG-runs with session steps only to workers that
  report it.
- Session records are new files with the root DAG-run. Older binaries ignore
  them. After a downgrade, such runs stay readable, and a retry of one fails
  validation.

Phases:

1. Sessions for `claude` and `codex` in `agent.run` and `harness.run`, and
   for `run` steps, on the server's host and on workers. `outputs.patch` and
   retry.
2. Messages, `ask_person`, interruption, the API, the CLI, and the UI.
3. Sandbox hosts, in RFC 039.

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
- Workspaces and conversations are sensitive, as described in
  [Masking](#masking).

## Verification and acceptance criteria

- Two steps that name `main` in one root run: the second agent turn recalls
  a fact from the first and sees its files.
- Two root runs that both name `main` share no files or conversation.
- A message sent during a turn waits for it. With `interrupt`, it cancels the
  turn, and the interrupted step resumes after the message turn.
- An agent that calls `ask_person` leaves its step waiting. After the run's
  process stops, an answer resumes the step on the session's host, and the
  agent receives it.
- A second attempt under `retry_policy` sees the files and the conversation
  of the failed first attempt.
- A turn of a session whose host is unavailable fails, naming the host.
- A session turn leaves the step's own working directory unchanged, and
  `outputs.patch` applies cleanly to it.
- A provider without session support, `with.session`, or `--resume` in a
  session step fails validation.
- Conversations and patches are masked in the API, and reading them needs
  the permission to read logs.

## Alternatives considered

- **Pass session IDs by hand with `with.session`.** Every DAG must carry the
  IDs between steps, and Dagu keeps neither the conversation nor its files.
- **Store messages in Dagu and replay them.** CLIs keep state that a replay
  of messages cannot rebuild, such as tool results and compaction. The
  provider's own files are the unit to keep.
- **Let the agent wait for a person inside a turn.** The agent's process
  must stay alive, which holds a slot or VM while nobody answers and ends
  with the run's process.
- **Work in place in the step's directory.** Turns would change a person's
  files, and the files would stop matching the conversation when a person
  edits them.
- **Make `ir.AgentSession` span steps.** It is the state of one step's live
  managed session. Spanning steps would copy one session's state into many
  nodes.
- **Save the session on the server after every turn.** A session would
  survive the loss of its host, and a retry could roll back to the start of
  a turn. Every turn would upload its changed files and conversation, and
  the server would keep a copy of every workspace. It can come later if
  hosts are lost often enough to need it.
- **Scope sessions to a DAG instead of a root run.** State would cross runs.
  See [Open questions](#open-questions).

## Consequences

- `agent.run` keeps state for the steps that ask for it. Others stay
  stateless.
- Dagu must know where each provider keeps its conversations. A CLI update
  that moves them breaks continuation until the adapter follows. Adapters
  pin CLI versions (Spec 093).
- A host keeps each session's workspace and conversations until the root
  run ends. They can be large and sensitive.
- A session lives on one host. When the host is lost, the session is lost.
- Waiting for people moves out of turns and into steps, which agents and
  workflows must expect.

## Open questions

1. Working in place in a directory that the session does not own, for local
   use.
2. Sessions that span root runs, for long-lived agents.
3. Agents that hold their own state, such as remote ACP agents, in sessions.
4. More providers, and managed OpenCode.
5. A limit on how many questions one step may ask.
6. Limits on session workspaces per host.
7. Saving sessions on the server, so a session survives the loss of its host
   and a retry can roll back.
