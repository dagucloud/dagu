# RFC 040: Agent Conversations

- **Status:** Proposed
- **Date:** 2026-12-19
- **Builds on:** Spec 091 (`agent.run`), Spec 067 (`harness.run`), Spec 093
  (model connections and adapters), and Spec 031 (human tasks)
- **Used by:** [RFC 039](039-sandboxed-agent-sessions.md) (sandboxed agent
  sessions)
- **Affected areas:** `spec` (`with.chat` and `with.conversation`), `ir`
  (conversation records), `runtime` (turns, waiting, retry), `agentcli`
  (provider conversations), `runtime/builtin/agent`,
  `runtime/builtin/harness`, `service/worker`, `api/v1`, `ui`, `specs`,
  `conformance`, and `docs`

## Summary

Let a person talk with an agent inside a workflow. A chat step runs the
agent on its prompt, shows the reply, and waits. The person answers, and the
agent continues the same conversation. When the person approves, the step
succeeds and the workflow moves on.

Steps that name the same conversation continue it, so a later step works
with what the person and the agent agreed on.

The agent never waits inside a turn. Between turns, no process of the step
runs, and the run waits as it waits for a human task.

## Problem statement

- No step lets a person talk with an agent. `human.task` collects a form, and
  `agent.run` runs one prompt with no person in the loop.
- To change an agent's work, a person pushes back to an earlier step
  (Spec 031). The agent then starts again with no memory of the first round
  or of the person's reasons.
- `agent.run` is stateless by design. The `claude` provider runs with
  `--no-session-persistence`, `codex` runs with `--ephemeral`, and the
  configuration directory of an attempt is removed with the attempt
  (Spec 091). Context passes between steps only through outputs.
- A DAG continues a session only through an ID that it carries by hand:
  `with.session` for an ACP agent, or `--resume` in `with.args` of a
  `harness.run` step (Spec 067). Nothing ties the session to its run, so
  two runs can continue the same one.

## Goals

1. A person can talk with an agent in a step, turn by turn, and decide when
   the step is done.
2. Steps of a root DAG-run that name a conversation continue it.
3. Waiting for a person holds no process and no worker slot.
4. Conversations work on the server's host and on workers, and RFC 039
   builds isolation on them.

## Non-goals

- Isolation. A chat step runs with the same trust as an agent step today.
  RFC 039 adds isolation.
- Conversations that outlive their root DAG-run.
- Keeping a conversation when its host is lost.
- Interrupting a turn that runs.
- Messages to an agent that no step waits for.
- Managed OpenCode, `browser`, and `computer` steps, and agents that hold
  their own state, such as remote ACP agents. `with.session` keeps serving
  ACP agents.

## Guarantees

- **S1.** A conversation is identified by its root DAG-run and its name. It
  is never shared between root runs.
- **S2.** A conversation runs one turn at a time.
- **S3.** No process of a chat step runs while it waits for a person.
- **S4.** A chat step succeeds only when a person approves it.

## Design

### Terms

- **Conversation.** One agent's conversation with one provider, keyed by
  root DAG-run and name.
- **Turn.** One run of the agent's CLI on one prompt in a conversation.
- **Chat step.** An agent step that waits for a person after each turn.
- **Host.** The host that keeps a conversation: the server's host or one
  worker.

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

- `with.chat: true` makes an `agent.run` or `harness.run` step a chat step.
- `with.conversation` is a name, scoped to the root DAG-run. A child DAG
  that names `main` uses the root's `main`. A chat step without
  `conversation` has a conversation of its own.
- Both keys are valid only when the step's provider supports conversations
  (see [Providers](#providers)). Other providers reject them with an error
  that names the supported ones. DAG-level defaults, such as `harness:`,
  refuse both, since every step would share them.
- Steps that name one conversation use the same provider.
- In a chat or conversation step, these are validation errors:
  `with.session`; `fallback`, since a fallback provider has another
  conversation; and an option of the CLI that the provider's adapter
  refuses (see [Providers](#providers)).
- `output_schema` is a validation error in a chat step.
- Steps of one DAG that name the same conversation must be ordered by
  `depends`. Two that could run at once are a validation error.

`chat` and `conversation` are keys of `harness.run` (Spec 067). They never
pass to the CLI, and a config with `with.args` can hold them.

### Chat steps

```text
start ─▶ turn (prompt) ─▶ waiting ─┬─ message ─▶ turn (message) ─▶ waiting
                                   ├─ approve ─▶ succeeded
                                   └─ reject  ─▶ failed
```

1. The step runs its first turn with `prompt`.
2. When a turn ends, the step waits, as a human task waits (Spec 031): its
   run becomes `waiting` when nothing else runs, its process may exit, and a
   run on a worker releases its slot. The reply is the result of the turn.
3. A person sends a message. The run resumes on the conversation's host,
   and the step runs a turn with the message as its prompt. Every turn uses
   the step's `with` as it was resolved when the step started.
4. A person approves. The step succeeds, and its outputs are those of its
   last turn.
5. A person rejects, with an optional reason. The step fails with that
   reason.

A message, an approval, or a rejection is accepted only while the step
waits. While a turn runs, or after the step has ended, it gets `409`.

`timeout_sec` limits each turn. A waiting chat step waits as long as a human
task does, until a person acts or the run is stopped.

### Conversations across steps

A step that names a conversation continues it. In the example, `implement`
starts with the whole discussion of `plan` in its context.

A conversation's first turn fixes its host. Later turns run there. A run
that resumes for a chat step goes to that host with `target_worker_id`, as a
managed agent session resumes today. A turn that starts on another host,
such as in a child DAG-run on another worker, fails with an error that names
both hosts.

The conversation record is stored with the root DAG-run and updated by
compare-and-swap. It holds the name, the provider, the host, the provider's
ID of the conversation, and the active turn. A turn starts only when a
compare-and-swap makes it the active turn. A turn that finds another one
active, such as in a child DAG-run, fails with an error that names the
conversation.

### Providers

A provider supports conversations when its adapter declares:

1. how a turn starts a conversation, and how one continues it by ID;
2. how Dagu learns the ID of a new conversation, by a means that the
   step's options cannot change;
3. which files hold a conversation, and how to place them for a turn in
   another working directory;
4. the options of the CLI that a conversation step refuses: those that
   select, fork, or turn off a session, or move the CLI to another working
   directory.

The first providers are `claude` and `codex`:

| Provider | Start | Continue | Refused options, for example | Files of a conversation |
| --- | --- | --- | --- | --- |
| `claude` | `--session-id <id>`, an ID that Dagu picks | `--resume <id>` | `--resume`, `--continue`, `--session-id`, `--fork-session`, `--no-session-persistence`, `--worktree` | Its file under `projects/` of the CLI's configuration directory, in the folder named for the working directory |
| `codex` | The ID of the one rollout file in the attempt's `CODEX_HOME` | `resume <id>` and the prompt, after every option | `--ephemeral`, `--worktree`, `--cloud` | Its rollout file under `sessions/` of `CODEX_HOME` |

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
subscription sign-in still works. In both, Dagu places the conversation's
files in that directory before a turn, and moves them to the
conversation's directory on the host after the turn.

In `harness.run`, `codex` shares `CODEX_HOME` with other runs, so a new
rollout file there does not show which conversation it holds (see
[Open questions](#open-questions)).

Exact flags and paths belong to Specs 091 and 067. An adapter that follows a
new CLI version updates its declaration.

### Working directory

A turn runs its CLI where Spec 091 and Spec 067 run it today: in the step's
working directory, or for an `agent.run` step with no built-in tool, in a
folder of its own. That folder belongs to the conversation, so every turn of
the conversation uses the same one. Turns of one conversation may run in
different directories, such as a chat step with no built-in tool and a later
step with tools, and the adapter places the conversation for each.

The host keeps the conversation's folder, its files, and on a worker the
run's workspace, until the root run ends. They survive the host's restarts.
When the host is lost, the conversation is lost.

### Retry

A retry runs a turn again in the conversation as it is. The conversation and
the files keep what the failed attempt did, so the agent sees what went
wrong.

- A retry of a chat step whose turn failed runs that turn's prompt again.
- A retry of a step that had succeeded, by hand or after a push-back of
  Spec 031, runs its `prompt` again in the same conversation.

### Masking

The conversation files on the host are unmasked, since a masked
conversation cannot be resumed. Each turn writes its prompt and its reply to
the step's log, which the API and the UI mask as they mask any log.

### API and CLI

| Endpoint | Purpose |
| --- | --- |
| `GET …/steps/{stepName}/messages` | Read the conversation of a chat step: each prompt and reply, masked |
| `POST …/steps/{stepName}/messages` | Send a message to a waiting chat step |
| `POST …/steps/{stepName}/approve` | Approve a waiting chat step |
| `POST …/steps/{stepName}/reject` | Reject a waiting chat step, with an optional reason |

The paths are under `/dag-runs/{name}/{dagRunId}`, and under
`…/sub-dag-runs/{subDAGRunId}` for a step of a child DAG-run. The `GET`
endpoint exists for chat completion steps today and now also serves chat
steps.

Sending, approving, and rejecting need the permission to run the DAG and
write an audit entry. Reading needs the permission to read the run's logs.

```sh
dagu chat show    --run-id <id> --step <step> <dag>
dagu chat send    --run-id <id> --step <step> <dag> "<message>"
dagu chat approve --run-id <id> --step <step> <dag>
dagu chat reject  --run-id <id> --step <step> <dag> [--reason <text>]
```

### UI

A waiting chat step shows its conversation, a field to send a message, and
buttons to approve and reject. While a turn runs, the step shows the turn's
log as it shows any running step, and the field is disabled. A run's status
lists its waiting chat steps, as it lists waiting human tasks.

## Failure behavior

| Event | Result |
| --- | --- |
| `chat` or `conversation` with an unsupported provider or in DAG-level defaults, steps of one conversation with different providers, or `with.session`, `fallback`, `output_schema`, an option that the adapter refuses, or a short option where they are refused | Validation error |
| Two steps of one conversation that could run at once | Validation error |
| A message, approval, or rejection while a turn runs or after the step ended | `409` |
| A turn fails | The step fails, and its retry policy applies |
| A turn that starts on another host than the conversation's | The turn fails, naming both hosts |
| A turn that starts while another turn of the conversation is active | The turn fails, naming the conversation |
| A message to a chat step whose host is unavailable | `409`, naming the host |
| The conversation's host is lost | The conversation is lost. Its waiting chat step can still be rejected |
| A provider writes no conversation file | The turn fails, since the conversation cannot continue |

## Performance

- **Per turn.** One run of the CLI, as an agent step does today, a few file
  moves of the conversation on the host, and one compare-and-swap write of
  the conversation record.
- **When it stops.** Between turns, no process runs. A waiting chat step
  holds no process and no worker slot, as a human task does.
- **No polling.** A message resumes the run through the API, as a human task
  completion does. Nothing reads the conversation record on a tick.
- **Bytes sent and stored.** Each turn adds its prompt and reply to the
  step's log. Conversation files stay on their host and are not sent.
- **Request and SSE paths.** The conversation is read from the step's log
  when a page asks for it. A turn's end updates node status, which sends the
  existing invalidation on its run's topic.
- **Hosts.** Each conversation keeps its files and its folder on its host
  until the root run ends.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `agent.run` has a closed `with`, so an older binary rejects `chat` and
  `conversation`.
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
- Conversation records are new files with the root DAG-run. Older binaries
  ignore them. After a downgrade, such runs stay readable, and a retry of
  one fails validation.

Phases:

1. Chat steps for `claude` in `agent.run` and `harness.run`, and for
   `codex` in `agent.run`, on the server's host and on workers, with the
   API, the CLI, and the UI.
2. Conversations across steps.
3. `codex` in `harness.run`, once Dagu can learn the ID of its new
   conversation.
4. Sandbox hosts, in RFC 039.

## Security

- A chat step adds no isolation. Its agent can reach what an agent step can
  reach today.
- A message is a prompt. Anyone who can send one can steer the agent with
  the step's tools and connection, so sending needs the permission to run
  the DAG and is audited. Approvals and rejections are audited too.
- Whatever influenced the agent stays in its conversation for later turns.
  It never crosses root runs.
- A conversation step refuses session options, so it cannot continue a
  conversation of another run by ID. Other steps on the host run as the
  same user and can read the files, as today. RFC 039 isolates them.
- Replies are untrusted text, shown as plain text.
- Conversation files on the host are readable only by the host's Dagu user.

## Verification and acceptance criteria

- A chat step runs its first turn and waits. A foreground local run then
  exits, and a run on a worker releases its slot.
- A message resumes the step, the agent recalls the earlier turns, and the
  step waits again.
- An approval ends the step with the outputs of its last turn, and the
  next step starts. A rejection fails the step with its reason.
- A message, approval, or rejection during a turn or after the step ended
  gets `409`.
- On a worker, a resumed chat step runs on the same worker. With that worker
  unavailable, a message gets `409` that names it.
- A step that names the conversation of a finished chat step recalls the
  discussion.
- Two root runs that both name `main` share no conversation.
- Two steps of one conversation that could run at once fail validation, and
  so do two with different providers.
- A retry after a failed turn sees the conversation and files of the failed
  attempt.
- `with.session`, `fallback`, `output_schema`, or `--resume` in
  `with.args` or as a key, where refused, fails validation. `-r` fails with
  an error that asks for the long form.
- A `harness.run` chat step passes its `with.args` on every turn.
- Prompts and replies are masked in the API, and reading them needs the
  permission to read logs.

## Alternatives considered

- **A human task with push-back to an agent step.** It works today, but each
  round starts the agent with no memory, and every round runs the steps
  after the rewound one again.
- **Step-level `chat:` and `session:` fields.** Options of one action belong
  in its `with`, next to the others.
- **`with.session` for the name.** It already holds the ID of an ACP
  session.
- **Messages to a conversation from outside any step.** Each message would
  run in a child DAG-run with the settings of some earlier step, turns would
  need a queue, and the workflow would not know when the person is done.
- **An `ask_person` tool.** In a chat step every turn already ends with the
  person.
- **Let the agent wait for a person inside a turn.** The agent's process
  must stay alive, which holds a slot or VM while nobody answers and ends
  with the run's process.
- **Save the conversation and the files on the server after every turn.**
  A conversation would survive the loss of its host, and a retry could roll
  back. Every turn would upload its changes, and the server would keep a
  copy of each workspace. It can come later if hosts are lost often enough.
- **Store messages in Dagu and replay them.** CLIs keep state that a replay
  of messages cannot rebuild, such as tool results and compaction. The
  provider's own files are the unit to keep.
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
- A conversation lives on one host until its root run ends. When the host is
  lost, the conversation is lost.

## Open questions

1. How Dagu learns the ID of a new `codex` conversation in `harness.run`,
   where `CODEX_HOME` is shared with other runs and `with.args` can change
   the CLI's output.
2. Structured output for a chat step: a final turn under `output_schema`
   when the person approves.
3. Interrupting a turn that runs.
4. Conversations that span root runs, for long-lived agents.
5. More providers, ACP agents, and managed OpenCode.
6. Keeping a conversation when its host is lost.
