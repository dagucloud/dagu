# Spec 091: Agent Node

An agent node is a workflow step that gives a task to a coding agent, such as Claude Code or Codex,
and returns the agent's answer to the workflow. In YAML, it is a step with `action: agent.run`.

## Scope

This spec defines:

- the keys of an `agent.run` step
- which agents a step can run, and how they differ
- how the agent gets its prompt, its tools and its skills
- the result, the list of tool calls and the failure kinds that later steps can use
- what changes when the step runs on a worker
- how the editor shows the step

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `harness.run`, which runs an agent with options that the author writes, and the `harnesses` block | [Spec 067](067-harness.md) |
| `chat.completion`, which calls a model with no agent program | [Spec 059](059-chat-completion.md) |
| The entries of `dags` and `tools`, and an MCP server written in the DAG file | [Spec 090](090-agent-tools.md) |
| Model connections, and the keys `connection`, `model` and `effort` | [Spec 093](093-model-connections.md) |
| The path of a model request, and why one is refused | [Spec 094](094-ai-gateway.md) |
| The key `mcp_servers` | [Spec 095](095-mcp-servers.md) |
| The files and the format of a skill | [Spec 096](096-skills.md) |
| Which steps get a secret | [Spec 103](103-step-secrets.md) |
| Sandboxes | [Spec 117](117-sandbox.md) |
| Steps that chat with a person, ask a question or continue a conversation | [Spec 114](114-agent-conversations.md) |

## Goal

Each coding agent is a program with its own options, its own output format and its own way to fail.
An agent node hides these differences. The author writes the same keys for every agent. The workflow
gets the same things back:

- a result, with named fields when the author asks for them
- the list of the tools that the agent called
- a failure kind, which tells a rejected sign-in and a rate limit from any other error

In this example, an agent reviews a patch, and the next step reads its verdict:

```yaml
steps:
  - id: review
    action: agent.run
    output_schema:
      type: object
      additionalProperties: false
      properties:
        verdict: { type: string, enum: [accept, reject] }
      required: [verdict]
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Review the patch in change.patch. Reject it when it has a defect.
      tools:
        builtin: { read: true, search: true }

  - id: check
    depends: [review]
    env:
      - VERDICT: ${steps.review.outputs.verdict}
    run: test "$VERDICT" = accept
```

`team-anthropic` is the name of a model connection. The agent only gives its verdict. The step
`check`, which Dagu runs, decides whether the workflow goes on. An agent never decides whether its
own result passes.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Child run**: a run of a DAG that a step of another run starts.
- **Agent CLI**: a coding agent that runs as a command-line program.
- **Built-in CLI**: an agent CLI that Dagu knows by name, such as `claude`.
- **Provider**: the agent that a step names in the key `provider`.
- **Attempt**: one run of the agent for a step. A step makes one attempt, and one more for each
  entry of `fallback` that it needs. A retry of the step starts again with a new attempt.
- **Turn**: one request of the agent to its model. An agent that calls a tool needs another turn to
  read the result of the tool.
- **Model connection**: a model API and its key, stored in Dagu under a name.
- **MCP server**: a program that offers tools to an agent through the Model Context Protocol.
- **MCP gateway**: the part of Dagu that stands between the agent and the MCP servers of a step. It
  holds their credentials, so the agent never sees them.
- **Dagu user**: the operating system user of the Dagu process that runs the step.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.

## The action

The step has `action: agent.run`. Its `with` takes these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `provider` | string | Required. The agent to run. See [Choosing a provider](#choosing-a-provider). |
| `connection`, `model`, `effort` | string | The model connection, the model and how hard the model thinks. See [Model](#model). |
| `prompt` | string | The task. The step has either `prompt` or `prompt_files`. |
| `prompt_files` | list | Files whose text is the task, as in [Spec 067](067-harness.md#prompt-files). |
| `stdin` | string | More text for the agent, such as the output of an earlier step. It follows the prompt after a blank line. |
| `system` | string | Instructions that the agent adds to its own. |
| `args` | list | Extra command-line arguments for the agent CLI. See [Arguments for the CLI](#arguments-for-the-cli). |
| `tools` | map | The tools of the agent CLI itself that the agent can use. See [Built-in tools](#built-in-tools). |
| `dags` | list | DAGs that the agent can start as tools. See [Tool bridge](#tool-bridge). |
| `mcp_servers` | list | MCP servers whose tools the agent can use. See [MCP servers](#mcp-servers). |
| `skills` | list | Names of skills that the agent can read. See [Skills](#skills). |
| `max_tool_iterations` | integer | The most turns in one attempt. See [Limits on turns and tool calls](#limits-on-turns-and-tool-calls). |
| `max_tool_calls` | integer | The most calls through the tool bridge in one attempt. See [Limits on turns and tool calls](#limits-on-turns-and-tool-calls). |
| `fallback` | list | Other providers to try after a failed attempt. See [Fallback](#fallback). |
| `session`, `session_config` | string, list | The session that an ACP agent continues, and its settings. See [Text agents and ACP agents](#text-agents-and-acp-agents). |
| `chat`, `ask_user` | boolean | Let a person talk with the agent, or answer its questions, as in [Spec 114](114-agent-conversations.md#chat-steps). Only `claude` and `codex` take them. |
| `conversation` | string | The name of a conversation that several steps share, as in [Spec 114](114-agent-conversations.md#conversations-across-steps). Only `claude` and `codex` take it. |

An unknown key, a repeated key or a value of the wrong type is a validation error that names the key.

Two step keys have rules of their own:

- `output_schema` asks for a result with named fields. See [Typed result](#typed-result).
- `secrets` is not valid. An agent node gets no secret ([Spec 103](103-step-secrets.md#the-key)).

Other step keys, such as `timeout_sec`, `retry_policy`, `repeat_policy` and `preconditions`, work as
on any step. [Retry after a failure](#retry-after-a-failure) has the one exception.

### Where an agent node can run

An agent node can be a step, or a handler of `handler_on`. These places are validation errors:

- the body of a `foreach` step
- a DAG with `type: agent`
- a container, set by `container` on the step or on the DAG

With the key `sandbox`, on the step or on the DAG, the agent runs in a sandbox: an isolated Linux
environment on the host of the step. The keys of the step mean the same there.
[Spec 117](117-sandbox.md#agents) defines where the agent CLI comes from and what it can see.

## Providers

### Choosing a provider

`provider` names a built-in CLI, or an entry of `harnesses`, the block of a DAG that adds other
agents. The name decides how Dagu works with the agent:

| Name | Kind of agent |
| --- | --- |
| `claude`, `cline`, `codex`, `copilot`, `deepseek`, `droid`, `gemini`, `goose`, `kilo`, `opencode`, `pi`, `qwen` | [Driven provider](#driven-providers) |
| `aider`, `amp`, `antigravity`, `cursor`, `grok`, `kiro`, `omp` | [Text agent](#text-agents-and-acp-agents) |
| An entry of `harnesses` with no `protocol` | [Text agent](#text-agents-and-acp-agents) |
| An entry of `harnesses` with `protocol: acp` | [ACP agent](#text-agents-and-acp-agents) |

An entry of `harnesses` that has the name of a built-in CLI replaces it.

The name is literal. A reference such as `${PROVIDER}` is a validation error, since the keys that a
step can have depend on the provider. Any other name is an error too:

```text
field 'with.provider': the provider is neither a built-in CLI ("aider", "amp", ...) nor an entry of harnesses
```

A step or a handler can come from the base config, which many DAGs share. Dagu checks its provider
again in each DAG. When an entry of `harnesses` in the DAG changes which agent the name selects, the
DAG fails validation:

```text
the provider "<name>" selects another agent in this DAG than in its base config
```

### Driven providers

Dagu knows a driven provider well enough to control it. In each attempt, a driven provider:

- runs the task without a terminal and ends by itself
- ignores the user's own setup of the CLI: its settings, instructions, MCP servers and skills. Without a
  model connection, `claude` and `codex` use only the [sign-in](#model) of the user.
- gives the agent only the tools that the step names. Any other tool of the CLI writes no file, runs
  no command and opens no connection.
- reports the result, each tool call and how the attempt ended

[Differences between driven providers](#differences-between-driven-providers) lists what a single
provider does in its own way.

### Text agents and ACP agents

Dagu runs these agents without control over their tools. Such an agent uses the tools and the
permissions of its own setup, and Dagu does not see its tool calls.

A **text agent** is a CLI that prints its answer. Its output is the result:

- An exit code other than 0 fails the attempt.
- An output over 64 MiB fails the attempt.
- On a model connection, the attempt also fails when the last model request failed, even if the CLI
  exits with 0.

An **ACP agent** speaks the Agent Client Protocol. A local ACP agent runs on the host of the step,
and a remote one is reached over the network. The text of its answer is the result:

- Dagu denies each permission that the agent asks for. The one exception is a tool of the step's own
  `mcp_servers`.
- `session` is the ID of an earlier session to continue. It can come from the output `session_id` of
  an earlier step ([Spec 067](067-harness.md#session-continuation)).
- `session_config` sets options of the session before the prompt
  ([Spec 067](067-harness.md#session-configuration)).

### Capabilities

A key works only with a provider that supports it. What a key needs from its provider is called a
capability:

| Key | Needed capability | Providers that have it |
| --- | --- | --- |
| `system` | a system channel | Every driven provider except `deepseek` |
| `tools` | control of its built-in tools | Every driven provider |
| `dags`, `max_tool_calls` | a tool bridge | Every driven provider |
| `max_tool_iterations` | a turn limit | Every driven provider |
| `mcp_servers` | an MCP gateway | Every driven provider, and a local ACP agent |
| `connection`, `model`, `effort` | a model adapter | Every driven provider, and `aider` |
| `skills` | a skill delivery | Every provider except a remote ACP agent |
| `args` | a command line | Every provider except a remote ACP agent |
| `session`, `session_config` | an ACP session | An ACP agent |

A key that the provider does not support is a validation error, even when its value is empty. The
error uses the names of the table:

```text
field 'with.<key>': the provider "<provider>" lacks <capability>, which <key> needs
```

### Working directory

A driven provider works in a new, empty folder, so it sees no file of the project by accident. Dagu
removes the folder after the attempt. When the step turns on a [built-in tool](#built-in-tools), the
agent works in the working directory of the step instead.

A text agent and an ACP agent always work in the working directory of the step.

## Model

A driven provider and `aider` can use a model connection. Dagu then gives the agent access to the model,
but never the key. The connection and the model come from the step, or from the `llm` block of the DAG.
[Spec 093](093-model-connections.md#keys) defines the order, and the effort levels that each CLI
accepts.

With no connection from either place:

- `claude` and `codex` run on the sign-in that the CLI has on the host.
  [Spec 093](093-model-connections.md#the-own-sign-in-with-agentrun) defines what such a step needs.
- Any other driven provider and `aider` fail validation with `connection_required`. So do `claude` and
  `codex` in a sandbox.

Every other provider always runs on its own sign-in on the host. Where the configuration sets
`ai.require_connections: true`, a step on an own sign-in fails with `connection_required` before the run
starts.

## Prompt and other text

`prompt`, `stdin`, `system`, each string of `args` and the text of `prompt_files` can hold value
references, such as `${steps.<id>.outputs.<name>}` ([Spec 003](003-value-resolution.md)). Dagu
replaces each reference when the step starts. It runs no command that the text holds.

The agent `amp`, and an agent of `harnesses` that takes its prompt as an argument or a flag, read
`stdin` from their standard input. Every other agent gets it after the prompt and a blank line.

The text must not hold a secret, because the model and the logs of the CLI get it. A reference to a
secret is a validation error. When a resolved value turns out to hold a secret of the run, the step
fails before the agent starts ([Spec 103](103-step-secrets.md#values-at-the-agent-step)).

### Prompt of a step that runs again

A step can run again because a person [pushed it back](031-human-task.md#push-back-effects), or because
the `until` check of its `repeat_policy` [failed](075-repeat-policy.md#failed-check-output). Dagu then
adds the reason to the prompt:

| Reason | Heading | What the prompt gets |
| --- | --- | --- |
| Push-back | `## Push-back Context` | The iteration, the earlier output of the step, and the feedback |
| Failed check | `## Repeat Context` | The number of the attempt, the condition on one line, and the output of the check |

With both reasons, the push-back comes first. The first run of a step gets the prompt as written.

- **The text itself.** The agent can have no tool that reads files, so the prompt holds the output and
  not the path of its file. It gets at most the last 8 KiB, and says when that is not all. With
  `log_output: merged`, the earlier output of the step has its stderr too.
- **Apart from the task.** An output and the feedback are not words of the author. Each is in a code
  fence that its own text cannot close.
- **Secrets.** Dagu masks each secret of the run in what it adds, so a check that prints one does not fail
  the step.
- **No output.** When the output is empty or Dagu cannot read it, the prompt says that it is not
  available. The earlier output of a step is in the log folder of the coordinator, which a worker on another
  host can read only when the two share it.
- **Conversations.** A step with `chat`, `ask_user` or `conversation` does not get its earlier output, which
  the conversation already holds. A turn that answers a message of a person gets only the message.

For example, the second attempt of a step with the prompt `Fix the failing tests.` gets this prompt:

````text
Fix the failing tests.

## Repeat Context

Attempt: 2 of 3
The check `make test` failed. Last output:
```
--- FAIL: TestParse
```
The work is done only when this check passes. Read the output and fix what it reports, even if the task above does not mention it.
````

### Arguments for the CLI

The agent CLI gets each string of `args` as written. Dagu does not check them, so an argument can
break a promise of this spec, such as which tools the agent has. That is the choice of the author.

## Tools

A driven provider gets its tools from three keys:

- `tools` turns on tools of the agent CLI itself, such as reading files.
- `dags` offers DAGs as tools.
- `mcp_servers` offers the tools of MCP servers.

This step uses all three:

```yaml
steps:
  - id: answer
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Answer the customer's question in question.txt.
      tools:
        builtin: { read: true }
      dags:
        - name: find-tickets
          params:
            CUSTOMER: c-42
            QUESTION:
              from_ai:
                description: What to look for
      mcp_servers:
        - name: docs
          url: https://docs.example.com/mcp
          unattended: [search]
---
name: find-tickets
description: Find earlier tickets of the customer.
params: [CUSTOMER, QUESTION]
steps:
  - run: find-tickets --customer "$CUSTOMER" "$QUESTION"
    output: TICKETS
```

The agent chooses `QUESTION`. The workflow fixes `CUSTOMER`, which the agent does not see. The key
`unattended` allows the tool `search` to run although no person can approve the call.

### Built-in tools

`tools.builtin` turns on tools of the agent CLI by kind: `read`, `write`, `edit` and `search` for
files, and `shell` for commands. [Spec 090](090-agent-tools.md#the-builtin-category) defines the
values. A tool that the step does not name stays off.

Not every CLI has each tool, and some CLIs cannot limit their shell to the commands that a step
allows:

| Provider | `read` | `search` | `write` and `edit` | `shell` |
| --- | --- | --- | --- | --- |
| `claude` | Yes | Yes | Yes | Yes |
| `cline` | Yes | Yes | Only together | No |
| `codex` | No | No | Only together | Yes, but not with `write` and `edit` |
| `copilot` | Yes | Yes | Only together | No |
| `deepseek` | Yes | Yes | Yes | No |
| `droid` | Yes | Yes | Yes | No |
| `gemini` | Yes | Yes | Only together | Yes |
| `goose` | No | No | Yes | No |
| `kilo` | Yes | Yes | Only together | Yes |
| `opencode` | Yes | Yes | Only together | Yes |
| `pi` | Yes | Yes | Yes | No |
| `qwen` | Yes | No | Only together | Yes |

A step that asks for something else fails validation with one of these errors:

```text
field 'with.tools.builtin.<name>': the provider "<provider>" has no built-in tool "<name>"
field 'with.tools.builtin.<name>': the provider "<provider>" turns on the built-in tool "<name>" only with <names>
field 'with.tools.builtin.<name>': the provider "<provider>" cannot turn on the built-in tool "<name>" with "<other>"
```

### Tool bridge

The tool bridge is an MCP server that Dagu runs for one attempt. Through it, the agent starts the
DAGs of `dags`. With some providers, the agent also reads its [skills](#skills) through it.
[Spec 090](090-agent-tools.md#the-key-dags) defines the entries of `dags`, and what the agent sees of
a DAG.

**A call of a DAG.** Each call starts a child run and waits for its end. The agent gets the outputs of the
child run as JSON. A long result is cut at the configured `agent_tools.tool_result_max_bytes`.

- Calls run one at a time, in the order in which they arrive.
- A child run that fails gives the agent an error result. The step goes on.
- A call whose arguments hold a secret of the run is refused, also with an error result.
- When the step stops, its child runs stop too.

**Which DAGs can be tools.** A child run must end within the call and must not wait for a person. So
the step fails when it starts, before the agent runs, unless each DAG of `dags` meets these rules:

- Every step and handler runs a command on the host of the agent node, outside a container and not
  over SSH.
- No step has `approval`.
- The DAG does not have `type: agent`.
- The child run stays on the host. A DAG that would go to a worker sets `worker_selector: local`.
- The DAG is in the file of the agent node, or is the only DAG in its own file.

**Names.** Some names are taken: a tool that `codex` always has, and `load_skill` and
`read_skill_file` where the agent reads its skills through the bridge. A DAG tool with such a name is
a validation error.

An agent CLI can also limit the length of a tool name. A DAG tool or an MCP tool with a longer name
fails the step when it starts. The error gives the limit.

**Record.** The run keeps the list of the tools that the agent was offered, and links each call to
its child run.

### MCP servers

`mcp_servers` gives the agent the tools of MCP servers, through the MCP gateway.
[Spec 095](095-mcp-servers.md#the-key-mcp_servers) defines the entries and the rules for tools that change
something. An entry can also name a server by its URL, with no stored connection
([Spec 090](090-agent-tools.md#mcp-servers)).

### Limits on turns and tool calls

**`max_tool_iterations`** is the number of turns that one attempt can take. When the agent needs one
more, the attempt fails with the reason `max_tool_iterations`. This differs from `chat.completion`,
where a step that reaches the limit still succeeds. With no value, Dagu sets no limit.

The providers do not count turns in the same way, so leave some room:

- `claude`, `gemini`, `goose` and `qwen` count their own turns.
- For every other driven provider, Dagu counts the model requests, so the step needs a model
  connection. A request that the CLI sends again after a failure counts too.
- With `cline`, `deepseek`, `droid`, `kilo` and `pi`, a request in which the CLI shortens its own
  history also counts.
- `droid` needs one more turn to load the tools of the tool bridge and of MCP servers.

**`max_tool_calls`** is the number of calls through the tool bridge that one attempt can make: calls
of DAG tools, and of the tools that read skills. The default is 100. A call over the limit gets an
error result, and the attempt goes on. Calls of built-in tools do not count. Calls of MCP servers have
[their own limit](095-mcp-servers.md#limits).

## Skills

A skill is a folder with instructions that an agent reads when it needs them. `skills` lists skills
by name. [Spec 090](090-agent-tools.md#skill-list) defines the list, and when Dagu reads the folders.

Dagu gives each skill to the agent, but never runs a script of a skill and never replaces a value
reference in it. How the agent reads a skill depends on the provider:

| Provider | How the agent reads a skill |
| --- | --- |
| `claude`, `goose` | As files that Dagu puts in a private folder of the attempt |
| `cline`, `deepseek` | As such files too. The agent needs the built-in tool `read` for any file except the main one, `SKILL.md`. |
| Every other driven provider | Through the tools `load_skill` and `read_skill_file` of the tool bridge |
| A text agent and a local ACP agent | As copies in the working directory of the step, as in [Spec 067](067-harness.md#skills) |

When Dagu cannot give the agent a skill, for example because the skill was deleted, the attempt fails
with the reason `skills_mount`. The error names the skill.

The run records the name, the description and the hash of each skill that the step used.

## Differences between driven providers

A workflow that uses one of these providers can meet the limits of this section.

### Conditions on the host

These conditions fail the attempt before the agent starts:

- **System-wide configuration.** An administrator can set up `codex`, `copilot`, `droid`, `gemini`,
  `goose`, `kilo` and `opencode` for every user of a host. Such a configuration can override what the
  step asks for, so each attempt fails while it exists. The error names the file. An agent in a
  sandbox does not read the configuration of the host, so it does not matter there.
- **`goose` on Windows.** It does not run there.
- **`search` with `pi`.** It needs the programs `rg` and `fd` on the host.

`search` with `kilo` uses the program `rg`. When the host has none, and always on Windows, `kilo`
downloads it from github.com. Without that access, a search gives the agent an error.

### Files that the built-in tools reach

With `kilo` and `opencode`, the file tools stay in the working directory, or in the Git repository
that holds it. With `codex` and `goose`, `write` and `edit` can change every file that the Dagu user
can change. For the other providers, this spec gives no guarantee.

`kilo` also refuses to read `.env` files. `cline` saves a copy of the working directory, with its
untracked files, in the Git repository that holds the directory.

### Shell patterns

The author limits `shell` with patterns such as `git diff *`. The CLI decides whether a command
matches, and these CLIs have rules of their own:

- `claude` can run a command that it knows to be read-only although no pattern allows it.
- `codex` and `gemini` let a command have more arguments than its pattern. The pattern `git status`
  also allows `git status --short`.
- `codex` accepts `*` only at the end of a pattern, and no quote or backslash. Another pattern fails
  the attempt. A command that a pattern allows can use every file and network that the Dagu user can
  reach.
- `qwen` accepts no comma in a pattern. A pattern with one fails the attempt. It also refuses a
  command that it takes for a file change, unless `edit` is on.

### Project files that the agent loads by itself

When a step turns on a built-in tool, the agent works in the project. Some CLIs then load files of
the project that the step does not name:

| Provider | What it loads |
| --- | --- |
| `cline` | Instructions, rules, skills, agents, workflows, hooks and plugins. Hooks and plugins run code. |
| `codex` | A skill of the project, when the prompt names it as `$<name>` |
| `gemini` | The instruction file `GEMINI.md`, custom commands, and the names of files and folders |
| `goose` | Skills, also those of plugins in the project |
| `kilo` | Rules, modes, workflows and MCP servers from older `kilo` project folders. The commands of those servers run. |
| `kilo`, `opencode` | An instruction file in a subfolder, such as `AGENTS.md`, when the agent reads a file there |
| `qwen` | The names of folders |

Give a built-in tool to `cline` or `kilo` only in a project that you trust, because its files can then
run code.

### Text with a special meaning

Some CLIs give a meaning to parts of the text of a step. Take care with text that comes from a
parameter or from another step, and with what Dagu adds to the
[prompt of a step that runs again](#prompt-of-a-step-that-runs-again):

- `cline`, `gemini` and `qwen` read `@<path>` in the prompt as a file, and give the model its content.
  `cline` does so even when the step turns on no built-in tool.
- `gemini` and `qwen` can run a prompt that starts with `/` as a command of the CLI. `cline` does so
  for `/team`.
- `gemini` reads a word of `system` or of the skill list that starts with `@` as a file to include,
  unless the word is in backticks.

With `kilo`, `system` replaces the main instructions of the CLI instead of adding to them.

### Limits on size, time and model

- `gemini` accepts a prompt of up to 8 MiB. A longer one fails the attempt.
- `cline` ends a call of a DAG tool or an MCP tool after one hour.
- `qwen` needs a model with extended thinking when it uses the protocol `anthropic-messages`
  ([Spec 093](093-model-connections.md#choosing-the-protocol)).
- `qwen` can repeat a rate-limited request for ten minutes or more before the attempt fails. Set
  `timeout_sec` to end such a wait earlier.

## Fallback

`fallback` lists other providers to try, in order, when an attempt fails:

```yaml
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Review the patch in change.patch.
      tools:
        builtin: { read: true }
      fallback:
        - provider: gemini
          connection: team-gemini
          model: gemini-2.5-pro
```

An entry has the required key `provider`, and can have `connection`, `model`, `effort` and `args`.
It does not take these four from the step, since a model name of one provider means nothing to
another. It can take the connection and the model of the `llm` block of the DAG. Every other key of
the step applies to each entry.

Two validation rules follow:

- The provider of an entry must support every key of the step. The error names the entry, and is
  otherwise the one of [Capabilities](#capabilities).
- A step with a driven provider takes only driven providers in `fallback`. A text agent or an ACP
  agent would run with tools that the step does not control.

A step that uses `chat`, `ask_user` or `conversation` cannot have `fallback`.

**When the next entry runs.** It runs after an attempt that failed, whatever the failure kind. The
step succeeds with the first attempt that succeeds. When every attempt fails, the step fails like the
last one. Before each new attempt, the step writes a line to stderr:

```text
agent: attempt <n>/<total> with <name> failed; trying fallback <n+1>/<total> with <name>
```

**When no other entry runs.**

- The step was stopped or reached its `timeout_sec`.
- The agent finished its task, but Dagu could not use the result, for example because it does not
  match `output_schema`. Another agent would do the same work twice.
- An ACP agent could not continue its session or set an option of it.

A new attempt starts the task again. It does not undo what the failed attempt did, such as files that
it wrote and DAGs that it started.

## Live progress

While `claude` or `codex` works, the stderr of the step shows each message of the agent and each tool
call that the CLI reports, on the host and in a sandbox:

```text
I look at the tests first.
[Bash] npm test
[Bash] failed: Exit code 1 3 tests failed
[Edit] src/parser.ts
[find-tickets] {"QUESTION":"flaky parser test"}
```

The lines are those of [Spec 067](067-harness.md#live-progress), with these rules:

- A tool of the tool bridge or of an MCP server has its name in the
  [list of tool calls](#list-of-tool-calls), such as `docs__search`.
- `claude` shows a built-in tool under its own name, such as `Bash`. `codex` shows it as `shell`,
  `write` or `edit`, and names a file by its whole path.
- `codex` can fail to report a call. The [list of tool calls](#list-of-tool-calls) still has each call of
  the tool bridge and of an MCP server.
- The final answer goes to the stdout when the attempt succeeds. It is not in the stderr, unless a tool
  call starts or fails after it.
- Each attempt of `fallback` and each turn of a conversation shows its own progress. The line of a
  [failed attempt](#failure-kinds) comes after its progress.
- No argument in `args` turns the progress off. A pattern of `fail_on.output` also matches it.

For another provider, the stderr holds what its CLI writes there.

## Result

### Text result

Without `output_schema`, the result is the final answer of the agent as text. Dagu writes it to the
stdout of the step. A later step reads it as it reads the stdout of any step, for example through
`output`.

The complete output of the CLI, with every message and tool call, goes to a file beside the stdout
log. Its name ends in `.stream.jsonl`. Dagu masks secrets in the file, and removes it with the logs
of the run.

### Typed result

With `output_schema`, the result is a JSON object that matches the schema. On success:

- Each property is an output of the step, `${steps.<id>.outputs.<name>}`.
- The stdout is the whole object on one line, with sorted keys.

A failed attempt publishes no output.

**Rules for the schema.** The workflow must know every field that it can get, so the schema is
closed. Validation checks that:

- the top level has `type: object` and `properties`
- each object in the schema has `additionalProperties: false`, and `required` names only its
  properties
- each property at the top level has a name of letters, digits and `_` that starts with a letter, and
  is not `tool_calls`
- the top level has no `$ref`, `$dynamicRef`, `$recursiveRef` or `patternProperties`
- the schema is valid JSON Schema of draft 07 or draft 2020-12, of at most 100000 bytes
- no entry of `outputs` has the name of a property, and the step does not use `stdout.outputs` or the
  object form of `output`, since each would replace a property

`format` is only a note for the agent. A property with no type, such as `{}`, accepts any value.

**How the agent gets the schema.** `claude`, `codex`, `goose` and `qwen` accept a schema directly.
With `codex`, list every property in `required`: a model API can refuse a schema that leaves one out.

Every other provider gets the schema at the end of the prompt, and answers with JSON as text. Dagu does
not read an answer over 1 MiB as JSON.

When the answer does not match, Dagu asks the same provider once to correct it, and writes the reason
to stderr. The correction only rewrites the answer. It does not see the task, and it has no tools,
skills or `system` text. Dagu asks for no correction of an answer that is empty, is over 64 KiB or
holds a secret.

A text agent can have arguments that make its CLI print JSON of its own. Then Dagu changes neither the
prompt nor the answer, and the output must match the schema as it is
([Spec 067](067-harness.md#typed-reply)).

**How Dagu checks the object.** Dagu checks every object itself, whatever the provider promises:

| Reason | Problem |
| --- | --- |
| `no_result` | The agent gave no result. |
| `invalid_json` | The result is not valid JSON, or repeats a field. |
| `schema_mismatch` | The result does not match the schema, or has an unknown field. |
| `stdout` | The result holds a secret that Dagu cannot mask, or is larger than `max_output_size`. |

An integer must fit in 64 bits. A number with a fraction becomes the nearest 64-bit float.

### List of tool calls

A successful step with a driven provider has the output `${steps.<id>.outputs.tool_calls}`. It is a
JSON array with the name of each tool that the agent called, in the order in which the calls started,
such as `["read","find-tickets","docs__search"]`. A workflow can compare it with what the agent says
it did. A `tool_calls` that the agent writes to its output file does not replace the list.

| Tool | Name in the list |
| --- | --- |
| A tool of the tool bridge | The name of the tool, such as `find-tickets` or `load_skill` |
| A tool of an MCP server | The name that the MCP gateway gives it ([Spec 095](095-mcp-servers.md#tool-names)) |
| A built-in tool | `read`, `write`, `edit`, `search` or `shell` |
| Any other tool | The name that the CLI gives it |

A call that failed or was refused is in the list too. Two cases are less exact:

- `codex` does not report a command that a `deny` pattern forbids, or a file change that it refused.
- Where `write` and `edit` turn on only together, the list can show a new file as `edit`.

## Failure kinds

Every attempt that fails has a kind. The kind decides the exit code of the step, so
`continue_on` and `retry_policy` can react to it:

| Kind | Meaning | Exit code |
| --- | --- | --- |
| `auth_required` | The model API rejected the key or the sign-in, or the CLI has no sign-in. | 77 |
| `rate_limited` | The model API refused the request because of a rate limit or a usage limit. | 75 |
| `error` | Anything else. | The exit code of the CLI, or 1 when it is 0 or there is none |

A step that reaches its `timeout_sec` exits with 124.

When the agent ran and the attempt failed, the step writes `agent: attempt ended <kind>` to stderr.

### Retry after a failure

`retry_policy` never retries `auth_required`, because a new attempt with the same key cannot succeed.
It retries the other kinds as for any step.

Dagu does not wait for a rate limit by itself. To wait, retry only on the exit code 75. This step
tries again every five minutes, for up to one hour:

```yaml
steps:
  - id: review
    action: agent.run
    retry_policy: { limit: 12, interval_sec: 300, exit_code: [75] }
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Summarize the changes in the last release.
```

### Reasons

The error of the step also gives a reason, as in `agent attempt ended error (skills_mount)`. These
reasons are common to the providers:

| Reason | Cause |
| --- | --- |
| `command` | Dagu could not build the command of the CLI, for example because of a shell pattern that the CLI does not accept, or could not give it its sign-in. A missing sign-in is `auth_required`. |
| `exit` | The CLI failed and gave no other reason, or it was cut off, for example because its sandbox ended. |
| `turn_failed` | The agent did not finish its answer. |
| `interrupted` | The step was stopped or reached its `timeout_sec`. |
| `max_tool_iterations` | The agent needed more turns than the limit. |
| `bridge_unavailable` | The agent never connected to the tool bridge, so it lacked its DAG tools or its skills. |
| `gateway_unavailable` | The agent never connected to the MCP gateway, so it lacked its MCP tools. |
| `skills_mount` | Dagu could not give the agent a skill. |
| `no_result`, `invalid_json`, `schema_mismatch` | The [typed result](#typed-result) is missing or wrong. |
| `stdout` | Dagu could not write or save the result or the output of the CLI. |
| `json_schema`, `mcp_config` | Dagu could not prepare the schema or the list of MCP servers for the CLI. |

An agent CLI and the MCP gateway ([Spec 095](095-mcp-servers.md#errors)) can give other reasons.

When the last model request failed, the attempt has the kind and the reason that
[Spec 094](094-ai-gateway.md#failure-reasons) gives this failure, such as `key_rejected`. They
replace what the CLI reports, because the CLI often reports only a general error. The reason
`provider_error` is general too, so it does not replace the kind `auth_required` or `rate_limited`.

## `agent.run` on a worker

An agent node on a worker behaves as in a local run, with these differences.

**The model key** stays on the coordinator, which sends the model requests. A provider that uses its
own sign-in needs that sign-in on the worker.

**Skills** come from the coordinator. The worker needs no copy of the skills directory.

**Logs** go to the coordinator, with the complete output of the CLI. When the coordinator cannot
save that output, the attempt fails with the reason `stdout`.

**DAG tools** must be in the file of the agent node, or in a DAG folder of the worker. A DAG that the
worker has to get by name from the coordinator fails the step before the agent starts, because the
worker would run it without its base config.

**`mcp_servers` with an ACP agent** does not work on a worker. The attempt fails with the reason
`gateway_unavailable`.

### Choice of the worker

The coordinator sends a run with an agent node only to a worker that supports the provider of every
agent node in the DAG file, handlers included. Workers of an older version can lack this support.

When the other rules match a worker but none supports the provider:

- A queued run stays in the queue. Its status tells to upgrade the workers.
- A run that starts directly waits for `coordinator.worker_wait_timeout`, and then fails.
- A run that is bound to one worker fails at once when that worker is up
  ([Spec 089](089-node-targeting.md#bound-runs)).

The error is:

```text
no worker runs agent.run: upgrade the matching workers
```

The coordinator can be the older side. Then the worker fails the run before its first step:

```text
the coordinator that sent this run does not run agent.run on a worker; upgrade the coordinator
```

## UI contract

**Canvas.** The editor draws an agent node like a `chat.completion` node, with three slots beside it:

- Model: the connection and the model. For a step with no connection, the provider and the model.
- Tools: a row for each DAG tool, MCP server and built-in tool.
- Skills: a row for each skill.

A slot opens its section of the form. An empty Tools or Skills slot is a small "+" button, which opens
the section ready to add an entry. [Spec 090](090-agent-tools.md#ui-contract) defines where the slots
sit.

**Form.** The form has the sections Model, System message, Prompt, Tools, Skills, Limits and Output.

- The list of providers has every built-in CLI. The field also accepts the name of an entry of
  `harnesses`.
- Tools offers only the built-in tools that the provider has. Those that turn on only together switch
  together. It offers no MCP servers for a provider without an MCP gateway.
- Limits has `max_tool_iterations` and `max_tool_calls`.

**Run view.** A run shows the same slots and sections, read-only and with no "+" button.
