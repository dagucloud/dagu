# Spec 091: Agent Node

## Status

Partially implemented.

`dagu validate` and the loader check an `agent.run` step. Dagu runs a step of every
[provider](#provider) in a local run and on a worker. A key that needs a
[capability](#capabilities) that the provider lacks is a validation error, so Dagu never saves,
queues or runs such a step.

The checks are:

- the closed `with` of [The action](#the-action), with the keys `prompt`, `prompt_files`,
  `stdin`, `system`, `provider`, `connection`, `model`, `effort`, `args`, `fallback`,
  `max_tool_iterations` and `max_tool_calls`
- the provider, as [Provider](#provider) defines it, with its error
- each key against the [capabilities](#capabilities) of the provider, and of the provider of each
  entry of [`fallback`](#fallback)
- the errors of [Spec 093](093-model-connections.md#errors) that `dagu validate` finds: a
  `connection` that is not a literal and a `connection` with no `model`. A step that names no
  `connection` takes `llm.connection` of the DAG, and a step on that connection with no `model`
  takes `llm.model`. A step whose provider has a model adapter and that gets no connection either
  way fails with `connection_required`, so a run of it is refused before its first step.
- the keys `dags`, `tools` with the category `builtin`, and `skills` of every agent provider, as
  [Spec 090](090-agent-tools.md) defines them: the entries and their `params`, the tool names, the
  list form of `tools`, the category `builtin`, and the skills with their files and limits. A name
  of `tools.builtin` that the provider does not have gets the error of
  [Built-in tools](#built-in-tools).
- a secret reference in `prompt`, `stdin`, `system` or `args`, and a `secrets` list on the step:
  an agent node gets no secret ([Spec 103](103-step-secrets.md)). A secret reference in a fixed
  input of a DAG tool, as for `chat.completion`.
- the closed schema of the step key `output_schema`, as [Typed result](#typed-result) defines it

A step with `container` is refused. An agent node in the body of a `foreach` step or in a DAG of
`type: agent` gets an error that names the place. `dagu validate` prints every error of a step, and
then the errors of its capabilities.

The driven providers are `claude`, `cline`, `codex`, `copilot`, `deepseek`, `droid`, `gemini`,
`goose`, `kilo`, `opencode`, `pi` and `qwen`. Every other built-in CLI, `aider`, `amp`, `cursor`,
`kiro` and `omp`, runs as a [text agent](#text-and-acp-agents): `aider` on a model connection, through its
adapter of [Spec 093](093-model-connections.md#clis), and the others on their own sign-in, since
none of them has one. An entry of `harnesses` runs as a text agent, or as an ACP agent with
`protocol: acp`.

A driven provider has every capability of [Capabilities](#capabilities) but those that this table
lists, and the built-in tools that it names. Tools joined by "and" turn on only together, and
tools joined by "or" never together:

| Provider | Lacks | Built-in tools |
| --- | --- | --- |
| `claude` | None | `read`, `write`, `edit`, `search`, `shell` |
| `cline` | a schema input | `read`, `write` and `edit`, `search` |
| `codex` | None | `write` and `edit`, or `shell` |
| `copilot` | a schema input | `read`, `write` and `edit`, `search` |
| `deepseek` | a system channel, a schema input | `read`, `write`, `edit`, `search` |
| `droid` | a schema input | `read`, `write`, `edit`, `search` |
| `gemini` | a schema input | `read`, `write` and `edit`, `search`, `shell` |
| `goose` | None | `write`, `edit` |
| `kilo` | a schema input | `read`, `write` and `edit`, `search`, `shell` |
| `opencode` | a schema input | `read`, `write` and `edit`, `search`, `shell` |
| `pi` | a schema input | `read`, `write`, `edit`, `search` |
| `qwen` | None | `read`, `write` and `edit`, `shell` |

A step of a driven provider runs as the section of its provider states: the command of the CLI,
the adapter of the CLI on the relay of the attempt, the built-in tools of `tools.builtin`, the text
result, the [typed result](#typed-result) of `output_schema`, `max_tool_iterations` in the CLI or
in the relay of the attempt, `tool_calls`, the token counts, the stream file, and the [failure
kinds](#failure-kinds) with the exit codes 75 and 77 and no retry of `auth_required`. A step on
the host fails before its CLI starts on a host with a configuration of its CLI that the attempt
cannot override, when the section of its provider names such a configuration. Every step runs its
CLI in the folder of [Working directory](#working-directory), on the host or in its sandbox. A
step on a worker runs as [`agent.run` on a worker](#agentrun-on-a-worker) states, and fails before
its CLI starts when the coordinator that sent the run does not run `agent.run` on a worker.

A step with `fallback` makes an attempt with each entry in turn after a failed attempt, as
[Fallback](#fallback) states. A step with `output_schema` gets its typed result from every
provider: through the schema input of a provider that has one, and through a typed reply of the
final text of any other ([Typed result](#typed-result)).

The [Skills](#skills) of a step reach a driven provider as the section of its provider states: a
mount of the skill folders, or the tools `load_skill` and `read_skill_file` of the bridge, which read
the skills as for `chat.completion` ([Spec 090](090-agent-tools.md#status)). A text agent and an ACP
agent that runs on this host get the skills as `harness.run` gives them. A skill that Dagu cannot
give fails the attempt with `skills_mount`, and the record of the step has `skillDefinitions`.

The [tool bridge](#tool-bridge) serves the entries of `dags`: its lifetime, address,
authentication, list and call, names and limits, with `max_tool_calls` and its default of 100 calls
in an attempt, the check at start with `bridge_unavailable`, and the record of the effective catalog
and of references to the child runs of calls of DAG tools whose run status Dagu can read, as
`chat.completion` records them. The check applies only when the attempt configured a bridge, and
the section of each provider states how Dagu learns that the CLI did not connect. A call of a DAG
tool passes the arguments of the agent to its child run as params, as [Spec
090](090-agent-tools.md#params) states. The step fails when it starts if a step of a tool DAG
is not a command step that runs on this host or has `approval`, if the DAG has `type: agent` or
shares its file with another DAG, or if the child run would go to a worker. On a worker, the step
also fails when it starts, before these checks, if the worker gets a DAG of `dags` by name from the
coordinator, which sends its text without its base config and its file ([The
contract](#the-contract)).
A child run of a call runs the definition and the base config
that the step checked, in a work directory of its own.

A step with `mcp_servers` reaches the MCP gateway of each attempt through the [Loopback
Listener](095-mcp-servers.md#loopback-listener) of Spec 095, with the configuration and the check
at start that the section of its provider states, in a local run and on a worker
([Spec 095](095-mcp-servers.md#on-a-worker)).

The editor form of an agent node has the sections of the [UI contract](#ui-contract), with the
built-in tools of the provider in Tools. The canvas draws the Model slot of an agent node of the
main lane, with the model that the step and the `llm` block of the DAG give, the "+" node of an
empty slot and the card of a slot with an entry. A run view that reads the YAML of the run draws
the Model slot and the cards.

Not implemented:

- a step of `goose` on Windows, which fails before its CLI starts ([Configuration of
  goose](#configuration-of-goose))
- the token counts of a `claude` step on its own sign-in; on a model connection, the relay reads them
- `mcp_servers` on `harness.run` of a built-in CLI other than `claude`, which has no MCP adapter
  there ([Spec 095](095-mcp-servers.md#clis))
- the other admission errors of Spec 093
- the rest of the UI contract: the slots of a handler step, the slots on the canvas of a sub-run,
  which the API gives without the YAML, and a model that only the defaults of the namespace give

The section of each provider lists what else this version does not give it, such as `effort` for
`goose` and `qwen`.

[Spec 090](090-agent-tools.md) is its companion. Each open item has a default. See [Open
items](#open-items).

## Scope

This spec defines:

- the action `agent.run` and the keys of an agent node
- the agent providers, their capabilities, and what each gives Dagu
- how Dagu runs a provider with no section of its own, as a text or ACP agent
- how Dagu drives each driven provider
- the tool bridge of a CLI agent
- the way the skills of a step reach a CLI agent
- the typed result, `tool_calls` and the failure kinds
- what `agent.run` needs on a worker
- the slots of the agent card in the editor

This spec does not define:

- the key `dags`, the tool map with its category `builtin`, and the inline entry of
  `mcp_servers`. See [Spec 090](090-agent-tools.md).
- the connection consumers that place a run on a worker. See [Spec
  094](094-ai-gateway.md#version-check).
- the step key `secrets`. See [Spec 103](103-step-secrets.md).
- a model API. A step that calls a model API uses `chat.completion`. See [Spec
  059](059-chat-completion.md).
- `harness.run`, which runs a CLI with its own flags and gives its stdout. See [Spec
  067](067-harness.md). `agent.run` gives the same contract for every agent provider.
- chat steps and conversations, which continue an agent's session across turns and steps of a
  run. See [Spec 114](114-agent-conversations.md).
- the items in [Not covered by this spec](#not-covered-by-this-spec)

## Goal

An author builds one agent node. A CLI agent runs behind it. The node gives a typed result and a
failure kind that a workflow can use.

The step records its model and its token counts as [Spec 093](093-model-connections.md#runs) states.
The raw stream of the CLI also has the cost, when the CLI reports one. The events `llm.usage.recorded` of
Dagu are for the model calls that Dagu makes itself.

## Terms

An agent node is one step with the action `agent.run`.

An agent provider, or provider, is a provider of `harness.run`: a built-in CLI of [Spec
067](067-harness.md) or an entry of `harnesses`. A driven provider is a built-in CLI whose section
in this spec, such as [The provider `claude`](#the-provider-claude), states how Dagu drives it.

An attempt is one run of the CLI agent. A retry of `retry_policy` makes a new attempt.

A turn is one model request.

## The action

A step with `action: agent.run` has a closed `with`. An unknown key, a duplicate key or a value of
the wrong type is a validation error. The error names the key. For a value of the wrong type, it
also names the expected type. No error prints a value of the `with`, since a misplaced value can
hold a secret.

A validation error has the form `field '<path>': <message>`. `dagu validate` prints it after the
step, as in `Step "review": field 'with.provider': <message>`. The examples of this spec show the
inner part.

| Key | Type | Rule |
| --- | --- | --- |
| `prompt` | string | A template. The step MUST give it or `prompt_files`, and not both. |
| `prompt_files` | list | Optional. Files whose text is the prompt, as [Spec 067](067-harness.md#step-shape-and-invocation-building) defines the key for `harness.run`. The text is a template. |
| `stdin` | string | Optional. A template. Text that the agent gets after the prompt, a blank line apart. |
| `system` | string | Optional. Text that the CLI adds to its instructions. |
| `provider` | string | The step MUST give it. It MUST be an agent provider. See [Provider](#provider). |
| `connection`, `model`, `effort` | string | The model of the step, as [Spec 093](093-model-connections.md#keys) defines these keys. See [Model](#model). |
| `args` | list | Optional. Strings that the CLI gets as written. See [Arguments](#arguments). |
| `fallback` | list | Optional. The providers that the step tries after a failed attempt. See [Fallback](#fallback). |
| `session` | string | Optional. The ACP session to continue; see [Text and ACP agents](#text-and-acp-agents). A non-empty literal. |
| `dags` | list | Optional. The DAG tools of [Spec 090](090-agent-tools.md). Each entry has a `name` and optional `params`. |
| `tools` | map | Optional. The tool map of [Spec 090](090-agent-tools.md): the category `builtin`. See [Built-in tools](#built-in-tools). |
| `mcp_servers` | list | Optional. The MCP servers. An entry names an `mcp` connection ([Spec 095](095-mcp-servers.md#one-key)), or names a server with `url`: the inline entry of [Spec 090](090-agent-tools.md#mcp-servers). |
| `skills` | list | Optional. A list of skill names. See [Skills](#skills). |
| `max_tool_iterations` | integer | Optional. At least 1. The limit of model turns of one attempt. It has the name that `chat.completion` has. |
| `max_tool_calls` | integer | Optional. At least 1. Default 100. The limit of the calls of the tool bridge in one attempt. See [Tool bridge](#tool-bridge). |
| `chat` | boolean | Optional. `true` makes the step a chat step of [Spec 114](114-agent-conversations.md), whose provider is `claude` or `codex`. It passes to the CLI as no flag. |
| `conversation` | string | Optional. Names a conversation of the root DAG-run that the step continues ([Spec 114](114-agent-conversations.md#conversations-across-steps)), whose provider is `claude` or `codex`. It passes to the CLI as no flag. |

These step keys apply to an agent node:

| Step key | Rule |
| --- | --- |
| `output_schema` | Optional. A closed JSON Schema. See [Typed result](#typed-result). |
| `timeout_sec` | Optional. Dagu stops the step at this limit. |
| `retry_policy` | Optional. As for any step, with the rules of [Failure kinds](#failure-kinds). |
| `repeat_policy` | Optional. [Spec 075](075-repeat-policy.md). Each repetition is a new execution of the step. |
| `preconditions` | Optional. A gate that Dagu evaluates before the step. |
| `secrets` | Not valid. An agent node gets no secret ([Spec 103](103-step-secrets.md)). |

An unknown key gives the unknown-field error of [Spec 002](002-yaml-schema.md#command), which does
not include the value, so a mistyped key that holds a secret does not leak it.
The list form of `tools` is valid on `chat.completion` only. On `agent.run` it is a validation error
that names the key `dags`.

Each key has the same meaning for every agent provider. The section of each driven provider, such
as [The provider `claude`](#the-provider-claude), states how Dagu passes the key to its CLI. A key
that needs a capability that the provider lacks is a validation error
([Capabilities](#capabilities)).

With `max_tool_iterations` set to N, the agent may take N model turns in one attempt. When the
agent needs another turn, the attempt fails with the kind `error` and the reason
`max_tool_iterations`. The section of each provider states how a turn counts. `agent.run` and
`chat.completion` have the same key `max_tool_iterations`. The meaning at the limit differs: for
`chat.completion`, the step still succeeds when the limit stops the loop ([Spec
059](059-chat-completion.md)).

`agent.run` compiles to `harness.run` when Dagu loads the DAG. The saved DAG holds the `agent.run`
step and the compiled configuration.

### Provider

The provider of the step names its agent as the key `provider` of `harness.run` does ([Spec
067](067-harness.md)): an entry of `harnesses`, which comes before a built-in CLI of the same name,
or a built-in CLI. A literal name is required: a value reference such as `${PROVIDER}` is a
validation error. Any other name, such as a chat provider of [Spec 059](059-chat-completion.md), is
a validation error that lists the built-in CLIs and does not print the value:

```text
field 'with.provider': the provider is neither a built-in CLI ("aider", "amp", ...) nor an entry of harnesses
```

With no provider, the error is `agent.run needs a provider; it names the CLI provider`.

| Provider | Agent |
| --- | --- |
| A driven provider, with no entry of that name | The CLI, as its section states |
| Another built-in CLI, or an entry with no `protocol` | A [text agent](#text-and-acp-agents) |
| An entry with `protocol: acp` | An [ACP agent](#text-and-acp-agents) |

A step or a handler of the base config is checked again in each DAG that inherits it. When its
provider selects another agent there, the error is
`the provider "<name>" selects another agent in this DAG than in its base config`. Two agents are
the same when both are the same built-in CLI, or both are entries of the same protocol.

Model names do not translate between providers.

### Model

[Spec 093](093-model-connections.md) gives an agent node its model. The step names a model
connection, a model and an effort level with the keys `connection`, `model` and `effort`. The
connection and the model can also come from the `llm` block of the DAG.
[Keys](093-model-connections.md#keys) defines these keys and the order in which a step takes them.
The section of each provider states how Dagu passes them to the CLI.

A step whose provider has an adapter of [Spec 093](093-model-connections.md#adapters) never uses
the CLI's own sign-in: it MUST use a model connection. The adapter points the CLI at the relay of
the attempt, so the CLI never holds the key. See [Model Traffic](093-model-connections.md#model-traffic).
Such a step with no model connection fails validation with `connection_required`, so a run of it is
refused before its first step
([Policy](093-model-connections.md#policy)).

A step whose provider has no adapter runs the CLI on its own sign-in. The keys `connection`,
`model` and `effort` need an adapter ([Capabilities](#capabilities)). With
`ai.require_connections: true`, such a step fails `dagu validate` and the admission of its run
with `connection_required`.

### Arguments

`args` is a list of strings that the CLI of each attempt of the step gets as written. Dagu resolves
the value references of each string as in the prompt, and reads no option in it. An option in
`args` is the choice of the author: the guarantees of this spec, such as the tools that the agent
gets and the configuration that the CLI reads, do not cover what the option changes. The strings
hold no secret of the run, as the prompt does. Dagu does not check them in a chat step, an
`ask_user` step or a conversation step either, so an option that selects or forks a session is the
choice of the author.

The CLI gets the strings after its subcommand, when it has one, and before every argument that
Dagu builds. `deepseek` reads its launcher options only before its other options, so it gets them
after the launcher options that Dagu builds. A text agent and a local ACP agent get them after the
prefix arguments of their CLI. `args` needs a command line, which a remote ACP agent lacks.

### Fallback

`fallback` is a list of the entries that the step tries in order after a failed attempt, as
`harness.run` does ([Spec 067](067-harness.md#fallback)). An entry has the keys `provider`,
`connection`, `model`, `effort` and `args`, which mean what they mean on the step. `provider` is
required. An entry takes the connection and the model of the `llm` block of the DAG as the step
does, and not the `connection`, `model`, `effort` or `args` of the step. Every other key of the
step applies to the attempt of each entry: the prompt, `stdin`, `system`, the tools, the skills,
`mcp_servers`, `output_schema` and the limits. An entry whose provider lacks a capability that a
key needs is a validation error that names the entry, or the key of the entry for a key of its
own:

```text
field 'with.fallback[<i>]': the provider "<provider>" lacks <capability>, which <key> needs
```

A step with a driven provider takes only entries with a driven provider, since a text or ACP agent
runs with the tools of its own CLI, out of the reach of the keys of the step. Another entry is a
validation error of `with.fallback[<i>].provider`. A step of a text or ACP agent takes any entry.

After an attempt that fails with the kind `auth_required`, `rate_limited` or `error`, the step makes
an attempt with the next entry. Before it, the step writes `agent: attempt <n>/<total> with <name>
failed; trying fallback <n+1>/<total> with <name>` to stderr. The step succeeds with the first
attempt that succeeds, and fails as the last attempt fails. An attempt that fails with the reason
`bridge_unavailable` or `gateway_unavailable` is such an attempt: its agent never reached its
tools, so it did not do the task as configured. An entry runs the task again: what a failed attempt
did, such as the files that it wrote and the DAG runs of its tool calls, remains.

No entry runs after a stop or a timeout of the step, after another failure of an ACP agent that
starts no fallback provider in [Spec 067](067-harness.md#session-continuation), or after an attempt
whose agent ended its task with success, since a new attempt would repeat the task. A result that
the step cannot read, check, type, save or write, such as a reply that does not match `output_schema`,
fails the step there.

An attempt of a text or ACP agent publishes no `tool_calls`, so a later step can refer to the
output `tool_calls` only when the step has a driven provider.

A chat step, an `ask_user` step and a conversation step take no `fallback` ([Spec
114](114-agent-conversations.md)).

## Orchestration stays in Dagu

An `agent.run` step is one step of a graph. The flow around it uses the features of Dagu. This spec
adds no controller.

| Need | Dagu feature |
| --- | --- |
| Stages and order | `depends` |
| A check of a typed field | A later step that reads the field, such as a `run` step |
| Parallel judges | `parallel` with an `agent.run` child |
| An attempt loop | `retry_policy`, or `repeat_policy` on the agent step |
| A new round after a failed verify | More pairs of an agent step and a verify step in the same DAG |
| A decision of a person | `human.task` |
| A wait | `wait.until`, `wait.file`, `wait.http` |

A gate is a step that Dagu runs. An agent never decides whether its own result passes.

`repeat_policy` repeats one step. A group of steps does not repeat. An agent step whose provider has
the built-in tool `shell` can run the tests itself, with a `shell` pattern. A verify step that Dagu runs gives the verdict. When the
verdict is a failure, the author chains more rounds of an agent step and a verify step in the same
DAG.

## Prompt template

The keys `prompt`, `stdin` and `system`, the text of `prompt_files` and each string of `args` are
templates. Dagu resolves the value references of Spec 003 in them, such as `${PARAM}` and
`${steps.<id>.outputs.<name>}`. Dagu runs no command substitution. A template has no condition, no
loop and no include. A reference to a DAG secret in `prompt`, `stdin`, `system` or `args` is a
validation error. The check covers each form that Dagu or a shell expands: `${NAME}`, `$NAME`,
`${NAME:-word}` and `${env.NAME}`. Dagu reads the files of `prompt_files` when the step starts, as
[Spec 067](067-harness.md#step-shape-and-invocation-building) states. A prompt, stdin, system text
or argument that holds a secret value of the run once resolved fails the step before its CLI
starts ([Spec 103](103-step-secrets.md#values-at-the-agent-step)).

The agent gets the stdin after the prompt, a blank line apart, wherever its provider takes the
prompt. A text agent whose CLI reads its prompt from an argument gets the stdin on its stdin, as
`harness.run` gives it.

## Agent providers

### What an agent provider gives Dagu

A driven provider MUST give Dagu all of these:

1. It runs one prompt without a terminal and ends by itself.
2. It takes the tool bridge for one attempt, and it reads none of the user's own configuration of
   the CLI: no settings, instructions, servers, skills or stored sign-in.
3. A tool of the CLI that the step does not name has no effect: it writes no file, runs no command
   and opens no connection. Dagu removes such a tool from the tools of the agent when the CLI can
   remove it. Otherwise the CLI refuses each call of it that would have an effect.
4. It reports the result, each tool call and the end of the attempt in a form that a program reads.

### Built-in tools

The category `builtin` of `tools` selects the tools of the CLI itself ([Spec
090](090-agent-tools.md#the-builtin-category)). The section of each driven provider states which
of the names `read`, `write`, `edit`, `search` and `shell` it has. A name that the provider of the step does not
have is a validation error:

```text
field 'with.tools.builtin.<name>': the provider "<provider>" has no built-in tool "<name>"
```

When the CLI of a provider turns on a tool only together with others, a step that names the tool
without them gets a validation error:

```text
field 'with.tools.builtin.<name>': the provider "<provider>" turns on the built-in tool "<name>" only with <names>
```

When the CLI of a provider cannot turn on two tools together, a step that names both gets a
validation error:

```text
field 'with.tools.builtin.<name>': the provider "<provider>" cannot turn on the built-in tool "<name>" with "<other>"
```

### Capabilities

A key of the step needs a capability of its provider. The section of each driven provider states
its capabilities. A built-in CLI with an adapter of [Spec 093](093-model-connections.md#adapters)
has a model adapter, also as a text agent. A text agent, and an ACP agent that runs on this host,
have a skill delivery ([Skills](#skills)) and a command line. A text or ACP agent has no other
capability. No key needs a schema input: a provider without one gets the typed reply of [Typed
result](#typed-result). A key that needs a capability that the provider lacks is a validation
error, whatever its value, an empty one and `null` included:

```text
field 'with.<key>': the provider "<provider>" lacks <capability>, which <key> needs
```

| Key | Capability |
| --- | --- |
| `system` | a system channel |
| `dags`, `max_tool_calls` | a tool bridge |
| `tools` | control of its built-in tools |
| `skills` | a skill delivery |
| `max_tool_iterations` | a turn limit |
| `mcp_servers` | an MCP gateway (a driven provider with one, or an ACP agent that runs on this host) |
| `session_config` | an ACP session |
| `args` | a command line (every provider but a remote ACP agent) |
| `connection`, `model`, `effort` | a model adapter |
| `session` | an ACP session (an entry with `protocol: acp`) |

### Text and ACP agents

A provider with no section in this spec runs as `harness.run` runs it, with the prompt of the step
and with no argument, no variable and no file of the attempt that holds a secret of the run. A CLI
with an adapter runs on the model connection of the step, as [Model](#model) states, and any other
on its own sign-in.

- A text agent is a built-in CLI or an entry with no `protocol`. Its stdout, up to 64 MiB and with
  no final line end, is the text result. A larger stdout fails the attempt. An exit code other
  than 0 fails the attempt with the kind `error` and the reason `exit`. On a model connection, an
  exit code of 0 after the gateway gave the latest model request of the attempt a reason of
  [Failure Reasons](094-ai-gateway.md#failure-reasons) fails the attempt with that reason and its
  kind, since a CLI such as `aider` exits with 0 after a failed model request. `aider` sends a
  request that gets a status of 429 or 500 or more again, for about a minute, whatever the relay
  answers.
- An ACP agent is an entry with `protocol: acp`. The text of its answer is the text result. Dagu
  denies each permission that the agent asks for. A failed turn fails the attempt with the kind
  `error` and the reason `turn_failed`. `with.session` continues an ACP session as
  [Spec 067](067-harness.md#session-continuation) states: only an ACP provider takes the key, a
  failed `session/load` fails the step with no new session, and a step that declares the output
  `session_id` publishes the session ID of a successful turn. An ACP agent that runs on this
  host takes `mcp_servers` as [Spec 067](067-harness.md#mcp-servers-for-a-local-acp-agent) states,
  and a step that its agent ignores fails with the reason `gateway_unavailable`. Dagu then
  accepts the permission requests for the tools of that gateway, and no other.
  `with.session_config` sets the session configuration options of an ACP agent before the prompt,
  for a new and a loaded session, as [Spec 067](067-harness.md#session-configuration) states for
  `harness.run`: a list of single-key maps from an option ID to a string value. An option or
  value that the agent does not offer fails the attempt.

The step publishes no `tool_calls`, since Dagu cannot see the calls of such an agent.

### Working directory

A driven provider runs its CLI in a new, empty folder of the attempt, which Dagu removes with the
attempt, so no file of the working directory of the step reaches the agent. A step that turns on
a built-in tool runs the CLI in the working directory of the step, where its tools work. A text or ACP agent runs in the working directory of the step, as `harness.run` runs it.

A step with a sandbox, its own or that of its DAG, runs its CLI in the sandbox, in the same folder,
as [Spec 117](117-sandbox.md#agents) states. A check of the host before the CLI starts, which the
section of a provider names, applies only to a CLI on the host: a CLI in a sandbox reads no
configuration of the host, and a driven one finds the folder of the configuration of its system
empty.

## Skills

The `skills` key of `agent.run` is a list of skill names. [Spec 096](096-skills.md) defines the
skill folders, the format, the rules that refuse a skill and the limits. [Spec 090](090-agent-tools.md)
defines the key. The key needs a skill delivery ([Capabilities](#capabilities)).

For each skill of the step, as the step reads it when the attempt starts ([Spec
090](090-agent-tools.md#skill-list)):

- The agent can read `SKILL.md` and the files of the skill that the section of its provider names,
  and every file of a copy in the working directory.
- Dagu never runs a script of a skill. A mount gives no file the execute permission.
- A skill holds no secret: Dagu does not evaluate value references in the body of a skill.
- When Dagu cannot give the agent a skill, such as a skill that no longer exists, the attempt fails
  with the kind `error` and the reason `skills_mount`. The error names the skill.

The section of each driven provider states how the skills reach the agent: as files that Dagu
mounts, as for [`claude`](#skills-of-claude), or through the tools `load_skill` and
`read_skill_file` of the tool bridge, as for [`codex`](#the-provider-codex).

A text agent, and an ACP agent that runs on this host, get the skills as `harness.run` gives them
([Spec 067](067-harness.md#skills)): a copy of each skill in the skills folder of its CLI in the
working directory of the step, where the agent runs, and a line at the end of the prompt that names
the `SKILL.md` of each copy. These skills count in the rule of Spec 067 that gives a skill name one
source in a DAG. A remote ACP agent lacks a skill delivery.

On a worker, the agent of a step gets every file of each skill from the coordinator, which reads the
skills directory of the run's namespace. This holds for a step of the DAG of the dispatched attempt and
for a step of a child DAG of the same file that runs in the process of the worker. See [The
contract](#the-contract).

The record of the step lists the skills in `skillDefinitions`: the name, the description and the
hash of each skill that the step read.

## Tool bridge

The tool bridge gives a Dagu tool (an entry of `dags`) to a CLI agent. For a provider whose skills
reach the agent through tools, it also serves the tools of [Skills](#skills). It is an MCP
server of Dagu. It is not the endpoint of [Spec 020](020-mcp-server.md). A server of
`mcp_servers` does not go through the bridge: the CLI connects to the MCP gateway of the step
([Spec 095](095-mcp-servers.md#one-key)).

**Lifetime.** Dagu builds the effective catalog of the Dagu tools as in Spec 090 when the step
starts. Then it starts the bridge. The bridge exists for one attempt. Dagu stops it when the attempt
ends, also when the attempt fails or Dagu stops the step. After this, no listener remains. A request
that is open at that time gets the status 401, unless its response has already started: that
response ends with its connection.

A step with no tool of the bridge starts no bridge. The bridge runs in the process that
executes the step. A call of a DAG tool starts a child run in the normal way. A stop request of the
step also stops the child runs.

**Address.** The bridge uses the MCP streamable HTTP transport at the path `/mcp`, on the address
`127.0.0.1` and a random free port. The CLI knows it as the server `dagu`, and sends the header
`Authorization: Bearer <secret>`.
A proxy of the environment must not get the requests of the CLI to the bridge or to the MCP
gateway, which also serves on `127.0.0.1` ([Spec 095](095-mcp-servers.md#loopback-listener)): put
`127.0.0.1` and `localhost` in `NO_PROXY`, as the relay of the attempt does ([Spec
094](094-ai-gateway.md#the-relay)).

**Authentication.** Dagu makes a new secret for each attempt: 32 random bytes from the system random
generator. The secret is bound to the run and the step. The bridge refuses any other value with the
status 401 and compares in constant time. Dagu masks the secret in the raw stream and in the stderr
of the step. Dagu never writes it in a log, a record or an error. The section of each provider
states where the CLI reads it. Only the user that runs the CLI can read a file that holds it.

**List and call.** `tools/list` returns the effective catalog: the name, the description and the
input schema of each tool. Fixed inputs of `params` are not in the schema. `tools/call` runs a DAG
tool as in Spec 090. The result is the JSON text of the outputs. A tool of skills gives the result
that [Spec 090](090-agent-tools.md#use-at-run-time) defines. A call whose arguments hold a secret
of the run, or the secret of the bridge, of the relay or of the MCP gateway of the attempt, is
refused and starts no child run. A failed child run, an unknown tool or a refused call gives a
result with `isError` true, and the step does not fail. When the CLI adds an input of its own to
each tool, as the section of its provider states, the bridge drops that input from each call before
it reads the arguments.

**Names.** Dagu does not cut the name of a tool. When the CLI limits the length of a name, the
section of the provider states the limit, and a tool with a longer name fails the step when it
starts.

**Limits.** The bridge runs one call at a time, in order of arrival. Dagu cuts a result at
`agent_tools.tool_result_max_bytes` of the configuration and keeps valid UTF-8.
`agent_tools.max_tools` limits the catalog. A call over `max_tool_calls` gets an error result, and
the attempt continues. The built-in tools and the tools of `mcp_servers` do not count. Every call of
a tool of the bridge counts. The MCP gateway has a budget of its own
([Spec 095](095-mcp-servers.md#limits)).

**Check at start.** When the CLI did not connect to the bridge, the attempt fails with the kind
`error` and the reason `bridge_unavailable`. When it did not connect to the MCP gateway of the
step, the attempt fails with the kind `error` and the reason `gateway_unavailable`. A failure of
the kind `auth_required` or `rate_limited` keeps its kind. A bridge or an MCP gateway that cannot
start gives the same failure. The section of each provider states how Dagu learns that the CLI did
not connect.

**Record.** Dagu stores the effective catalog of the bridge with the node, as for `chat.completion`,
and references to the child runs of calls of DAG tools whose run status Dagu can read. The record
has no secret and no header value.

## Typed result

A step with `output_schema` has a closed schema. Dagu checks these rules at load.

- The schema has `type: object` and `properties`.
- Each object schema in it has `additionalProperties: false`.
- Each name in `required` is in `properties`.
- No property is named `tool_calls`.
- Each top-level property has a name that an output reference can name: a letter, then letters,
  digits or `_`. The top level has no `patternProperties`, `$ref`, `$dynamicRef` or
  `$recursiveRef`.
- The step has no other form of named outputs that would replace a property: no `stdout.outputs`,
  no object form of `output`, and no entry of `outputs` named as a property.
- The schema uses the keywords of JSON Schema draft 07 or draft 2020-12, such as `definitions` or
  `$defs`. Each object schema under any of them follows these rules. `format` is a note and is not
  enforced.
- The schema text is at most 100000 bytes.

**Extraction.** A provider with a schema input gets the schema through it, and Dagu takes the
value only from the channel of the CLI for a structured result. Dagu then never reads JSON from the
free text of the agent. The section of each provider names the channel.

**Typed reply.** Any other provider, a driven provider with no schema input, a text agent or an ACP
agent, gets the typed reply of [Spec 067](067-harness.md#typed-reply) on its final text: the prompt
of the attempt ends with a `## Reply Format` section that holds the schema, before the stdin. A
final text that is not one JSON value that matches the schema gets one correction: Dagu runs the
provider of the attempt once more with a prompt that holds the rejected reply, the reason and the
schema, and not the prompt or the stdin of the step. The correction only reformats the reply: it
gets no built-in tool, no tool of the bridge, no `mcp_servers` and no system text, Dagu gives it no
skill, and it runs with the `args` of the attempt. A text or ACP agent runs it in the working
directory of the step, where the skill copies of the attempt remain. A line in the stderr of the
step says why the reply was rejected. When the correction fails or gives no match, the value is the
JSON of the first reply, or its text, and the check below fails it with its reason. A reply above 1
MiB is not read as JSON, and an empty reply, one above 64 KiB or one that holds a secret value of
the run gets no correction. A text agent whose `args` or prefix arguments hold an option that makes
its CLI write JSON of its own form, as [Spec 067](067-harness.md#typed-reply) defines it, gets
neither the section nor a correction, and the value is its final text as it is.

**Validation.** Dagu validates the value against the schema itself. An unknown field or a duplicate
field is an error. The error names the key, the expected type and the value, cut at 80 bytes. Dagu checks
an integer with all its digits; an integer outside the 64-bit range is a `schema_mismatch`, because
it cannot be checked exactly. Dagu publishes each number in the form that it checked, as the step
stores outputs: an integer in plain digits, a number with a fraction as the nearest 64-bit float. A
number with a fraction whose nearest 64-bit float is an integer above 2^53 is a `schema_mismatch`,
because no text of that float denotes it exactly. Text that is not valid UTF-8 is `invalid_json`.
Dagu masks the secrets of the run in each decoded key and string before the check, and in the whole
error text; an error quotes no key of a duplicate field. A result whose stdout text, line end
included, still holds a secret, such as in a number, fails with the reason `stdout`, and so does a
result above `max_output_size`, or whose stdout text or outputs with `tool_calls` are above it,
before Dagu writes it. The schema that Dagu gives the CLI holds no secret of the run in any
spelling, or the step fails before its CLI starts.

| Reason | Case |
| --- | --- |
| `no_result` | The CLI gave no structured result, or no final text for a typed reply. |
| `invalid_json` | The result is not valid JSON, or has a duplicate field. |
| `schema_mismatch` | The value does not match the schema, or has an unknown field. |

Each reason is a failure of the kind `error`. A failed attempt publishes no output.

**Outputs.** On success, the step writes the result as one line of JSON to stdout, with keys in
sorted order. Each property is the output `${steps.<id>.outputs.<name>}`, as in Spec 012 and Spec
059. A step with no `output_schema` has a text result. The section of each provider defines how
Dagu takes it. Dagu writes it to stdout and publishes no property. The raw stream
of the CLI goes to a file next to the stdout log, with the suffix `.stream.jsonl`. Dagu removes the
file with the logs of the run.

**tool_calls.** A successful attempt publishes the output `${steps.<id>.outputs.tool_calls}`. It is
a JSON array of strings, one entry for each tool call of the agent, in the order in which the calls
start. A call that fails is in the list. A workflow can compare it with a claim of the agent. The
tool through which the CLI returns a structured result is not in the list.

| Call | Name |
| --- | --- |
| A tool of the bridge | Its tool name, such as `<name>` of an entry of `dags` |
| A tool of the MCP gateway | The name that the MCP gateway gives the tool |
| A built-in tool | Its name in `tools.builtin`: `read`, `write`, `edit`, `search` or `shell` |
| Any other tool | The name that the CLI gave |

**Free text.** Dagu puts the free text of an agent in no other step by itself. The stdout, the stream
and the text result reach a later step only through a reference that the author writes, such as the
`output:` variable of the step. A prompt has only the references that the author wrote in it. Each output of an `agent.run` step, its typed result and `tool_calls` included, is an ordinary
step output that any field can read. The agent controls it, so a workflow that decides on it checks
it in a later step.

## Failure kinds

Each attempt has one kind: `ok`, `auth_required`, `rate_limited` or `error`. Dagu writes
`agent: attempt ended <kind>` to stderr for each failed attempt of the CLI. A failure before the CLI
starts, such as a failed start check, writes no such line. A failure of the kind `error` has a
reason. The reason `command` is a command that Dagu cannot build for the attempt, and the reason
`exit` an exit code of the CLI other than 0 for which the provider gives no other reason. A CLI that
started and ended with no exit status, as when its sandbox ended, fails the attempt with the reason
`exit`, and the error gives the cause. No reason of the provider, the check at start, or the relay
replaces it. Dagu keeps the stream of that CLI.

The step exit code is 77 for `auth_required` and 75 for `rate_limited`. For `error` it is the
process exit code, or 1. A workflow can select these codes with `continue_on` and `retry_policy`.

The section of each provider states how Dagu reads the kind and the reason from the CLI. When the
outcome of the CLI is a failure, the check at start fails, or a text agent on a model connection
exits with 0, and no stop or timeout ended the attempt, the last outcome that the relay of the
attempt recorded decides: when the gateway gave the latest model request a reason of
[Failure Reasons](094-ai-gateway.md#failure-reasons) of Spec 094, that reason and its kind replace
those that Dagu reads from the CLI. The reason `provider_error` names no cause, so a CLI that reads
`auth_required` or `rate_limited` keeps that kind and its reason. The section of each provider
states its exceptions for the check at start. When the outcome of the CLI is `ok` and the check at
start passed or did not apply, a failure to save the stream, to validate the result or to write
stdout keeps its own kind and reason.

**Authentication.** An attempt of the kind `auth_required` fails the step with the code 77. Dagu
does not wait and `retry_policy` does not retry it. A new attempt with the same credential cannot
succeed.

**Rate limit.** A `rate_limited` attempt fails the step at once with the code 75. The step has no
wait of its own. A step that must wait for a limit uses `retry_policy` with `exit_code: [75]` and
`interval_sec`. Each retry is a new execution of the step, and Dagu waits `interval_sec` before it.

**Retry policy.**

- `retry_policy` never retries `auth_required`.
- `retry_policy` retries `rate_limited` and `error` as for any step. `retry_policy.exit_code` can
  select 75.

## The provider `claude`

`claude` has every capability of [Capabilities](#capabilities), and the built-in tools `read`,
`write`, `edit`, `search` and `shell`.

### Keys and flags of `claude`

| Key | CLI value |
| --- | --- |
| `system` | `--append-system-prompt`. The CLI keeps its own prompt. |
| `prompt` | The whole stdin of the CLI, after `-p`. Dagu ends stdin after the prompt, so a prompt that starts with `-` or names a subcommand is never read as one. |
| `connection` | No flag. The adapter of `claude` points the CLI at the gateway of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. A model alias or a full name. |
| `effort` | `--effort`. |
| `output_schema` | `--json-schema`. |
| `max_tool_iterations` | `--max-turns`. A step with no key passes no `--max-turns` flag. |
| `tools.builtin` | `--tools`, `--allowedTools` and `--disallowedTools`. See [Spec 090](090-agent-tools.md). |
| `dags` | The tool bridge, in `--mcp-config`. Each tool is the allow rule `mcp__dagu__<name>`. |
| `mcp_servers` | The MCP gateway of the step, as one server named `dagu_gateway` in `--mcp-config` ([Spec 095](095-mcp-servers.md#clis)). Each tool that the gateway offers is the allow rule `mcp__dagu_gateway__<tool>`. |
| `skills` | Files in the agent directory, the config directory of the CLI. The tool `Skill` is in `--tools` and `--allowedTools`. See [Skills of `claude`](#skills-of-claude). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `timeout_sec` | Dagu stops the step. |

For `max_tool_iterations` set to N, Dagu passes N as `--max-turns`, and maps the result
`error_max_turns` of Claude Code to the reason `max_tool_iterations`.

### Flags of the claude provider

For the provider `claude`, Dagu builds the command in this order. A flag is absent when its key is
absent.

| Order | Flag | Source |
| --- | --- | --- |
| 1 | `-p` | Always. The prompt is the stdin. |
| 2 | `--output-format stream-json --verbose` | Always. |
| 3 | `--no-session-persistence` | A step that is no chat step and names no conversation. A chat or conversation step passes `--session-id <id>` on its first turn and `--resume <id>` on each later one ([Spec 114](114-agent-conversations.md#turns-of-agentrun-and-harnessrun)). |
| 4 | `--permission-mode dontAsk` | Always. |
| 5 | `--model <value>` | The model of the step, from `model` or the `llm` block ([Spec 093](093-model-connections.md#keys)). |
| 6 | `--effort <level>` | `effort`. It comes right after `--model`. |
| 7 | `--append-system-prompt <text>` | The merged `system`. |
| 8 | `--tools <names>` | The built-in tools. `""` when there is none. |
| 9 | `--allowedTools <rule>...` | The allow rules: the built-in tools, then the tools of the bridge, then the tools of the MCP gateway. One flag. Each rule is one argument. |
| 10 | `--disallowedTools <rule>...` | The deny rules. |
| 11 | `--strict-mcp-config --mcp-config <path>` | Always. The path is the MCP config that Dagu writes for the attempt. With no bridge and no `mcp_servers`, the config has no server. |
| 12 | `--max-turns <n>` | `max_tool_iterations`. |
| 13 | `--json-schema <json>` | `output_schema`, as one line. |
| 14 | `--setting-sources user` | Always. The adapter of `claude` loads only the settings of the config directory of the attempt, which holds none ([Spec 093](093-model-connections.md#clis)). |

| Neutral entry | CLI value |
| --- | --- |
| `read`, `write`, `edit` | `Read`, `Write`, `Edit` |
| `search` | `Grep` and `Glob` |
| `shell` | `Bash`. Each pattern gives the rule `Bash(<pattern>)`, an allow or a deny rule. |
| A mounted skill | `Skill`, in `--tools` and in `--allowedTools`. |

Dagu does not pass `--bare`: the mount of [Skills of `claude`](#skills-of-claude) is measured with
the bare mode off. A `with` key of an `agent.run` step never becomes a free CLI flag.

The system text and the schema are arguments of the CLI process, and any local user can read them
([Spec 103](103-step-secrets.md#limits)). They must hold no secret. The prompt is the stdin of the
CLI; it holds no secret either, since it reaches the model and the logs of the CLI. [Prompt
template](#prompt-template) refuses a secret reference in the prompt and the system text.

The MCP config has the server `dagu` of the tool bridge, with its URL and the header
`Authorization: Bearer <secret>`, and the server `dagu_gateway` of the MCP gateway when the step has
`mcp_servers`. The MCP config holds the secrets of the bridge and of the gateway. The gateway names each tool
`<connection>__<server>__<tool>`, `<connection>__<tool>` for an `mcp` connection, or
`<name>__<tool>` for an inline entry, so two entries never give one name. The CLI takes at most 64
characters for the name `mcp__dagu_gateway__<tool>`, so a gateway tool with a name of more than 45
characters fails the step when it starts, and the error names the tool. Dagu does not cut the name.
The servers are in the order of their names. The `type` of each server is `http`. The file has the
mode 0400. Dagu deletes it at the end of the attempt.

The CLI takes at most 64 characters for the name `mcp__dagu__<name>`. A tool of the bridge with a
name of more than 53 characters fails the step when it starts.

Each server of `mcp_servers`, a connection or an inline entry, reaches the CLI only through the MCP
gateway of the step. The gateway holds the credential of a connection and the header values of an
inline entry, and the agent holds only the gateway token of the step
([Spec 095](095-mcp-servers.md#one-key)).

### Skills of `claude`

Dagu mounts the whole folder of each skill, as the step reads it when the attempt starts
([Spec 090](090-agent-tools.md#skill-list)), in `<agent directory>/skills/<name>/`. The
mount holds the original bytes of `SKILL.md` and every file of `references/`, `assets/` and
`scripts/`. The agent can read each of these files. Dagu does not rewrite `SKILL.md`. The agent
directory is a new directory of the attempt. It is the config directory of the CLI,
`CLAUDE_CONFIG_DIR`, in place of the empty one of the adapter ([Spec
093](093-model-connections.md#clis)), and holds no settings and no sign-in. The CLI loads the skills
of its config directory under `--setting-sources user`. Dagu adds the tool `Skill` to the tool
lists, and deletes the directory at the end of the attempt.

The worker user owns the agent directory and every file in it. Each directory has the mode 0700
and each file the mode 0400. The CLI runs as the owner and can change the directory, as it can
change any file of the worker user.

The real CLI finds the mounted skills. Claude Code 2.1.347 lists each one in the field `skills` of the
event `system/init`. The tool `Skill` gives the text of `SKILL.md` to the model.

A `claude` step has no tool `load_skill`, because the CLI reads the files.

### Stream of `claude`

**Check at start.** The CLI reports each MCP server in the event `system/init` (`mcp_servers`, with
`name` and `status`). When the server `dagu` does not have the status `connected`, the attempt
fails with the kind `error` and the reason `bridge_unavailable`. When the server `dagu_gateway`
does not have the status `connected`, the attempt fails with the kind `error` and the reason
`gateway_unavailable`. The check applies only to a server that the attempt configured. Dagu reads
the first event `system/init`; a stream with no such event gets no check of the bridge. An attempt
that configured `dagu_gateway` needs both: the first `system/init` gives `dagu_gateway` the status
`connected`, and the MCP gateway accepted a request with the secret of the attempt before the CLI
ended. Otherwise it fails with `gateway_unavailable`, also with no `system/init` and also after a
result with `subtype: "success"`. When the check fails, a
kind `auth_required` or `rate_limited`, of the CLI or of the gateway of Spec 094, stays the kind of
the attempt. A failure of the gateway of the kind `error` does not replace the reason of the
check.

**Extraction.** Dagu takes `structured_output` of the last message with `type: "result"` in the
stream. The stream has one JSON object per line. Dagu ignores a line that is not JSON. Dagu never
reads JSON from the free text field `result`. The text result is the field `result` of the last
result message.

**tool_calls.** The list has each `tool_use` block of the stream, except the tool `StructuredOutput`.
A call that the CLI denied is in the list. Dagu normalizes the names:

| Call | Name |
| --- | --- |
| `mcp__dagu__<name>` | `<name>` |
| `mcp__dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `Read`, `Write`, `Edit` | `read`, `write`, `edit` |
| `Grep`, `Glob` | `search` |
| `Bash` | `shell` |
| Any other name | The name that the CLI gave. |

**Detection with claude.** Dagu uses the final result and the last assistant message. It does not
use the events `system/api_retry`, because the CLI can recover from them.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, a result with `subtype: "success"` and `is_error: false`. |
| `auth_required` | `is_error: true` and the error `authentication_failed` on the last assistant message, or `api_error_status` 401. |
| `rate_limited` | `is_error: true` and the error `rate_limit` on the last assistant message, or `api_error_status` 429. |
| `error` | Any other case: `error_max_turns`, `error_during_execution`, `error_max_budget_usd`, or no result message. |

A failure of the kind `error` has a reason:

| Reason | Case |
| --- | --- |
| `exit` | The CLI exited with a code other than 0 and wrote no result message. Or it reported success and exited with a code other than 0. |
| `no_result` | The CLI exited with the code 0 and wrote no result message. Or the step has `output_schema` and the result has no `structured_output`. |
| `max_tool_iterations` | The result has the subtype `error_max_turns`. |
| `schema_mismatch` | The result has the subtype `error_max_structured_output_retries`, or the value does not match the schema. |
| `invalid_json` | See [Typed result](#typed-result). |
| `error_max_budget_usd`, `error_during_execution` | The result has this subtype. |
| The subtype of the result, or `error` | The result is an error with another subtype. |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable` | See [Tool bridge](#tool-bridge). |
| `gateway_unavailable` | The CLI did not reach the MCP gateway of the step. See [Tool bridge](#tool-bridge). |
| `mcp_config`, `json_schema`, `stdout` | Dagu could not write the MCP config, the schema flag or the result. |
| `skills_mount` | Dagu could not mount a skill. See [Skills](#skills). |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

The reason of an attempt of the kind `auth_required` or `rate_limited` is the name of the kind.
With a model connection, a 401 of the provider to the stored key is the kind `auth_required` with
the reason `key_rejected` of [Spec 093](093-model-connections.md#errors).

A text test is a fallback when the structured fields are absent: the result has `is_error: true`,
the last assistant message has no error and the result has no `api_error_status`. Dagu then reads
the field `result` of the result message, with case ignored. A text with `/login` is
`auth_required`. A text with both `hit your` and `limit` is `rate_limited`. Any other text is
`error`.

## The provider `codex`

`codex` has every capability of [Capabilities](#capabilities), and the built-in tools `write`,
`edit` and `shell` of [Built-in tools of `codex`](#built-in-tools-of-codex).

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as [Spec 090](090-agent-tools.md#use-at-run-time) defines them: their inputs, their
text results, and when the step has `read_skill_file`. The agent reads `SKILL.md` and the files that
`read_skill_file` returns.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI. A
request counts unless the CLI marks it as a compaction of the history, a prewarm or a memory
request, so a retry of a turn by the CLI and a request of a kind that Dagu does not know count too.
The relay passes N requests that count, and refuses each later one with the reason
`max_tool_iterations` of [Spec 094](094-ai-gateway.md#failure-reasons), so no provider gets it.
The CLI then fails, and the attempt fails with the kind `error` and that reason, also when
a request that was open before the refusal ends after it.

A setting of the attempt that decides the model route, the tools or the tool bridge MUST reach the
CLI in a way that no other configuration file can override, and that the user of the CLI cannot
replace. No secret is in the arguments or the configuration files of the CLI.

This version does not give:

- the built-in tools `read` and `search`: the CLI has no tool that reads or searches files other
  than its shell.
- `write` without `edit`, or `edit` without `write`: the one patch tool of the CLI adds, changes,
  deletes and moves files.
- `shell` with `write` or `edit`: the CLI holds its shell to the patterns of the step only in a
  mode that refuses every patch.

### Command of `codex`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. |
| `system` | The setting `developer_instructions`, as a TOML string. |
| `connection` | No flag. The adapter of `codex` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. |
| `effort` | The setting `model_reasoning_effort`. |
| `tools.builtin` | The model catalog and the settings of [Built-in tools of `codex`](#built-in-tools-of-codex). |
| `dags` | The tool bridge, as the server `dagu` of a setting. See [Tool bridge of `codex`](#tool-bridge-of-codex). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway` of a setting. See [Tool bridge of `codex`](#tool-bridge-of-codex). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The setting `developer_instructions` lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `output_schema` | `--output-schema <file>`: a new file of the attempt that holds the schema as one line, which the CLI can read and cannot change. Dagu removes it with the attempt. |
| `timeout_sec` | Dagu stops the step. The CLI does not end by itself while the provider does not answer. |

Dagu runs `codex exec --json --ephemeral --skip-git-repo-check --strict-config --profile dagu --cd
<folder>`, then `--model`, then `--output-schema` for a step with `output_schema`, then `-- -`. A
chat or conversation step leaves out `--ephemeral`, and a turn that continues its conversation ends with `resume
<id> -` instead of `-- -` ([Spec 114](114-agent-conversations.md#turns-of-agentrun-and-harnessrun)). The
CLI runs in the folder of [Working directory](#working-directory), which `--cd` names. Its `HOME`
is the config folder of the attempt, its `CODEX_HOME`. The settings of the attempt are one
`key=value` line of TOML each in `dagu.config.toml` of `CODEX_HOME`, the profile that `--profile`
loads above the `config.toml` of the adapter ([Spec 093](093-model-connections.md#clis)), so no
argument holds a setting. A configuration of the project ranks above a profile, but the project of
the working directory is never trusted, so its configuration does not load, and a configuration of
the host that ranks above the profile stops the step ([Configuration of the
host](#configuration-of-the-host)). The settings are the model catalog, then these, then those of
the [built-in tools](#built-in-tools-of-codex), then the servers of the [tool bridge and the MCP
gateway](#tool-bridge-of-codex), then `developer_instructions`:

| Settings | Effect |
| --- | --- |
| `model_catalog_json=<file>` | The model catalog of the attempt: a new file of the attempt, which the CLI can read and cannot change, with one entry for the model of the step. The entry decides the tools of the CLI, whatever the model: the shell tool only with `shell`, the patch tool only with `write` and `edit`, and no JavaScript tool. It gives the CLI no instructions of its own, and the rest of the metadata that the CLI gives a model that it does not know. |
| `web_search="disabled"`, `features.view_image=false`, `features.goals=false`, `features.sleep_tool=false`, `agents.enabled=false`, `tools.experimental_request_user_input.enabled=false` | The model gets none of these tools of the CLI. |
| `features.plugins=false`, `skills.include_instructions=false`, `skills.bundled.enabled=false`, `project_doc_max_bytes=0` | No plugin, skill or instruction file of the host or the project reaches the model. |
| `check_for_update_on_startup=false`, `features.statsig_gates=false`, `analytics.enabled=false`, `feedback.enabled=false`, `otel.metrics_exporter="none"`, `history.persistence="none"` | The CLI sends no other traffic and keeps no history. |
| `project_root_markers=[]` | No folder around the working directory counts as a project. |

The rule for a tool of the CLI is its effect. Reading a file, learning whether a file exists or
whether it holds a text, is an effect. The model has the tools that the catalog gives, the tools of
the [tool bridge and the MCP gateway](#tool-bridge-of-codex), and no other tool of the CLI.

`CODEX_HOME` is a new folder of the attempt ([Spec 093](093-model-connections.md#clis)) that holds
only the two configuration files and the command rules of `shell`, and the `HOME` of the CLI holds
no skill. So no configuration,
sign-in or skill of the user loads. The project of the working directory is never trusted, so no
configuration, rule or hook of the working directory or of a repository loads. A step with no
built-in tool runs the CLI in an empty folder, so no skill of the host, the user or the working
directory reaches the model, also when the prompt names it with `$<name>`. A step with a built-in
tool runs the CLI in the working directory of the step, and a skill of its folder `.agents/skills`
reaches the model when the prompt names it with `$<name>`.

### Built-in tools of `codex`

The built-in tools of the step decide the approval and the sandbox of the CLI:

| `tools.builtin` | Tool of the model | Settings | Effect |
| --- | --- | --- | --- |
| None | None | `approval_policy="never"`, `default_permissions="dagu"`, `permissions.dagu.filesystem={":root"="deny"}` | The CLI asks no one, and its permission profile denies each read and write of a tool on every drive. |
| `write` and `edit` | The patch tool | `approval_policy="never"`, `sandbox_mode="danger-full-access"` | The CLI asks no one and has no sandbox. A patch adds, changes, deletes or moves any file that the user of the CLI can change, also outside the working directory. |
| `shell` | The shell tool | `projects={"<folder>"={trust_level="untrusted"}}`, `sandbox_mode="read-only"` | The working directory, as `--cd` names it, is an untrusted project, and the CLI has no approval policy. It runs a command that a rule of the attempt allows, and refuses every other command and every patch. An allowed command runs outside the sandbox of the CLI, as the user of the CLI, with every file and network that this user can reach. |

For `shell`, Dagu writes the command rules of the attempt in `CODEX_HOME`: for each pattern of
`allow` a rule that allows the commands that start with its words, and for each pattern of `deny` a
rule that forbids them. A forbidding rule wins over an allowing one. A rule has no wildcard: the
final ` *` of a pattern, any arguments, is no word of its rule, and a pattern with no final ` *`
also matches a command with more arguments. A rule that names a program also matches the program by
its path, such as `/usr/bin/git` for `git`. The CLI runs a script of several commands only when a
rule allows each of them. A pattern with another `*`, a quote or a backslash fails the attempt
before its CLI starts, with the kind `error` and the reason `command`, since the CLI matches no
wildcard and matches the words of a command without their quotes.

On Windows, the CLI has no sandbox unless its host sets one up:

- Guaranteed: the tools of the model, as the model catalog decides them.
- Guaranteed: with `shell`, the CLI runs only a command that a rule allows.
- Guaranteed: a step does not run on a host with a [configuration of
  codex](#configuration-of-the-host) that the configuration of the attempt cannot override.
- Not guaranteed: the permission profile of a step with no built-in tool, which no sandbox enforces;
  the model has no tool of the CLI that it would confine.
- Not guaranteed: a skill of the folder `.agents\skills` of the Windows profile of the user of the
  CLI reaches the model when the prompt names it with `$<name>`, since the CLI finds that profile
  from Windows, not from `HOME`.

#### Tool bridge of `codex`

An attempt with a tool bridge gives the CLI the server `dagu` in one setting of its profile:

```text
mcp_servers.dagu={url="<url>",bearer_token_env_var="TOOL_BRIDGE_AUTH",required=true,default_tools_approval_mode="approve",tool_timeout_sec=<seconds>}
```

An attempt with an MCP gateway gives the CLI the server `dagu_gateway` in a setting of the same
form, with the variable `MCP_GATEWAY_AUTH`.

| Part | Effect |
| --- | --- |
| `url` | The address of the server. |
| `bearer_token_env_var` | The CLI reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu_gateway`. No argument and no file holds the secret. |
| `required=true` | The CLI does not start when it cannot connect to the server. |
| `default_tools_approval_mode="approve"` | The CLI runs each call of a tool of the server and asks no one, also in an untrusted project. |
| `tool_timeout_sec` | The time limit of the CLI for one call: `timeout_sec` of the step, rounded up to a second, or one year (31536000) for a step with no `timeout_sec`. A call starts after the step, so the timeout of the step, not the CLI, ends a call, and the stop of the step ends its child run. |

The sandbox of the tools of the CLI does not limit the CLI itself, which connects to the servers.
The model reaches each tool of a server directly, in the namespace `mcp__<server>`, as
`mcp__dagu__<name>` or `mcp__dagu_gateway__<name>`. The name that the model sees has `_` for each
`.` and `-`. When two tools of a server get the same such name, such as `a-b` and `a_b`, the CLI
adds a hash of the tool to the name of each. The CLI calls a tool by its own name, so each name
reaches its own tool. The CLI takes at most 128 characters for `mcp__<server>__<name>`: more than
any tool name of [Spec 090](090-agent-tools.md) for the bridge, and a tool of the MCP gateway with
a name of more than 109 characters fails the step when it starts, with an error that names the
tool.

While the CLI has an MCP server, the model has the tools `list_mcp_resources`,
`list_mcp_resource_templates` and `read_mcp_resource` of the CLI. They reach only the bridge and
the MCP gateway, which have no resource, so they read nothing. A call of one is not a call of a tool
of a server. The stream reports such a call under the server that the call names, and a call of
`list_mcp_resources` or `list_mcp_resource_templates` that names no server under `codex`. A step
of `codex` cannot have a tool of the bridge with one of their names: the loader refuses it with an
error that names the tool.

**Check at start.** A failed start of the CLI writes no event. When the attempt fails and the bridge
got no request with the secret of the attempt before the CLI ended, the reason is
`bridge_unavailable`, with the kind `error`. The same holds for the MCP gateway, with the reason
`gateway_unavailable`. A successful attempt stays a success, also when it called no tool. A failure
of the kind `auth_required` or `rate_limited` of the gateway of Spec 094 keeps its kind.

#### Configuration of the host

Some configuration and some skills of codex do not come from `CODEX_HOME` or `HOME`, and the
configuration of the attempt cannot override them: a configuration of the system, a managed
configuration that ranks above the configuration of the attempt, requirements that can name a provider, a model catalog or a configuration server, the
hooks and the command rules of the system, which load also with no configuration of the system,
and the skills of the system. Such a file can add an MCP server or a hook, allow a command, change
the model route or give the model a skill. While the host has one, a step of `codex` fails before
its CLI starts, and the error names the file. Dagu looks for these, as codex finds them:

| OS | Files and folders |
| --- | --- |
| Linux and macOS | `/etc/codex/config.toml`, `/etc/codex/managed_config.toml`, `/etc/codex/requirements.toml`, `/etc/codex/hooks.json`, `/etc/codex/rules/*.rules`, `/etc/codex/skills` |
| macOS | Also the managed preferences of the domain `com.openai.codex` in `/Library/Managed Preferences` |
| Windows | `config.toml`, `requirements.toml`, `hooks.json`, `rules\*.rules` and `skills` in the folder `OpenAI\Codex` of ProgramData, and the registry value `HKLM\SOFTWARE\Policies\OpenAI\Codex\RequirementsPath`, which names other requirements |

A file whose presence Dagu cannot read counts as present.

### Stream of `codex`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not JSON. The
text result is the field `text` of the last completed item `agent_message`, which MUST be a string.
An item `error` is a notice of the CLI, not a failure. When the last completed agent message has a
text that is not a string, or a line after it is an object that does not decode or is longer than
Dagu reads, the final answer is lost: the attempt fails with `no_result`, and no earlier message
stands in for it.

**Typed result.** The CLI gives the model the schema of `output_schema` as a strict schema of its
answer, as the step gives it, and does not check the answer. The channel of the typed result is the
text of the last completed item `agent_message`, as for the text result. Dagu decodes and validates
that text as the JSON value of the result, as [Typed result](#typed-result) states: a text that is
`null` with only JSON whitespace around it is no result, and a text that is not valid UTF-8 is not
valid JSON. An earlier message is never the result. A model API that
refuses the schema as strict, such as one with a property that is not in `required`, fails the
model request, and the attempt fails.

**tool_calls.** The calls of the tools of the bridge and of the MCP gateway come from the server,
which records each call that it gets, a refused or failed one included, since the CLI can drop an
event. An item `mcp_tool_call` of the server `dagu` or `dagu_gateway` stands for the next such call
of its tool that the stream has not named, so no call is in the list twice. An item
`command_execution` is `shell`, a command that the CLI refused included. An item `file_change` is
`write` when it only adds files, and `edit` otherwise. A forbidden command and a refused patch have
no item, so the list does not name them. Every other item, such as a resource tool of the CLI or a
call that never reached its server, is in the list as `<server>/<tool>`, a name that no tool of the
bridge has, in the order in which the items start.

**Token counts.** The step records the `usage` of each event `turn.completed`.

**Detection with codex.** The CLI reports no failure kind, so a failed attempt has the kind `error`
unless the relay of the attempt gives another ([Failure kinds](#failure-kinds)).

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, an event `turn.completed`, and an agent message. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `turn_failed` | The CLI wrote the event `turn.failed`. |
| `exit` | The CLI exited with a code other than 0 and wrote no `turn.failed`. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and wrote no `turn.completed`, or no agent message, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `codex`](#the-provider-codex). |
| `invalid_json`, `schema_mismatch` | See [Typed result](#typed-result). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `command` | A pattern of `shell` that the CLI cannot match (see [Built-in tools of `codex`](#built-in-tools-of-codex)), or a schema file that Dagu could not write. |
| `bridge_unavailable`, `gateway_unavailable` | The attempt failed, and the CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `codex`](#tool-bridge-of-codex). |
| `stdout` | Dagu could not write the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `goose`

`goose` has every capability of [Capabilities](#capabilities), and the built-in tools `write` and
`edit`. It has no `read` and no `search`: goose has no tool that reads or searches a text file. It
has no `shell`: the shell tool of goose takes no command patterns, so it cannot keep the `allow`
and `deny` patterns of [Spec 090](090-agent-tools.md#the-builtin-category).

The model always has the tool `load_skill` of goose and the skills `goose-doc-guide` and
`web-search` that goose builds in: no setting of goose removes them. `load_skill` reads only the
files of a skill that goose found, and both skills are texts that tell the model to use the shell
tool, which a step never has.

Dagu mounts the whole folder of each skill of the step, as for `claude`, in
`<agent directory>/.agents/skills/<name>/`, and the agent directory is the `HOME` of the CLI. goose
lists each skill with its description in its instructions. Its tool `load_skill` gives the text of
`SKILL.md` for the name of the skill, and each other file of the skill for `<name>/<path>`.

For `max_tool_iterations` set to N, Dagu passes N as `--max-turns`. goose sends at most N model
requests of its agent loop, and ends the attempt with an error of the kind `resourceExhausted`
when the model asks for one more turn. Dagu maps that error to the reason `max_tool_iterations`.

This version does not give `goose`:

- `effort`: goose sends an effort only for a model of its own catalog, so a step of `goose` with
  `effort` fails validation with `effort_unsupported` of
  [Spec 093](093-model-connections.md#errors).
- `mcp_servers` in `harness.run`: the flag of goose that adds an HTTP server takes no header, so
  the CLI cannot send the token of the MCP gateway.
- A step on Windows, and a step on a host with a [configuration of goose](#configuration-of-goose)
  that the attempt cannot override.

### Command of `goose`

| Key | CLI value |
| --- | --- |
| `prompt` | The field `prompt` of the recipe of the attempt. |
| `system` | The field `instructions` of the recipe. goose keeps its own prompt, and adds the text after its list of skills. |
| `connection` | No flag. The adapter of `goose` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. |
| `dags` | The tool bridge, as the extension `dagu` of the recipe. See [Tool bridge of `goose`](#tool-bridge-of-goose). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `mcp_servers` | The MCP gateway of the step, as the extension `dagu_gateway` of the recipe ([Spec 095](095-mcp-servers.md#clis)). |
| `tools.builtin` | The extension `developer` of goose in the recipe, with the tools `write`, `edit` or both as its only tools. |
| `skills` | Files in the agent directory. |
| `max_tool_iterations` | `--max-turns <n>`. A step with no key passes no `--max-turns`. |
| `output_schema` | The field `response.json_schema` of the recipe. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `goose run --no-session --output-format stream-json --recipe <file>`, then `--model`,
then `--max-turns` for a step with `max_tool_iterations`. Dagu does not pass `--no-profile`, which
drops the extensions of a recipe. The CLI runs in the folder of [Working
directory](#working-directory), with these variables beside those of the adapter:

| Variable | Effect |
| --- | --- |
| `GOOSE_MODE=auto` | goose runs each tool call of the model and asks no one. |
| `CONTEXT_FILE_NAMES=[]` | No hint file, such as `AGENTS.md` or `.goosehints`, of the working directory or a folder around it reaches the model. |
| `GOOSE_DISABLE_SESSION_NAMING=true` | goose sends the model no request for a title of the session. |
| `HOME` | The agent directory when the step has a skill, and the empty config folder of the attempt otherwise, so no skill of the user loads. |

**Recipe.** The recipe is a new file of the attempt, the only file of its folder, which only the
user of the CLI can read and no one can change. Dagu removes it with the attempt. It holds the
prompt, the system text, the schema, and the secrets of the bridge and of the MCP gateway, and no
argument holds any of them. goose renders the whole file as a template before it reads it as YAML,
so Dagu writes the recipe as JSON with each `{` of a string as the escape `{`. The prompt, the
system text and the schema reach the model as the step wrote them, braces and quotes included.

The recipe lists every extension of the attempt: the extension `developer` when the step turns on
a built-in tool, then the bridge, then the MCP gateway. A step with none of them gets an empty
list. So no extension of the profile of goose and no server of a plugin loads. The model also has
`load_skill`, and the tool `final_output` for a step with `output_schema`.

`GOOSE_PATH_ROOT` is the empty config folder of the attempt, so no config, sign-in, skill or hint of
the user loads ([Spec 093](093-model-connections.md#clis)). goose keeps its state and its logs
there, and Dagu removes them with the attempt. The CLI runs in an empty
folder, so no skill of a repository loads. A step that turns on a built-in tool runs the CLI in the
working directory of the step: goose then also loads the skills of `.agents/skills`,
`.goose/skills` and `.claude/skills` and of the plugins of `.agents/plugins` of that folder, which
the author of the step controls. The tools `write` and `edit` reach every file that the user of the
CLI can write.

At each start goose also fetches the public model catalog of `models.dev`, with no data of the
step. No setting of goose turns that request off, and this version does not stop it.

#### Tool bridge of `goose`

An attempt with a tool bridge gives the CLI the extension `dagu` in the recipe:

```text
{"type":"streamable_http","name":"dagu","uri":"<url>","headers":{"Authorization":"Bearer <secret>"},"timeout":<seconds>}
```

| Part | Effect |
| --- | --- |
| `uri` | The address of the bridge. |
| `headers` | The secret of the bridge. No variable of the CLI holds it, so no process that the CLI starts gets it. |
| `timeout` | The time limit of the CLI for a request to the bridge: `timeout_sec` of the step, rounded up to a second, or one year (31536000) for a step with no `timeout_sec`. The timeout of the step, not the CLI, ends a call. |

The MCP gateway is the extension `dagu_gateway` in the same form, with the secret of the gateway.
goose runs each call of a tool of either and asks no one.

The model reaches each tool of the bridge as `dagu__<name>`, and each tool of the gateway as
`dagu_gateway__<tool>`. goose passes a name of at most 64 characters as it is, and cuts a longer
one and adds a hash to it. So a tool of the bridge with a name of more than 58 characters, or a
tool of the gateway with a name of more than 50 characters, fails the step when it starts, and the
error names the tool.

**Check at start.** goose connects to each extension when it starts, before its first model
request. It goes on without an extension that it cannot reach, and can still exit with the code
0. So when the bridge got no request with the secret of the attempt before the CLI ended, the
attempt fails with the kind `error` and the reason `bridge_unavailable`, also when the CLI
reported success. The MCP gateway gets the same check, with the reason `gateway_unavailable`. A
failure of the kind `auth_required` or `rate_limited`, of the CLI or of the gateway of Spec 094,
keeps its kind.

#### Configuration of goose

goose reads `/etc/goose/config.yaml` on Linux and macOS, beside the config of `GOOSE_PATH_ROOT`. A
key of that file that no variable of the attempt sets, such as a lead model or a file of the system
prompt, can change the model route or the instructions of the CLI. While the file exists, a step of
`goose` fails before its CLI starts, and the error names the file. A file whose presence Dagu
cannot read counts as present.

On Windows, goose looks for the skills of the user in the profile folder of the user, whatever
`HOME` holds. A step of `goose` that a process on Windows runs fails before its CLI starts.

### Stream of `goose`

**Extraction.** The CLI writes one JSON event per line, and a banner and warnings that are not
JSON, which Dagu ignores. Each event `message` holds a message of the session. The model streams a
text in parts, each a message with the ID of the whole. The text result is the text of the last
message of the agent that holds a text or a tool request, so a text before a later tool request is
never the answer. When a line after the start of that message is an object that does not decode
or is longer than Dagu reads, the answer is lost: the attempt fails with `no_result`.

**Typed result.** goose gives the model the tool `final_output` with the schema of `output_schema`.
goose checks each call against the schema and refuses one that does not match, and the model can
call it again. The channel of the typed result is the arguments of the last call of
`final_output` that goose accepted. goose also writes the value as its last text, which Dagu does
not read as the result.

**tool_calls.** The list has each tool request of the stream, in order, except the tool
`final_output`. A call that goose refused, such as one of a tool that the attempt does not have, is
in the list. A request whose call goose could not read names no tool and is not in the list.

| Call | Name |
| --- | --- |
| `dagu__<name>` | `<name>` |
| `dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `write`, `edit` | `write`, `edit` |
| Any other name | The name that the CLI gave. |

**Token counts.** The event `complete` gives the token counts of the session. Its input count
includes the cached input tokens. The count of calls is the number of answers of the model in the
stream. A failed attempt writes no event `complete`, and the step records no counts for it.

**Detection with goose.**

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, an event `complete`, and an answer with a text. |
| `auth_required` | The event `error` after a message with an error of the kind `authentication`. |
| `error` | Any other case. goose retries a model request that got the status 429 or 500 three times before it fails, and reports no kind of its own for it, so the relay of the attempt gives the kind ([Failure kinds](#failure-kinds)). |

| Reason | Case |
| --- | --- |
| `max_tool_iterations` | The event `error` after an error of the kind `resourceExhausted`, which goose writes at the limit of `--max-turns`. |
| `turn_failed` | Any other event `error`. |
| `exit` | The CLI exited with a code other than 0 and wrote no event `error`. |
| `no_result` | The CLI exited with the code 0 and wrote no event `complete`, or no answer with a text, or Dagu lost the answer. |
| `invalid_json`, `schema_mismatch` | See [Typed result](#typed-result). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | See [Tool bridge of `goose`](#tool-bridge-of-goose). |
| `command`, `stdout` | Dagu could not write the recipe or the result. |
| `skills_mount` | Dagu could not mount a skill. See [Skills](#skills). |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

The reason of an attempt of the kind `auth_required` is the name of the kind. With a model
connection, a 401 of the provider to the stored key is the kind `auth_required` with the reason
`key_rejected` of [Spec 093](093-model-connections.md#errors).

## The provider `pi`

`pi` has every capability of [Capabilities](#capabilities) but a schema input, and the built-in
tools `read`, `write`, `edit` and `search`.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex). pi loads no skill itself, since it lists a
skill only to a model with its tool `read`.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI.
pi does not mark a compaction of the history, so every request counts. The relay passes N requests,
and refuses each later one with the reason `max_tool_iterations` of [Spec
094](094-ai-gateway.md#failure-reasons), so no provider gets it. The attempt then fails with the
kind `error` and that reason.

This version does not give:

- the built-in tool `shell`: the shell tool of pi runs every command, and no pattern of `allow` or
  `deny` limits it.

### Command of `pi`

| Key | CLI value |
| --- | --- |
| `prompt` | The argument after `--`. pi attaches the file that an argument starting with `@` names, and runs the command that a prompt starting with `/` names, so such a prompt gets one leading space, which the model gets with it. |
| `system` | `--append-system-prompt <file>`: a new file of the attempt that holds the text, which the CLI can read and cannot change. pi adds the text after its own system prompt. |
| `connection` | No flag. The adapter of `pi` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`, with `--provider dagu`. |
| `effort` | `--thinking`. |
| `tools.builtin` | `--tools`: `read`, `write` and `edit` are the tools of pi of the same name, and `search` is its tools `grep`, `find` and `ls`. |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `pi`](#tool-bridge-of-pi). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway`. See [Tool bridge of `pi`](#tool-bridge-of-pi). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The system file lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `pi --mode json --no-session --offline --no-prompt-templates --no-extensions`, then
`--extension builtin:mcp` for an attempt with a tool bridge or an MCP gateway, then the arguments
and options of the adapter, then `--append-system-prompt`, then `--tools <names>` or `--no-tools`,
then `-- <prompt>`. The CLI runs in the folder of [Working directory](#working-directory), with no
stdin.

| Arguments | Effect |
| --- | --- |
| `--mode json`, `--no-session` | The CLI writes one JSON event per line and keeps no session. |
| `--offline` | The CLI makes no network request of its own, such as an update check or the download of a program. |
| `--no-prompt-templates`, `--no-extensions` | No prompt template and no extension of the user, the project or a package loads. `--extension builtin:mcp` loads only the MCP support of the CLI. |
| `--no-approve`, `--no-context-files`, `--no-skills` | The options of the adapter: no setting of the project, no instruction file such as `AGENTS.md`, and no skill reaches the model. |
| `--tools <names>` | The model gets only these tools: the built-in tools of the step, then `mcp__dagu__*` and `mcp__dagu_gateway__*` for the loopback servers of the attempt. pi drops the tools of an MCP server that the list does not name. `--no-tools` when there is none. |

The config folder of the attempt is the agent folder of pi ([Spec
093](093-model-connections.md#clis)). It holds the files of the adapter and `mcp.json`, and pi keeps
its own state there. So no configuration, sign-in, MCP server or skill of the user loads.

The tool `search` runs the programs `rg` and `fd`, which pi cannot download with `--offline`. A step
with `search` fails before the CLI starts, with the reason `command`, when `rg`, or both `fd` and
`fdfind`, are not on the `PATH` of Dagu.

#### Tool bridge of `pi`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in `mcp.json`:

```json
{"mcpServers":{"dagu":{"url":"<url>","headers":{"Authorization":"Bearer ${TOOL_BRIDGE_AUTH}"},"exposure":"direct","timeout":<seconds>}}}
```

| Part | Effect |
| --- | --- |
| `url` | The address of the server. |
| `headers` | The CLI reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu_gateway`. The file holds no secret. |
| `exposure` | `direct`: the model gets each tool of the server as a tool of its own. |
| `timeout` | The time limit of the CLI for one call: `timeout_sec` of the step, rounded up to a second, or a day (86400) for a step with no `timeout_sec`, and at most 2147483. pi never connects to a server with a longer limit. |

The CLI runs each call of a tool of a server and asks no one. pi names a tool
`mcp__<server>__<tool>`, with `_` for each character other than an ASCII letter, a digit or `_`. It
takes at most 64 characters for that name, so a tool of the bridge or of the MCP gateway with a
longer name fails the step when it starts. When tools of a server get the same name, such as `a-b`
and `a_b`, pi ends the name of each of them with a hash of the server and the tool.

**Check at start.** pi connects to its MCP servers before its first model request. It runs on
without a server that it cannot reach, and writes no event about it. When the bridge got no request
with the secret of the attempt before the CLI ended, the attempt fails with the kind `error` and the
reason `bridge_unavailable`, also when the CLI answered. The same holds for the MCP gateway, with
the reason `gateway_unavailable`. A failure of the kind `auth_required` or `rate_limited` of the
gateway of Spec 094 keeps its kind.

### Stream of `pi`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not JSON. The
text result is the text of the message of the last event `message_end` whose message has the role
`assistant`: its text parts, joined with line ends. When a line after that event is an object that
does not decode, or is longer than Dagu reads, the final answer is lost: the attempt fails with
`no_result`, and no earlier message stands in for it.

**tool_calls.** Each event `tool_execution_start` is a call, in the order of the stream. A call of a
tool of the bridge or of the MCP gateway stands for the first call that the server admitted, and
that no earlier event stood for, whose tool pi names as the event does. It takes the name of that
call. A call that reached no server keeps the name that pi gave it. A call that a server admitted
and the stream does not list comes last.

| Call | Name |
| --- | --- |
| `mcp__dagu__<name>` | The tool name of the admitted call |
| `mcp__dagu_gateway__<tool>` | The name that the MCP gateway gives the tool of the admitted call |
| `read`, `write`, `edit` | `read`, `write`, `edit` |
| `grep`, `find`, `ls` | `search` |
| Any other name | The name that pi gave |

**Token counts.** The step records the `usage` of each assistant message, one model request each, a
failed one included. Its input tokens are `input`, `cacheRead` and `cacheWrite`, and its output
tokens `output`, reasoning included.

**Detection with pi.** pi exits with 0 also when its last model request failed, and reports no
failure kind, so a failed attempt has the kind `error` unless the relay of the attempt gives another
([Failure kinds](#failure-kinds)). pi does not send a failed model request again.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, and the last assistant message has the stop reason `stop`. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `turn_failed` | The last assistant message has another stop reason, such as `error`, `length` or `aborted`. |
| `exit` | The CLI exited with a code other than 0, and wrote no assistant message or a last one with the stop reason `stop`. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and wrote no assistant message, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `pi`](#the-provider-pi). |
| `command` | A step with `search` on a host without `rg` or `fd`. See [Command of `pi`](#command-of-pi). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `pi`](#tool-bridge-of-pi). |
| `mcp_config`, `stdout` | Dagu could not write `mcp.json` or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `qwen`

`qwen` has every capability of [Capabilities](#capabilities), and the built-in tools `read`,
`write`, `edit` and `shell`. `write` and `edit` turn on only together, since the edit tool of the
CLI also writes a new file.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex).

For `max_tool_iterations` set to N, Dagu passes N as `--max-session-turns`. The CLI counts each
model turn, and not a retry of a request. It ends before turn N+1 with the exit code 53 and no
result event. The attempt then fails with the kind `error` and the reason `max_tool_iterations`,
and the step exit code is 53.

Dagu runs the CLI bare (`--bare`). Without it, the CLI reads the settings of the system, the user
and the project, where an entry of `modelProviders` can send the model requests to another base
URL. It also loads instruction files and skills of the home and the working directory, and makes
model requests of its own: a memory request after the answer, and a check of each tool call that
needs approval. The bare mode keeps all of these out. A setting that decides the model route, the
tools or the tool bridge is then an argument or a variable of the attempt, which no file of the
user or the project overrides.

This version does not give:

- the built-in tool `search`: a bare run has no search tool.
- a tool `write` apart from `edit`: a bare run has no write tool of its own.
- `effort`: a bare run takes the effort from no flag, variable or setting, so the adapter of
  `qwen` accepts no level ([Spec 093](093-model-connections.md#clis)).
- an end of the CLI by itself while the provider limits the rate: the CLI retries a request that
  gets the status 429 for 10 minutes or more. The timeout of the step ends such a wait.
- the protocol `openai-responses` ([Spec 093](093-model-connections.md#choosing-the-protocol)): the
  Responses route of the CLI posts to `/v1/responses`, which the relay does not serve.

### Command of `qwen`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. |
| `system` | `--append-system-prompt`. The CLI keeps its own prompt. |
| `connection` | `--auth-type openai` on `openai-chat`, and `--auth-type anthropic` on `anthropic-messages`. The adapter of `qwen` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. |
| `effort` | None. See [The provider `qwen`](#the-provider-qwen). |
| `tools.builtin` | `--exclude-tools` and `--allowed-tools`. See the table below. |
| `dags` | The tool bridge, as the server `dagu` of `--mcp-config`. See [Tool bridge of `qwen`](#tool-bridge-of-qwen). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway` of `--mcp-config`. See [Tool bridge of `qwen`](#tool-bridge-of-qwen). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. `--append-system-prompt` lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | `--max-session-turns`. |
| `output_schema` | `--json-schema @<file>`: a new file of the attempt that holds the schema as one line, which the CLI can read and cannot change. Dagu removes it with the attempt. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `qwen --output-format stream-json --auth-type <type> --bare --chat-recording=false`, with
the type of the protocol, then `--model`, then `--append-system-prompt`, then `--exclude-tools`,
then `--allowed-tools`, then `--mcp-config`, then `--max-session-turns`, then `--json-schema`. A
flag is absent when its key is absent, but `--exclude-tools` and `--mcp-config` are always there.
Each rule of a tool is one argument. The CLI runs in the folder of [Working
directory](#working-directory). Its `HOME`, `USERPROFILE` and `QWEN_HOME` are the empty config
folder of the attempt ([Spec 093](093-model-connections.md#clis)).

On `anthropic-messages`, the CLI asks in each request for extended thinking with a budget of 32000
tokens, so the model of the step must support extended thinking.

| Setting | Effect |
| --- | --- |
| `--bare` | No settings file, instruction file such as `QWEN.md`, skill, hook, extension, or MCP server but those of `--mcp-config` loads. The CLI makes one model request for each turn and none of its own. |
| `--chat-recording=false` | The CLI keeps no transcript of the session. |
| `QWEN_CODE_UNATTENDED_RETRY=0` | A model request that keeps failing ends the run after the retries of the CLI, and the CLI does not wait for capacity with no end. |
| `QWEN_USAGE_STATISTICS_ENABLED=false`, `QWEN_CODE_MODELS_DEV_REFRESH=off` | The CLI sends no usage statistics and fetches no model catalog. |

The CLI also reads the first `.qwen/.env` or `.env` file in its working directory or a folder above
it, and the `.env` files of its home. A variable from such a file applies only when the
environment of the CLI does not set it, so no such file changes a variable of this section or of
the adapter.

| Neutral entry | CLI value |
| --- | --- |
| `read` | `read_file` |
| `write`, `edit` | `edit`, which is also the allow rule `edit` |
| `shell` | `run_shell_command`. Each allow pattern gives the allow rule `run_shell_command(<pattern>)`, and each deny pattern the same deny rule in `--exclude-tools`. |

`--exclude-tools` names each tool of a bare run that the step does not turn on, of `read_file`,
`edit`, `notebook_edit`, `run_shell_command`, `get_goal` and `update_goal`, then the deny rules. An
excluded tool is not offered to the model, and the CLI refuses a call of it. The CLI asks no one:
it runs `read_file`, `edit` with its allow rule, and a command of the shell that an allow rule
matches, and refuses any other command. The CLI decides if a command matches, and it refuses a
command that it reads as a write of a file unless the step also turns on `edit`. The CLI splits a
rule at each comma, so a shell pattern with a comma fails the attempt before the CLI starts, with
the reason `command`.

Some text of the prompt and of the working directory reaches the model with no tool:

- The CLI gives the model the names of the folders under its working directory.
- `@<path>` in the prompt puts the content of that file of the working directory in the prompt.
- A prompt that starts with a command of the CLI, such as `/clear`, runs that command and does
  not reach the model. A command that a run without a terminal does not have fails the attempt.

With no built-in tool, the working directory is a new, empty folder, so the first two give nothing.

#### Tool bridge of `qwen`

An attempt gives the CLI its servers with `--mcp-config <file>`, a new file of the attempt with the
mode 0400, alone in its folder, which Dagu removes with the attempt:

```json
{"mcpServers":{"dagu":{"httpUrl":"<url>","headers":{"Authorization":"Bearer <secret>"},"trust":true,"timeout":<milliseconds>}}}
```

| Part | Effect |
| --- | --- |
| `httpUrl` | The address of the server. |
| `headers` | The secret of the server. A bare run expands no variable in the file, so the file holds the secrets of the bridge and of the MCP gateway. |
| `trust` | The CLI runs each call of a tool of the server and asks no one. |
| `timeout` | The time limit of the CLI for one call: `timeout_sec` of the step in milliseconds, or 2147483647, the longest that the CLI keeps, for a step with no `timeout_sec` or a longer one. |

The config has no server with no bridge and no `mcp_servers`. The model reaches each tool of the
bridge as `mcp__dagu__<name>`, and each tool of the MCP gateway as `mcp__dagu_gateway__<tool>`. The
CLI renames a tool whose name is longer than 63 characters, so a tool of the bridge with a name of
more than 52 characters, or a gateway tool with a name of more than 44 characters, fails the step
when it starts.

### Stream of `qwen`

**Check at start.** The CLI reports each MCP server in the event `system/init` (`mcp_servers`, with
`name` and `status`), and runs on without a server that it cannot reach. The check is that of
[Stream of `claude`](#stream-of-claude): the server `dagu` needs the status `connected`, and the
server `dagu_gateway` needs it and a request to the MCP gateway with the secret of the attempt.

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not JSON. The
text result is the field `result` of the last event `result`. For a model request that failed, the
CLI writes an assistant message with a text such as `[API Error: 401 …]`, which is never the
result. When a line is an object that does not decode, or is longer than Dagu reads, a call can be
lost: the attempt fails with `no_result`.

**Typed result.** The CLI gives the model the tool `structured_output`, whose input is the schema
of `output_schema`, and refuses an input that does not match the schema. The channel of the typed
result is the field `structured_result` of the event `result`. A run whose model gives no typed
result ends with the terminal reason `structured_output_missing`.

**tool_calls.** The list has each `tool_use` block of the stream, except the tool
`structured_output`. A call that the CLI refused is in the list.

| Call | Name |
| --- | --- |
| `mcp__dagu__<name>` | `<name>` |
| `mcp__dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `read_file` | `read` |
| `edit` | `edit`, also for a step that names `write` |
| `run_shell_command` | `shell` |
| Any other name | The name that the CLI gave |

**Token counts.** The step records the `usage` of each assistant message that reports tokens, one
model request each. Its input tokens are `input_tokens`, which counts `cache_read_input_tokens`,
and its output tokens `output_tokens`. The notice of a failed model request reports none.

**Detection with qwen.** The CLI reports no failure kind, so a failed attempt has the kind `error`
unless the relay of the attempt gives another ([Failure kinds](#failure-kinds)).

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, a result with `subtype: "success"` and `is_error: false`, and Dagu read every line. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `max_tool_iterations` | The CLI exited with the code 53 and wrote no result: it reached `--max-session-turns`. |
| `exit` | The CLI exited with a code other than 0 and 53 and wrote no result, such as at a failed start. Or it reported success and exited with a code other than 0. |
| `no_result` | The CLI exited with the code 0 and wrote no result, or the result has the terminal reason `structured_output_missing`, or Dagu could not read a line. |
| The terminal reason of the result, such as `api_error`, or else its subtype | The result is an error. |
| `invalid_json`, `schema_mismatch` | See [Typed result](#typed-result). |
| `command` | A shell pattern with a comma (see [Command of `qwen`](#command-of-qwen)), or a schema file that Dagu could not write. |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Stream of `qwen`](#stream-of-qwen). |
| `mcp_config`, `stdout` | Dagu could not write the MCP config or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `cline`

`cline` has every capability of [Capabilities](#capabilities) but a schema input. It has the
built-in tools `read`, `write`, `edit` and `search`. `write` and `edit` are one tool of the CLI, so
either one turns on both.

The skills of the step reach the agent as files: see [Skills of `cline`](#skills-of-cline).

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI,
which has no limit of turns for one prompt. Every request counts, a retry of a turn and a
compaction of the history included. The relay passes N requests and refuses each later one with
the reason `max_tool_iterations` of [Spec 094](094-ai-gateway.md#failure-reasons), so no provider
gets it. The CLI then fails, and the attempt fails with the kind `error` and that reason.

This version does not give:

- the built-in tool `shell`: the shell tool of cline runs every command, and no pattern of `allow` or
  `deny` limits it.
- a call of an MCP tool longer than one hour: the CLI takes no longer time limit.
- a switch for what [`cline` always does](#what-cline-always-does): the CLI has none.

The settings of the attempt that decide the model route, the tools and the MCP servers are files
of the private folder of the attempt, which hold no setting of the user. No secret and no system
text is in the arguments of the CLI.

### Command of `cline`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. The CLI trims the whitespace around it. |
| `system` | A rule of the home folder of the attempt, which the CLI adds after its own instructions. See below. |
| `connection` | No flag. The adapter of `cline` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. |
| `effort` | `--thinking`. |
| `dags` | The tool bridge, as the server `dagu` of the MCP settings. See [Tool bridge of `cline`](#tool-bridge-of-cline). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway` of the MCP settings ([Spec 095](095-mcp-servers.md#clis)). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `tools.builtin` | The tools that the settings of the attempt leave on. |
| `skills` | Files in the agent directory, the config folder of the CLI. See [Skills of `cline`](#skills-of-cline). |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. It also sets the time limit of the CLI for one call of an MCP tool. |

Dagu runs `cline " " --json --act --auto-approve true --config <config folder> --data-dir <data
folder>`, then `--model`, then `--thinking` for a step with `effort`, with the prompt on stdin. The
CLI reads stdin only with a prompt argument, and `" "` adds nothing to the prompt. `--act` ends the
run when the model answers with text. `--auto-approve true` runs each call of a tool that the
settings leave on without asking anyone. The CLI runs in the folder of [Working
directory](#working-directory).

| Folder | Value |
| --- | --- |
| Home folder: `HOME`, and `USERPROFILE` on Windows | The private folder of the attempt. `OneDrive`, `OneDriveConsumer` and `OneDriveCommercial` are empty, since the CLI also reads rules from the `Documents` folder of each. |
| Config folder: `--config` | The agent directory of a step with skills, and the private folder otherwise. |
| Data folder: `--data-dir` | The folder `data` of the private folder, which holds the provider of the adapter ([Spec 093](093-model-connections.md#clis)). |

So no setting, sign-in, rule, skill, hook or MCP server of the user loads. These files of the
data folder hold the settings of the attempt. The CLI rewrites them as it runs, so they are not
read-only; they are in folders of mode 0700, which only the user of the CLI can open.

| File | Content |
| --- | --- |
| `settings/global-settings.json` | `disabledTools`: each tool of cline 3.0.76 that the step does not turn on. `tools.web_search.enabled` is `false`, which turns off the web search of the provider that the CLI gives a model it knows. |
| `settings/cline_mcp_settings.json` | The server of the [tool bridge](#tool-bridge-of-cline) and the server of the MCP gateway, or no server. |

| Neutral entry | CLI value |
| --- | --- |
| `read` | `read_files` |
| `write`, `edit` | `editor`, and `apply_patch`, which the CLI gives some models in its place |
| `search` | `search_codebase` |
| A mounted skill | `skills` |

Every other tool of the CLI stays off: `run_commands`, `fetch_web_content`, `ask_question`,
`submit_and_exit`, `spawn_agent`, `ux_verifier` and the tools whose names start with `team_`. The
CLI refuses a call of a tool that is off before it runs it, and the call fails.

The system text is the file `Documents/Cline/Rules/system.md` of the home folder, mode 0600: a
frontmatter with `name: system`, then the text. The CLI adds it to its own instructions as the
rule `system` of the section `# Rules`, without the whitespace around it. A text that starts with a
frontmatter of its own passes as written. A step with no system text, or with only whitespace,
has no rule.

#### Tool bridge of `cline`

An attempt with a tool bridge gives the CLI the server `dagu` in its MCP settings:

```json
{"mcpServers":{"dagu":{"type":"streamableHttp","url":"<url>","headers":{"Authorization":"Bearer <secret>"},"timeout":<seconds>}}}
```

| Part | Effect |
| --- | --- |
| `headers` | The secret of the bridge, as written: the CLI expands no variable in a header. |
| `timeout` | The time limit of the CLI for one request to the server: `timeout_sec` of the step, rounded up to a second, and at most 3600, the longest that the CLI takes. A step with no `timeout_sec` gets 3600. |

The MCP gateway is the server `dagu_gateway` of the same form. The CLI runs each call of a tool of
the servers and asks no one. The model reaches each tool as `<server>__<tool>`, such as
`dagu__lookup`. The CLI cuts a name of more than 64 characters, so a tool of the bridge with a name
of more than 58 characters, or a tool of the gateway with a name of more than 50, fails the step
when it starts.

**Check at start.** The CLI connects to its MCP servers before its first model request. When it
cannot connect to one, it runs on without its tools and writes nothing of it. So when the bridge
got no request with the secret of the attempt before the CLI ended, the attempt fails with the
kind `error` and the reason `bridge_unavailable`, also when the CLI completed the run. The same
holds for the MCP gateway, with the reason `gateway_unavailable`. A failure of the kind
`auth_required` or `rate_limited` keeps its kind.

#### Skills of `cline`

Dagu mounts the whole folder of each skill, as the step reads it when the attempt starts ([Spec
090](090-agent-tools.md#skill-list)), in `<agent directory>/skills/<name>/`, with the original bytes
of every file. Each directory has the mode 0700 and each file the mode 0400. The agent directory is
the config folder of the CLI, and the tool `skills` is on. The model sees the name of each skill in
the description of that tool, which gives it the text of `SKILL.md`. The agent reads the other
files of a skill only with the tool `read`. Dagu deletes the directory at the end of the attempt.

#### What `cline` always does

cline 3.0.76 has no setting that turns these off:

- It loads `AGENTS.md`, the rules of `.cline/rules` and `.clinerules`, the skills of
  `.cline/skills`, `.clinerules/skills`, `.claude/skills` and `.agents/skills`, the agents of
  `.cline/agents`, and the workflows of `.cline/workflows` and `.clinerules/workflows` of its
  working directory. It runs the hooks of `.cline/hooks` and `.clinerules/hooks` there, and the
  plugins of `.cline/plugins`, modules of JavaScript or TypeScript, in its own process. A step with
  no built-in tool runs the CLI in an empty folder, which holds none of them.
- It writes a checkpoint of its working directory, untracked files included, as a ref
  `refs/cline/checkpoints/<id>` into the git repository that holds the folder.
- It asks `data.cline.bot` for its feature flags.
- In the prompt, `@<path>` adds the content of the file at the path, whatever the tools of the step,
  and a prompt that starts with `/team` asks for a team of agents, whose tools are off.

### Stream of `cline`

**Extraction.** The CLI writes one JSON object per line and ends the run with the line
`run_result`. Dagu ignores a line that is not a JSON object. The text result is the field `text`
of `run_result` with the finish reason `completed`.

**tool_calls.** Each event `content_start` of a tool is a call, once for each call ID, in the order
of the stream. A call that the CLI refused is in the list.

| Name of the CLI | Name |
| --- | --- |
| `dagu__<name>` | `<name>` |
| `dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `read_files` | `read` |
| `editor`, `apply_patch` | `edit` |
| `search_codebase` | `search` |
| Any other | The name of the CLI, such as `run_commands` |

**Token counts.** Each event `usage` is one model request. The step records its `inputTokens`,
which count the cache tokens, its `cacheReadTokens` and `cacheWriteTokens`, and its `outputTokens`
with its `reasoningTokenCount` added.

**Detection with cline.** The CLI exits with the code 0 also for a run that it aborted, so the
finish reason of `run_result` decides. The CLI tells no rate limit apart, so a failure has the kind
`error` unless it is one of authentication or the relay of the attempt gives another kind
([Failure kinds](#failure-kinds)).

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, and `run_result` with the finish reason `completed` and a text. |
| `auth_required` | `run_result` with the finish reason `error` after an error event of the class `auth`, which the CLI gives the status 401 and 403. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `turn_failed` | `run_result` with the finish reason `error`, after another error. |
| `aborted` | `run_result` with a finish reason other than `completed` and `error`, such as `aborted` at the limit of consecutive mistakes of the CLI. |
| `exit` | No `run_result` and an exit code other than 0, or the finish reason `completed` with such a code. A failed start writes no `run_result`. |
| `no_result` | No `run_result` and the exit code 0, or the finish reason `completed` with no text. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `cline`](#the-provider-cline). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `cline`](#tool-bridge-of-cline). |
| `stdout` | Dagu could not write the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |

## The provider `copilot`

`copilot`, the GitHub Copilot CLI, has every capability of [Capabilities](#capabilities) but a
schema input, and the built-in tools `read`, `write`, `edit` and `search`. It turns on `write` and
`edit` only together: the CLI gives some models, such as the `gpt-5` models, one tool that writes
and edits files in place of its tools `create` and `edit`.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex). The model gets no tool `skill` of the CLI, so
the CLI lists no skill of its own, the user or the project.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI. A
request counts unless the CLI marks it as a compaction of the history, so a retry of a turn by the
CLI and a request of a kind that Dagu does not know count too. The relay passes N requests that
count, and refuses each later one with the reason `max_tool_iterations` of [Spec
094](094-ai-gateway.md#failure-reasons), so no provider gets it. The CLI then fails, and the attempt
fails with the kind `error` and that reason.

This version does not give:

- the built-in tool `shell`: the CLI runs each command that it holds to be read-only without any
  rule, and a pattern of `deny` does not stop a chained command that a pattern of `allow` matches,
  so the patterns of a step cannot limit it.

### Command of `copilot`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. |
| `system` | `--agent=dagu`: the instructions of the custom agent `dagu`, the text after the front matter of a new file `agents/dagu.agent.md` in the config folder of the attempt. The CLI adds the text, as written, to its system message after its own instructions. An agent of the project with the same name does not replace it. |
| `connection` | No flag. The adapter of `copilot` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. |
| `effort` | `--reasoning-effort`. |
| `tools.builtin` | `--available-tools`: `read` is the tool `view` of copilot, `write` its tool `create`, `edit` its tool `edit`, and `search` its tools `grep` and `glob`. `write` and `edit` also give `apply_patch`, the tool of the models that get no `create` and `edit`, and `--allow-tool=write`, so the CLI writes files and asks no one. |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `copilot`](#tool-bridge-of-copilot). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway`. See [Tool bridge of `copilot`](#tool-bridge-of-copilot). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The instructions of the agent `dagu` list the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `copilot --output-format json --no-custom-instructions`, then `--model` and
`--reasoning-effort`, then `--usage-output-file <file>`, then `--available-tools=<names>` and
`--allow-tool=write`, then
`--disable-builtin-mcps` and the arguments of the [tool bridge](#tool-bridge-of-copilot), then
`--agent=dagu` for a step with a system text or skills. The CLI runs in the folder of [Working
directory](#working-directory), with the prompt as its stdin.

| Arguments | Effect |
| --- | --- |
| `--output-format json` | The CLI writes one JSON event per line. With no prompt in its arguments, it reads the prompt from stdin, and asks no one: it refuses each call of a tool that no rule allows. |
| `--no-custom-instructions` | No instruction file of the user or the project, such as `AGENTS.md` or `.github/copilot-instructions.md`, reaches the model. |
| `--usage-output-file <file>` | When it exits, the CLI writes the token counts of the attempt to a new file of the config folder of the attempt. |
| `--available-tools=<names>` | The model gets only these tools: the built-in tools of the step, then `dagu-<name>` and `dagu_gateway-<tool>` for the tools of the loopback servers of the attempt. An empty list gives none. So the model gets no shell, no `sql`, and no tool `skill` or `task`, in which the CLI would list the skills, commands and agents of the project. |
| `--disable-builtin-mcps` | No MCP server that the CLI brings loads. The argument does not cover `computer-use`, which is off in the new `COPILOT_HOME` of the attempt. |

The config folder of the attempt is the `COPILOT_HOME` of the CLI ([Spec
093](093-model-connections.md#clis)), where it keeps its own state. So no configuration, sign-in,
MCP server, instruction, agent or skill of the user loads.

#### Managed settings of `copilot`

copilot ranks the managed settings of the host above every other setting, and no argument removes
them. They can change the model, the tools, the MCP servers or the hooks of the CLI. While the
host has them, a step of `copilot` fails before its CLI starts, and the error names the file or the
registry key. Dagu looks for these, as copilot finds them:

| OS | Files and registry keys |
| --- | --- |
| Linux and other Unix systems | `/etc/github-copilot/managed-settings.json` |
| macOS | `/Library/Application Support/GitHubCopilot/managed-settings.json`, and the managed preferences of the domain `com.github.copilot` in `/Library/Managed Preferences` |
| Windows | `GitHubCopilot\managed-settings.json` in Program Files, and the registry key `HKLM\SOFTWARE\Policies\GitHubCopilot` |

A file whose presence Dagu cannot read counts as present.

#### Tool bridge of `copilot`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers, `dagu` for the bridge and
`dagu_gateway` for the MCP gateway, in a file, `--additional-mcp-config @<file>`: a new file of the
attempt, which the CLI can read and cannot change. Dagu removes it with the attempt.

```json
{"mcpServers":{"dagu":{"type":"http","url":"<url>","headers":{"Authorization":"Bearer <secret>"},"timeout":<milliseconds>}}}
```

| Part | Effect |
| --- | --- |
| `url` | The address of the server. |
| `headers` | The secret of the attempt for the server. Only the user of the CLI can read the file, and no argument or variable holds the secret. |
| `timeout` | The time limit of the CLI for the list of the tools of the server and for one call: `timeout_sec` of the step, in milliseconds, or 2147483647, about 24.8 days, for a step with no `timeout_sec` or a longer one. The CLI takes a limit as long as a year as none and ends a call after 3 minutes. |

`--allow-tool=<server>` for each server lets the CLI run each call of a tool of the server and ask
no one. `COPILOT_MCP_TOOL_CACHE=false` keeps the CLI from storing the tools of a server in its cache,
which the attempts share. copilot names a tool `<server>-<tool>` and takes at most 64 characters for
that name, so a tool of the bridge or of the MCP gateway with a longer name fails the step when it
starts.

**Check at start.** The CLI connects to its MCP servers before its first model request, and reports
the status of each in the event `session.mcp_servers_loaded`. It runs on without a server that it
cannot reach. When that event does not report the bridge as `connected`, Dagu stops the CLI, and
the attempt fails with the kind `error` and the reason `bridge_unavailable`, also when the CLI
answered. The same holds for the MCP gateway, with the reason `gateway_unavailable`. A failed
attempt that wrote no such event keeps its own reason. A failure of the kind `auth_required` or
`rate_limited` of the gateway of Spec 094 keeps its kind.

### Stream of `copilot`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not JSON. The
text result is the field `content` of the last event `assistant.message`, which MUST be a string.
When it is not, or a line after it is an object that does not decode or is longer than Dagu reads,
the final answer is lost: the attempt fails with `no_result`, and no earlier message stands in for
it.

**tool_calls.** Each event `tool.execution_start` is a call, in the order of the stream. A call that
the CLI refused, such as one of a tool that the step does not name, is in the list.

| Call | Name |
| --- | --- |
| A tool of the server `dagu` | Its tool name |
| A tool of the server `dagu_gateway` | The name that the MCP gateway gives the tool |
| `view` | `read` |
| `create` | `write` |
| `edit`, `apply_patch` | `edit` |
| `grep`, `rg`, `glob` | `search` |
| `bash`, `powershell` | `shell` |
| Any other name | The name that copilot gave |

**Token counts.** The stream gives only the output tokens of each message, so the step records the
counts of the file of `--usage-output-file`, summed over the models of `modelMetrics`. The count of
calls is `requests.count`. The input tokens are `usage.inputTokens`, which count `cacheReadTokens`
and `cacheWriteTokens`, and the output tokens `usage.outputTokens`. A CLI that writes no file
reports no counts.

**Detection with copilot.** The CLI sends a failed model request again a few times. It then writes
the event `session.error`, whose `errorType` tells the failure, and exits with 1.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, the event `result`, and an assistant message. |
| `auth_required` | An exit code other than 0 after a `session.error` of the type `authentication`. |
| `rate_limited` | An exit code other than 0 after a `session.error` of the type `rate_limit`. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `session_error` | An exit code other than 0 after a `session.error` of another type, such as `query`. |
| `exit` | The CLI exited with a code other than 0 and wrote no `session.error`. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and wrote no event `result` or no assistant message, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `copilot`](#the-provider-copilot). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `copilot`](#tool-bridge-of-copilot). |
| `command`, `mcp_config`, `stdout` | Dagu could not write the file of the agent `dagu`, the MCP config, or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `deepseek`

`deepseek` runs `dsh`, the DeepSeek Harness, in its profile `headless`. It has every capability of
[Capabilities](#capabilities) but the system channel and a schema input, and the built-in tools
`read`, `write`, `edit` and `search`.

Dagu mounts the whole folder of each skill of the step, as for `claude`, in
`<agent directory>/skills/<name>/`, the only folder where the CLI looks for skills. dsh lists each
skill with its description to the model, and its tool `skill` gives the text of `SKILL.md`. The
model reads the other files of a skill with the tool `read`, when the step has it.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI,
as for [`pi`](#the-provider-pi). dsh does not mark a compaction of the history, so every request
counts. The attempt fails with the kind `error` and the reason `max_tool_iterations` after N
requests.

This version does not give `deepseek`:

- `system`: dsh reads its system text as a template in which `{{name}}` has no escape, so it cannot
  take the text of a step as written.
- the built-in tool `shell`: the shell tool of dsh runs every command, and no pattern of `allow` or
  `deny` limits it.
- `mcp_servers` in `harness.run`: dsh calls a tool without asking only with `--approval-policy
  never`, an option of its profile, and `harness.run` puts the arguments of the MCP gateway before
  the profile.
- `effort: max` on the protocol `gemini-generate-content`: dsh has no level above `xhigh` for the
  Gemini API, so the run of such a step fails admission with `effort_unsupported` ([Spec
  093](093-model-connections.md#errors)).

### Command of `deepseek`

| Key | CLI value |
| --- | --- |
| `prompt` | stdin, after the arguments `-- -`. |
| `connection` | No flag. The adapter of `deepseek` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `agent-default-model` of the patch layer of the adapter. |
| `effort` | `reasoningEffort` of `agent-default-model`. |
| `tools.builtin` | The patch layer of the attempt: `read`, `write` and `edit` are the tools of dsh of the same name, and `search` is its tools `glob` and `grep`. |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `deepseek`](#tool-bridge-of-deepseek). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway`. See [Tool bridge of `deepseek`](#tool-bridge-of-deepseek). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The folder `skills` of the agent directory, and the tool `skill` of dsh. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `dsh --profile headless`, then `--patch <file>` with the MCP servers of an attempt with a
tool bridge or an MCP gateway, then `--patch <file>` with the settings of the attempt, then
`--approval-policy never --json -- -`. The launcher of dsh reads `--patch` only before the first
option of the profile. The CLI runs in the folder of [Working directory](#working-directory), with
the prompt on stdin.

| Arguments | Effect |
| --- | --- |
| `--profile headless` | The CLI runs one task with no terminal. |
| `--patch <file>` | A patch layer: rows that change the entries of the profile, which dsh applies after the patch layer of `DSH_HOME`. Dagu writes it as JSON, which dsh reads as YAML with no tag. |
| `--approval-policy never` | The CLI runs each call of a tool and asks no one. |
| `--json` | The CLI writes one JSON event per line. |
| `-- -` | The CLI reads the prompt from stdin, so a prompt that starts with `-` is not an option. |

The patch layer of the attempt sets these entries of the profile:

| Entry | Setting |
| --- | --- |
| `tool-fs` | The tools `read`, `write` and `edit` that the step has, and no `read_image` or `apply_patch`. |
| `tool-fs-search` | Off unless the step has `search`. |
| `skill-filesystem` | The folder `skills` of the agent directory, and no other folder of skills, so no skill of the user, of `DSH_HOME`, or of the project loads. |
| `tool-skill` | Off for a step with no skills. |
| `agent-instructions` | Off: no instruction file, such as `AGENTS.md`, reaches the model. |
| `session-title-llm` | Off: the CLI sends no model request for the title of its session. |
| `tool-bash`, `tool-pwsh`, `tool-jobs`, `tool-web`, `tool-todo`, `tool-goal`, `tool-subagent`, `tool-subagent-fork`, `tool-subagent-control`, `tool-agent-team`, `tool-workflow`, `mcp-resources` | Off: no tool that a key of [Spec 090](090-agent-tools.md) does not name. |

dsh ignores a row whose entry it does not know, so the settings hold for the version that [Spec
093](093-model-connections.md#clis) names. The config folder of the attempt is the `DSH_HOME` of
dsh ([Spec 093](093-model-connections.md#clis)). It holds the patch layer of the adapter, and dsh
keeps its profiles and sessions there. So no configuration, sign-in, MCP server, instruction file
or skill of the user loads.

#### Tool bridge of `deepseek`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in a patch layer that only
the user of the CLI can read:

```json
[{"insert":[{"id":"mcp-dagu","name":"@deepseek-ai/dsh-mcp-client","config":{"serverName":"dagu","transport":"streamable-http","url":"<url>","headers":{"Authorization":"Bearer <secret>"},"failOnStartupError":true,"toolCallTimeoutMs":<milliseconds>}}]}]
```

| Part | Effect |
| --- | --- |
| `url`, `headers` | The address of the server, and the secret of the attempt for it. |
| `failOnStartupError` | The CLI writes a server that it cannot reach to stderr. It runs on without it either way. |
| `toolCallTimeoutMs` | The time limit of the CLI for one call: `timeout_sec` of the step, rounded up to a millisecond, or 2147483647, about 24.8 days, the longest limit that dsh keeps, for a step with no `timeout_sec` or a longer one. |

The CLI runs each call of a tool of a server and asks no one. dsh names a tool
`mcp__<server>__<tool>`, with `_` for each character other than an ASCII letter, a digit, `_` or
`-`, and ends a name that this changes with `_` and a hash of the server and the tool. It takes at
most 64 characters for that name, so a tool of the bridge or of the MCP gateway with a longer name
fails the step when it starts.

**Check at start.** dsh connects to its MCP servers when it starts. It runs on without a server
that it cannot reach, and can exit 0. When the bridge got no request with the secret of the attempt
before the CLI ended, the attempt fails with the kind `error` and the reason `bridge_unavailable`,
also when the CLI answered. The same holds for the MCP gateway, with the reason
`gateway_unavailable`. A failure of the kind `auth_required` or `rate_limited` of the gateway of
Spec 094 keeps its kind.

### Stream of `deepseek`

**Extraction.** The CLI writes one JSON event per line, and the event `final` last. Dagu ignores a
line that is not JSON. The text result is the `text` of the event `final`. When that event does not
decode, or a line after it is longer than Dagu reads or an object that does not decode, the answer
is lost: the attempt fails with `no_result`.

**tool_calls.** Each event `tool_call` is a call, in the order of the stream. A call that dsh
refused, such as one of a tool that the attempt does not have, is in the list. A call of a tool of
the bridge or of the MCP gateway stands for the first call that the server admitted, and that no
earlier event stood for, whose tool dsh names as the event does. It takes the name of that call. A
call that a server admitted and the stream does not list comes last.

| Call | Name |
| --- | --- |
| `mcp__dagu__<name>` | The tool name of the admitted call, or `<name>` for a call that reached no server |
| `mcp__dagu_gateway__<tool>` | The name that the MCP gateway gives the tool of the admitted call, or `<tool>` for a call that reached no server |
| `read`, `write`, `edit` | `read`, `write`, `edit` |
| `glob`, `grep` | `search` |
| Any other name | The name that dsh gave |

**Token counts.** The step records the `usage` of each event `status` of the phase `step_end`, one
model request each. Its input tokens are `inputTokens`, `cacheReadTokens` and `cacheWriteTokens`,
and its output tokens `outputTokens`, reasoning included.

**Detection with deepseek.** The event `final` ends the turn of the CLI with a `reason`. dsh exits
with 0 only for a completed turn, but also when a signal stops it, with no event `final`.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, and the event `final` has the reason `completed`. |
| `auth_required` | The reason of the event `final` has the error code `AUTH`. |
| `rate_limited` | The reason of the event `final` has the error code `RATE_LIMIT`. dsh does not send a failed model request again. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `turn_failed` | The event `final` has another reason, such as an error with another code. |
| `exit` | The CLI exited with a code other than 0, and wrote no event `final` or one with the reason `completed`. A failed start writes no event `final`. |
| `no_result` | The CLI exited with the code 0 and wrote no event `final`, or one that ended no turn, or Dagu lost the answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `deepseek`](#the-provider-deepseek). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `deepseek`](#tool-bridge-of-deepseek). |
| `command`, `mcp_config`, `stdout` | Dagu could not write a patch layer or the result. |
| `skills_mount` | Dagu could not mount a skill. See [Skills](#skills). |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

The reason of an attempt of the kind `auth_required` or `rate_limited` is the name of the kind.

## The provider `opencode`

`opencode` has every capability of [Capabilities](#capabilities) but a schema input, and the
built-in tools `read`, `write`, `edit`, `search` and `shell`. `write` and `edit` turn on only
together, since one permission of opencode turns on both.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex). The agent may use no skill of opencode itself.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI.
A request does not count when the CLI wrote the conversation in an earlier message of it, and its
last message is a message of the user whose last text starts with a prompt with which opencode
asks the model to summarize the conversation, a compaction of the history. The first request,
which holds the prompt of the step as its only message, counts whatever the prompt says. Every
other request counts, one that Dagu cannot read included. The CLI makes no
request for a title, since the session has one. The relay passes N requests that count, and
refuses each later one with the reason `max_tool_iterations` of [Spec
094](094-ai-gateway.md#failure-reasons), so no provider gets it. The CLI then fails, and the
attempt fails with the kind `error` and that reason. The CLI keeps no limit that Dagu sets: its
own limit of steps ends a run with the exit code 0 and no sign in its stream.

### Command of `opencode`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. |
| `system` | The setting `instructions` of the config of the attempt: a new file of the attempt that holds the text, which the CLI can read and cannot change. opencode adds the text after its own system prompt. |
| `connection` | No flag. The adapter of `opencode` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model dagu/<model>`. |
| `effort` | `#<effort>` after the model of `--model`. |
| `tools.builtin` | Permissions of the agent of the attempt: `read` is the permission `read`, `write` and `edit` the permission `edit`, `search` the permissions `grep` and `glob`, and `shell` the permission `shell`, with each pattern of `allow` and `deny` as a command. |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `opencode`](#tool-bridge-of-opencode). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu-gateway`. See [Tool bridge of `opencode`](#tool-bridge-of-opencode). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The system file lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `opencode run --format json --agent dagu`, then the options of the adapter: `--model`,
`--standalone` and `--title dagu`. The CLI runs in the folder of [Working
directory](#working-directory), with the prompt as its stdin. `OPENCODE_CONFIG` names the config of
the attempt, a new file of the attempt that the CLI can read and cannot change. The config of the
adapter ranks above it.

| Arguments and settings | Effect |
| --- | --- |
| `--format json` | The CLI writes one JSON event per line. |
| `--standalone` | The CLI runs the prompt in its own process, never in a background service of the user, which has its own configuration and sign-in. |
| `--title dagu` | The session has a title, so the CLI makes no model request for one. |
| `--agent dagu`, `agents.dagu.permissions` | The model gets only the tools that the agent `dagu` of the config may use. Its first permission denies every action, and later ones allow each tool of the loopback servers, then the built-in tools of the step, with the `deny` patterns of `shell` after its `allow` patterns. The last permission that matches decides, and the CLI offers the model no tool that it denies for every use. |
| `snapshots: false` | The CLI keeps no copy of the working directory. |

The tools `read`, `write`, `edit` and `search` reach only the files of the project of the working
directory: that folder, or the git repository that holds it. A path outside it needs the
permission `external_directory`, which the agent does not have. The tool `shell` runs each
command that the patterns allow, whatever path it names: opencode checks each command of a line
against the patterns, and refuses a line that it cannot parse.

The adapter of `opencode` gives the CLI new homes in the config folder of the attempt, and keeps
out the config of the project and everything of Claude Code ([Spec
093](093-model-connections.md#clis)). So no configuration, sign-in, agent, plugin, MCP server or
skill of the user or of the repository reaches the model, and no instruction file loads when the
CLI starts. When the tool `read` reads a file, the CLI adds to its result each `AGENTS.md` of the
folders from the folder of that file up to the working directory, the working directory not
included.

#### Tool bridge of `opencode`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in the config of the
attempt:

```json
{"mcp":{"servers":{"dagu":{"type":"remote","url":"<url>","headers":{"Authorization":"Bearer {env:TOOL_BRIDGE_AUTH}"},"oauth":false,"codemode":false,"protocol":"legacy","timeout":{"execution":<milliseconds>}}}}}
```

| Part | Effect |
| --- | --- |
| `url` | The address of the server. |
| `headers` | The CLI reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu-gateway`. The file holds no secret. |
| `oauth` | `false`: the CLI authenticates with the header only. |
| `codemode` | `false`: the model gets each tool of the server as a tool of its own. |
| `protocol` | `legacy`: the CLI starts the session with the handshake `initialize` of MCP. |
| `timeout.execution` | The time limit of the CLI for one call: `timeout_sec` of the step, rounded up to a millisecond, or 2147483647 for a step with no `timeout_sec`, and at most that, the longest limit that the CLI keeps. |

The CLI runs each call of a tool of a server that the agent may use and asks no one. opencode names
a tool `<server>_<tool>`, with `_` for each character other than an ASCII letter, a digit, `_` or
`-`. The tool names of the bridge and of the MCP gateway hold no other character, and the gateway
is the server `dagu-gateway`, so no tool of the gateway takes the name of a tool of the bridge.
opencode passes a name of any length to the model, so no tool is too long.

**Check at start.** opencode connects to its MCP servers before its first model request. It runs on
without a server that it cannot reach, and writes no event about it. When the bridge got no request
with the secret of the attempt before the CLI ended, the attempt fails with the kind `error` and the
reason `bridge_unavailable`, also when the CLI answered. The same holds for the MCP gateway, with
the reason `gateway_unavailable`. A failure of the kind `auth_required` or `rate_limited` of the
gateway of Spec 094 keeps its kind.

#### Configuration of the host

opencode loads a configuration of the system after the configs of the attempt, so it ranks above
them, and no argument removes it. Such a file can point the provider `dagu` elsewhere, add an MCP
server, a plugin or a skill, or let the agent `dagu` use any tool. While the host has one, a step
of `opencode` fails before its CLI starts, and the error names the file. Dagu looks for these, as
opencode finds them:

| OS | Files and folders |
| --- | --- |
| Linux | `/etc/opencode` |
| macOS | `/Library/Application Support/opencode`, and the managed preferences of the domain `ai.opencode.managed` in `/Library/Managed Preferences` |
| Windows | `ProgramData\opencode` on the drive of Windows, and the registry value `HKLM\SOFTWARE\Policies\opencode\Config`, a managed config that ranks above every other config |

A file whose presence Dagu cannot read counts as present.

### Stream of `opencode`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not a JSON
object. Each step of the agent, one model request, is an assistant message of its own. The text
result is the field `text` of each event `text` of the last assistant message, in order, joined
with nothing between them. That field MUST be a string. When a line of the last assistant message
does not decode, or is longer than Dagu reads, the final answer is lost: the attempt fails with
`no_result`, and no earlier message stands in for it.

**tool_calls.** Each event `tool_use` is a call, in the order of the stream. The CLI writes it when
the call ends, a refused or failed one included.

| Call | Name |
| --- | --- |
| `dagu_<name>` | `<name>`, the tool name of the bridge |
| `dagu-gateway_<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `grep`, `glob` | `search` |
| Any other name, such as `read`, `write`, `edit` or `shell` | The name that opencode gave |

**Token counts.** The step records the `tokens` of each event `step_finish`, one model request
each. Its input tokens are `input`, `cache.read` and `cache.write`, and its output tokens
`output` and `reasoning`. A request that compacts the history reports no tokens.

**Detection with opencode.** opencode exits with 1 after an event `error`, which ends the run, and
with 0 otherwise, also when its agent ran out of steps.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, and the last assistant message has a text. |
| `auth_required` | An exit code other than 0 after the event `error` of the type `provider.auth`. |
| `rate_limited` | An exit code other than 0 after the event `error` of the type `provider.rate-limit`. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `exit` | The CLI exited with a code other than 0 for another error, or wrote no event `error`. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and the last assistant message has no text, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `opencode`](#the-provider-opencode). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `opencode`](#tool-bridge-of-opencode). |
| `command`, `stdout` | Dagu could not write the config of the attempt or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `droid`

`droid` has every capability of [Capabilities](#capabilities) but a schema input, and the built-in
tools `read`, `write`, `edit` and `search`.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex). droid loads no skill itself: the home of the
attempt holds none, folder trust keeps out those of the project, and `--disable-builtin-skills`
those of Factory.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI.
droid marks no compaction of the history and no retry, so every request counts: a request that
droid sends again after a failed one, and the turn in which the model loads the tools of the
loopback servers ([Tool bridge of `droid`](#tool-bridge-of-droid)), included. The relay passes N
requests, and refuses each later one with the reason `max_tool_iterations` of [Spec
094](094-ai-gateway.md#failure-reasons), so no provider gets it. The attempt then fails with the
kind `error` and that reason.

This version does not give:

- the built-in tool `shell`: the shell tool of droid runs each command that no rule of its settings
  denies, and its rules cannot hold a pattern of `allow` or `deny` as Spec 090 defines it.
- the `effort` level `max`: droid sends a request of `anthropic-messages` at that level with no
  thinking.

### Command of `droid`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. |
| `system` | `--append-system-prompt-file <file>`: a new file of the attempt that holds the text, which the CLI can read and cannot change. droid adds the text after its own system prompt. |
| `connection` | No flag. The adapter of `droid` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model custom:<model>`, the custom model of the adapter. |
| `effort` | `--reasoning-effort`, and the level of the custom model. With `anthropic-messages`, droid gives `xhigh` the thinking of `high`. |
| `tools.builtin` | `--only-tools`: `read` is the tool `Read` of droid, `write` is `Create`, `edit` is `Edit`, and `search` is `Grep`, `Glob` and `LS`. |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `droid`](#tool-bridge-of-droid). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu_gateway`. See [Tool bridge of `droid`](#tool-bridge-of-droid). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The system file lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `droid exec --output-format stream-json --disable-builtin-skills --auto high`, then the
options of the adapter, then `--only-tools <ids>`, then `--append-system-prompt-file`. The CLI runs
in the folder of [Working directory](#working-directory), with the prompt as its stdin.

| Arguments | Effect |
| --- | --- |
| `--output-format stream-json` | The CLI writes one JSON event per line. |
| `--disable-builtin-skills` | No skill of Factory reaches the model. |
| `--auto high` | The CLI runs each call of a tool that it offers and asks no one. Without it, droid refuses each call of a tool of an MCP server. |
| `--require-folder-trust`, `--no-telemetry`, `--no-cloud-sync` | The options of the adapter: no settings, hook, MCP server, skill, droid or instruction file such as `AGENTS.md` of the working directory or of a folder above it loads, and the CLI sends Factory no telemetry and no session. |
| `--only-tools <ids>` | The model gets only these tools: `ToolSearch`, the built-in tools of the step, and the tools of `MCP:dagu` and `MCP:dagu_gateway` for each loopback server of the attempt with a tool. droid refuses each call of another tool. It drops `ToolSearch` when no server is in the list. |

The config folder of the attempt is the home of droid ([Spec 093](093-model-connections.md#clis)).
Its folder `.factory` holds the settings of the adapter and `mcp.json`, and droid keeps its own
state there. So no configuration, sign-in, MCP server or skill of the user loads, and a settings
file of the system fails the step ([Settings of the host](#settings-of-the-host)).

droid asks the API of Factory for its feature flags at start, with no credential. The adapter
points the variable `FACTORY_API_BASE_URL` at `http://127.0.0.1:0`, an address that no connection
reaches, so the request never leaves the host. droid does not document this variable: a version
that ignores it sends this one request to Factory, and runs on without an answer.

#### Tool bridge of `droid`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in the `mcp.json` of the
folder `.factory` of its home:

```json
{"mcpServers":{"dagu":{"type":"http","url":"<url>","headers":{"Authorization":"Bearer ${TOOL_BRIDGE_AUTH}"},"oauth":false,"timeout":<milliseconds>}}}
```

| Part | Effect |
| --- | --- |
| `type`, `url` | The server speaks MCP over HTTP at this address. |
| `headers` | The CLI reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu_gateway`. The file holds no secret. |
| `oauth` | `false`: the CLI looks for no OAuth server of the server. |
| `timeout` | The time limit of the CLI for one call: `timeout_sec` of the step, in milliseconds, or 2147483647, about 24.8 days and the longest that droid takes, for a step with no `timeout_sec` or a longer one. |

The CLI runs each call of a tool of a server and asks no one. droid names a tool
`<server>__<tool>`, with `_` for each character other than an ASCII letter, a digit, `_` or `-`. It
takes at most 64 characters for that name, so a tool of the bridge or of the MCP gateway with a
longer name fails the step when it starts. droid cuts a longer name and ends it with a hash.

**Deferred tools.** The model gets the tools of the servers by name only. Its first request has
the tool `ToolSearch` and a list of the names of the tools of the servers, under `Deferred tools`,
in a note of the CLI before the prompt. The model calls `ToolSearch` with the query
`select:<name>[,<name>...]` to load tools of the list, and each later request has them as tools.

**Check at start.** droid connects to each server of its `mcp.json` before its first model request.
It ends with no event when a server in `--only-tools` lists no tool, as when the CLI cannot reach
it. When the bridge got no request with the secret of the attempt before the CLI ended, the attempt
fails with the kind `error` and the reason `bridge_unavailable`, also when the CLI answered. The
same holds for the MCP gateway, with the reason `gateway_unavailable`. A failure of the kind
`auth_required` or `rate_limited` of the gateway of Spec 094 keeps its kind.

#### Settings of the host

droid reads a settings file of the system, the settings of an organization for each user of the
host, and ranks it above the settings of the attempt. No argument removes it. Such a file can point
the model elsewhere, add a hook that runs a command, or change the permissions of the tools. While
the host has one, a step of `droid` fails before its CLI starts, and the error names the file. Dagu
looks for it where droid does:

| OS | File |
| --- | --- |
| Linux | `/etc/factory/settings.json` |
| macOS | `/Library/Application Support/Factory/settings.json` |
| Windows | `C:\Program Files\Factory\settings.json` |

A file whose presence Dagu cannot read counts as present.

### Stream of `droid`

**Extraction.** The CLI writes one JSON event per line, and the event `completion` last. Dagu passes
over a line that is not JSON, an event in which a field that Dagu reads has another type, and a
line longer than Dagu reads. The text result is the field `finalText` of the event `completion`. When
that event is lost, the attempt fails with `no_result`, and no event `message` stands in for it.

**tool_calls.** Each event `tool_call` is a call, named by its `toolId`, in the order of the stream.
A call that droid refuses is in the list. A call of `ToolSearch`, through which the model loads the
tools of the servers, is not.

| Call | Name |
| --- | --- |
| `dagu__<name>` | `<name>`, the tool name |
| `dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `Read`, `Create`, `Edit` | `read`, `write`, `edit` |
| `Grep`, `Glob`, `LS` | `search` |
| `ToolSearch` | None |
| Any other name | The name that droid gave |

droid keeps the name of each tool of the bridge and of the MCP gateway, since such a name has no
character that droid replaces and is not longer than droid takes.

**Token counts.** The step records the `usage` of the event `completion`, or of the event `error`
of the source `cli`: the counts of the whole attempt. Its input tokens are `input_tokens`,
`cache_read_input_tokens` and `cache_creation_input_tokens`, its output tokens `output_tokens`,
reasoning included, and its model requests the sum of `model_calls` of `by_model`, which counts no
failed request.

**Detection with droid.** droid ends with the code 1 after a failed model request, and writes the
event `error` of the source `cli` with an `error_code`. It sends a failed request again, up to 5
times for the status 429 and 10 times for a server error, unless the answer has the header
`X-Should-Retry: false`, which the relay of the attempt sets on each error answer but a refusal that
a later request can pass ([Spec 094](094-ai-gateway.md#the-relay)).

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, and an event `completion`. |
| `auth_required` | The event `error` of the source `cli` has the `error_code` `auth_error`. |
| `rate_limited` | The event `error` of the source `cli` has the `error_code` `rate_limit`. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| The `error_code`, or `error` | The event `error` of the source `cli` has another `error_code`, such as `invalid_request` or `overloaded`, or none. |
| `exit` | The CLI exited with a code other than 0 and wrote no event `error` of the source `cli`. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and wrote no event `completion`, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `droid`](#the-provider-droid). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `droid`](#tool-bridge-of-droid). |
| `mcp_config`, `stdout` | Dagu could not write `mcp.json` or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `gemini`

`gemini` has every capability of [Capabilities](#capabilities) but a schema input, and the built-in
tools `read`, `write`, `edit`, `search` and `shell`. `write` and `edit` turn on only together, since
the edit tool of the CLI also writes a new file.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex).

For `max_tool_iterations` set to N, Dagu passes N as the setting `model.maxSessionTurns`. The CLI
counts each model turn of the agent, and not a request of its own. It ends before turn N+1 with the
exit code 53 and a failed `result` event. The attempt then fails with the kind `error` and the
reason `max_tool_iterations`, and the step exit code is 53.

### Command of `gemini`

| Key | CLI value |
| --- | --- |
| `prompt` | The whole stdin of the CLI. Dagu ends stdin after the prompt, so a prompt that starts with `-` is never an option. The CLI reads at most 8 MiB of stdin, so a longer prompt fails the attempt before the CLI starts, with the reason `command`. |
| `system` | The file `.gemini/GEMINI.md` of the home of the attempt. The CLI keeps its own system prompt and adds the text after it. |
| `connection` | No flag. The adapter of `gemini` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. Each model request of the CLI, its own requests included, names this model ([Spec 093](093-model-connections.md#clis)). |
| `effort` | The thinking level of each model request of the agent ([Spec 093](093-model-connections.md#clis)). |
| `tools.builtin` | The setting `tools.core`. See the table below. |
| `dags` | The tool bridge, as the server `dagu` of the setting `mcpServers`. See [Tool bridge of `gemini`](#tool-bridge-of-gemini). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu-gateway`. See [Tool bridge of `gemini`](#tool-bridge-of-gemini). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The file `GEMINI.md` lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | The setting `model.maxSessionTurns`. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `gemini --output-format stream-json --skip-trust --model <model>`, with the prompt on
stdin. The CLI runs in the folder of [Working directory](#working-directory). The CLI reads one
settings file of the user, so its `GEMINI_CLI_HOME` is a folder of its own in the config folder of
the attempt. Its folder `.gemini` holds the settings, `GEMINI.md` and the policy file of the
attempt, and the CLI keeps its own state there. The settings are those of the adapter of `gemini`
([Spec 093](093-model-connections.md#clis)), and these:

| Setting | Effect |
| --- | --- |
| `tools.core` | The model gets only these tools: the built-in tools of the step, then `mcp_dagu_*` and `mcp_dagu-gateway_*` for the loopback servers of the attempt. The CLI runs each of them and asks no one, and refuses a call of any other tool. An empty list when there is none: the model gets no tool. |
| `mcpServers` | The loopback servers of the attempt, and no other. |
| `model.disableLoopDetection=true` | The CLI does not stop a run that it takes for a loop, which it would end as a success with no answer. |
| `skills.enabled=false` | No skill of the CLI, the home or the working directory loads. |
| `context.memoryBoundaryMarkers=[]` | No `GEMINI.md` of a folder above the working directory loads. |

| Arguments and variables | Effect |
| --- | --- |
| `--output-format stream-json` | The CLI writes one JSON event per line. |
| `--skip-trust` | The CLI trusts the working directory for this run, without which it does not run, and loads no settings of the folder `.gemini` there. |
| `GEMINI_SYSTEM_MD=false` | The CLI keeps its own system prompt. |

The CLI also reads the first `.gemini/.env` or `.env` file in its working directory or a folder
above it, and the `.env` files of its home. A variable from such a file applies only when the
environment of the CLI does not set it, so no such file changes a variable of this section or of
the adapter.

| Neutral entry | CLI value |
| --- | --- |
| `read` | `read_file` |
| `write`, `edit` | `write_file` and `replace` |
| `search` | `grep_search` and `glob` |
| `shell` | `run_shell_command`, with the rules of the policy file `.gemini/policies/dagu.toml` of the home. |

The policy file has a rule that denies the `deny` patterns, then a rule that allows the `allow`
patterns, then a rule that denies every other command of the shell, each above the next. Each
pattern is a `commandPrefix` of the CLI, without its final ` *`. The CLI decides if a command
matches: a prefix matches with any arguments after it, and the CLI checks each command of a chain
such as `a && b`. The CLI replaces a variable such as `$HOME` in its settings and not in a policy
file, so each pattern reaches the CLI as the step wrote it. gemini ranks a policy of the system
above these rules, and no argument removes it, so it can allow a tool or a command that the step
denies. While the host has the folder of these policies, `/etc/gemini-cli/policies`,
`/Library/Application Support/GeminiCli/policies` on macOS, or `C:\ProgramData\gemini-cli\policies`
on Windows, a step of `gemini` fails before its CLI starts, and the error names the folder. A
folder whose presence Dagu cannot read counts as present.

Some text of the prompt, the system text and the working directory changes what reaches the
model:

- The CLI gives the model the names of the files and folders under its working directory, and the
  file `GEMINI.md` of the working directory.
- `@<path>` in the prompt puts the content of that file of the working directory in the prompt.
- A prompt that starts with `/` and the name of a command of the CLI, such as one of the folder
  `.gemini/commands` of the working directory, runs that command first. When the command gives a
  prompt, the model gets that prompt in place of the prompt of the step. A command whose result a
  run without a terminal cannot use fails the attempt.
- A word of `GEMINI.md` of the home that starts with `@` and then a letter, `.` or `/`, outside
  backticks, is an import: the CLI puts in its place the file of that name of the folder `.gemini`
  of the home, which holds no secret, or a note that the import failed. Such a word of `system`, or
  of a skill in the section `Skills`, reaches the model as written only in backticks.

With no built-in tool, the working directory is a new, empty folder, so none of these reads a file
of the step.

#### Tool bridge of `gemini`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in the setting
`mcpServers`:

```json
{"mcpServers":{"dagu":{"httpUrl":"<url>","headers":{"Authorization":"Bearer $TOOL_BRIDGE_AUTH"},"timeout":<milliseconds>}}}
```

| Part | Effect |
| --- | --- |
| `httpUrl` | The address of the server. |
| `headers` | The CLI reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu-gateway`. The file holds no secret. |
| `timeout` | The time limit of the CLI for one call: `timeout_sec` of the step, rounded up to a millisecond, or 2147483647, the longest that the CLI keeps, for a step with no `timeout_sec` or a longer one. |

The model reaches each tool of the bridge as `mcp_dagu_<name>`, and each tool of the MCP gateway as
`mcp_dagu-gateway_<tool>`. With the server name `dagu_gateway`, a tool `gateway_<x>` of the bridge
would have the name of the tool `<x>` of the MCP gateway, and the CLI would keep only one. The CLI
cuts a name that is longer than 63 characters, so a
tool of the bridge with a name of more than 54 characters, or a tool of the MCP gateway with a name
of more than 46 characters, fails the step when it starts.

The CLI adds the input `wait_for_previous` to each tool that the model sees, and passes it in a
call when the model sets it. The tool bridge and the MCP gateway drop it from each call. A tool of
the bridge or of the MCP gateway whose input schema has `wait_for_previous` as a property or in its
`required` list fails the step when it starts, with an error that names the tool and the input.

**Check at start.** gemini connects to its MCP servers before its first model request. It runs on
without a server that it cannot reach or that refuses its secret, and writes no event about it.
When the bridge got no request with the secret of the attempt before the CLI ended, the attempt
fails with the kind `error` and the reason `bridge_unavailable`, also when the CLI answered. The
same holds for the MCP gateway, with the reason `gateway_unavailable`. A failure of the kind
`auth_required` or `rate_limited` of the gateway of Spec 094 keeps its kind.

### Stream of `gemini`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not a JSON
object. The CLI writes the answer of the model in parts, each the `content` of an event `message`
of the role `assistant`. The text result joins the parts after the last event `tool_result`. When a
line after that event is a message or a `result` that does not decode, or is longer than Dagu
reads, the final answer is lost: the attempt fails with `no_result`, and no earlier part stands in
for it.

**tool_calls.** The list has each event `tool_use` of the stream, in its order. A call that the
CLI refused is in the list.

| Call | Name |
| --- | --- |
| `mcp_dagu_<name>` | `<name>` |
| `mcp_dagu-gateway_<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `read_file` | `read` |
| `write_file` | `write` |
| `replace` | `edit` |
| `grep_search`, `glob` | `search` |
| `run_shell_command` | `shell` |
| Any other name | The name that the CLI gave |

**Token counts.** The step records the `stats` of the event `result`, the sums of the model requests
of the attempt: its input tokens are `input_tokens`, of which `cached` came from the cache, and its
output tokens `output_tokens`. The CLI reports neither the thinking tokens of the model nor the
number of requests, so the step records neither.

**Detection with gemini.** The CLI tells the failure of a model request only by its exit code: the
HTTP status of the request modulo 256. It exits with 0 also when the model ended a turn with no
answer. The CLI does not send a failed model request again.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, the event `result` has the status `success`, and Dagu read the final answer. |
| `auth_required` | The event `result` has the status `error`, and the exit code is 145, for the status 401. |
| `rate_limited` | The event `result` has the status `error`, and the exit code is 173, for the status 429. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `turn_failed` | The CLI exited with the code 0, and the event `result` has the status `error` and no `error`, such as when the stream of the model ended with no finish reason. |
| `max_tool_iterations` | The `error` of the event `result` has the type `FatalTurnLimitedError`. See [The provider `gemini`](#the-provider-gemini). |
| `exit` | The CLI exited with a code other than 0 and wrote no event `result`, or the event `result` and the exit code fit no other case. A failed start writes no event. |
| `no_result` | The CLI exited with the code 0 and wrote no event `result`, or Dagu lost the final answer. |
| `command` | Dagu could not write the files of the home, or the prompt is longer than the CLI reads. See [Command of `gemini`](#command-of-gemini). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `gemini`](#tool-bridge-of-gemini). |
| `stdout` | Dagu could not write the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## The provider `kilo`

`kilo` has every capability of [Capabilities](#capabilities) but a schema input, and the built-in
tools `read`, `write`, `edit`, `search` and `shell`. One permission of the CLI governs the tools
that write and edit files, so a step turns on `write` only with `edit`, and `edit` only with
`write`.

The skills of the step reach the agent through the tools `load_skill` and `read_skill_file` of the
tool bridge, as for [`codex`](#the-provider-codex). The skill tool of kilo stays off, so kilo lists
no skill of its own.

For `max_tool_iterations` set to N, the relay of the attempt counts the model requests of the CLI.
Every request counts: kilo does not mark a compaction of the history, and it sends a failed request
again, as [Stream of `kilo`](#stream-of-kilo) states. The config of the attempt turns off the title
of the session, the only request that kilo makes for itself. The relay passes N requests, and
refuses each later one with the reason `max_tool_iterations` of [Spec
094](094-ai-gateway.md#failure-reasons), so no provider gets it. The attempt then fails with the
kind `error` and that reason. The agent setting `steps` of kilo only tells the model to stop, and
Dagu does not use it.

### Command of `kilo`

| Key | CLI value |
| --- | --- |
| `prompt` | The argument after `--`, which the CLI takes as written, so a prompt that starts with `-` is never an option. |
| `system` | The prompt of the agent `dagu` of the config file of the attempt. It replaces the prompt that kilo keeps for the provider of the model. kilo puts its persona before it, and a description of the environment, such as the working directory, the platform and the date, after it. With no text, the agent keeps the prompt of kilo. |
| `connection` | No flag. The adapter of `kilo` points the CLI at the relay of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model dagu/<model>`. |
| `effort` | `--variant <effort>`, a variant of the model that the adapter defines ([Spec 093](093-model-connections.md#clis)). |
| `tools.builtin` | The permission rules of the agent `dagu`. See [Permission rules of `kilo`](#permission-rules-of-kilo). |
| `dags` | The tool bridge, as the server `dagu`. See [Tool bridge of `kilo`](#tool-bridge-of-kilo). |
| `mcp_servers` | The MCP gateway of the step, as the server `dagu-gateway`. See [Tool bridge of `kilo`](#tool-bridge-of-kilo). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `skills` | The tools `load_skill` and `read_skill_file` of the tool bridge. The prompt of the agent lists the skills as the section `Skills` of [Spec 090](090-agent-tools.md#use-at-run-time), after the text of `system`. |
| `max_tool_iterations` | No flag. The relay of the attempt refuses a model turn over the limit. |
| `timeout_sec` | Dagu stops the step. |

Dagu runs `kilo run --pure --format json --agent dagu`, then `--model` and `--variant`, then
`-- <prompt>`. The CLI runs in the folder of [Working directory](#working-directory), with no stdin.

| Arguments | Effect |
| --- | --- |
| `--pure` | No plugin of the user or the project loads. |
| `--format json` | The CLI writes one JSON event per line. |
| `--agent dagu` | The agent `dagu` of the config file of the attempt runs the prompt. |
| No `--auto` | kilo approves no call that it would ask a person about. Such a call that the permission rules do not decide ends the attempt with the reason `error`. |

The variable `KILO_CONFIG` names the config file of the attempt, a new file that the CLI can read
and cannot change. kilo ranks it above its global config and below the config of the adapter:

```json
{"snapshot":false,"agent":{"title":{"disable":true},"dagu":{"mode":"primary","prompt":"<system>","permission":{<rules>}}},"mcp":{<servers>}}
```

| Part | Effect |
| --- | --- |
| `snapshot` | `false`: kilo keeps no copy of the working directory. |
| `agent.title` | Off: kilo asks the model for no title of the session. |
| `agent.dagu` | The agent of the attempt, with the text of `system` as its prompt and the [permission rules](#permission-rules-of-kilo). |
| `mcp` | The loopback MCP servers of the attempt. See [Tool bridge of `kilo`](#tool-bridge-of-kilo). |

kilo replaces `{env:<name>}` and `{file:<path>}` anywhere in the text of its config. The braces of
the system text and of a shell pattern are JSON escapes in the file, so the CLI takes each text as
written.

The config folder of the attempt is the home of the CLI, as `HOME` and, on Windows, `USERPROFILE`,
and its config, data, state and cache folders ([Spec 093](093-model-connections.md#clis)). kilo
keeps its session there. So no config, login, rule, skill, agent or MCP server of the user loads, and
`KILO_DISABLE_CLAUDE_CODE=1` keeps the instructions and skills of Claude Code out. The commands of
the tool `bash` get the same `HOME`.

The adapter keeps the config of the project out, but kilo still loads its legacy files from its
working directory: the rules of `.kilo/rules`, `.kilocode/rules` and `.kilocoderules`, which reach
the system prompt, the MCP servers of `.kilo/mcp.json` and `.kilocode/mcp.json`, which kilo connects
to and whose commands run, and the legacy modes and workflows. When the tool `read` reads a file,
kilo adds to its result the first `AGENTS.md` or `CONTEXT.md` of each folder from the folder of that
file up to the working directory, the working directory not included. The empty folder of an
attempt with no built-in tool holds none of them.

The tools `grep` and `glob` run `rg`. kilo takes the `rg` of the `PATH` of Dagu. When there is
none, and always on Windows, where kilo ignores the `rg` of the system, it downloads ripgrep from
github.com into the config folder of the attempt at the first call. Where github.com is not
reachable, such a call fails, and the model gets the error.

#### Managed config of `kilo`

kilo loads a managed config of the system after every other config, so it ranks above the configs
of the attempt, and no argument removes it. Such a config can point the provider `dagu` elsewhere,
add an MCP server, or let the agent `dagu` use any tool. While the host has one, a step of `kilo`
fails before its CLI starts, and the error names the file. Dagu looks for these, as kilo finds
them:

| OS | Files and folders |
| --- | --- |
| Linux and other Unix systems | `/etc/kilo` |
| macOS | `/Library/Application Support/kilo`, and the managed preferences of the domain `ai.opencode.managed` in `/Library/Managed Preferences` |
| Windows | `kilo` in the folder that `ProgramData` names, or in `C:\ProgramData` |

A file whose presence Dagu cannot read counts as present.

#### Permission rules of `kilo`

kilo takes the last rule that matches a call. The rules of the agent `dagu` deny every tool, which
removes it from the tools of the model, then allow the tools of the loopback servers of the attempt
and the built-in tools of the step:

| Key | Rule |
| --- | --- |
| `read` | The tool `read`. |
| `write`, `edit` | The permission `edit`, which turns on the tools `edit`, `write` and `apply_patch`. |
| `search` | The tools `grep` and `glob`. |
| `shell` | The tool `bash`: a rule `allow` for each pattern of `allow`, then a rule `deny` for each pattern of `deny`, so a command runs when an `allow` pattern matches it and no `deny` pattern does. |

kilo asks a person before some calls. An attempt has no one to ask, so the rules deny each such
call, as Dagu denies the permissions that an ACP agent asks for. The model gets the refusal of a
call with a path outside the working directory of the CLI and the git work tree that holds it, and
of a read of a `.env` file other than `.env.example`. kilo also asks when one model answer holds
three identical calls in a row, and it ends the attempt with the reason `error` when that is
denied.

#### Tool bridge of `kilo`

An attempt with a tool bridge or an MCP gateway gives the CLI its servers in the part `mcp` of the
config file:

```json
{"mcp":{"dagu":{"type":"remote","url":"<url>","oauth":false,"timeout":<milliseconds>,"headers":{"Authorization":"Bearer {env:TOOL_BRIDGE_AUTH}"}}}}
```

| Part | Effect |
| --- | --- |
| `type`, `url` | A remote server at the address of the server. |
| `oauth` | `false`: kilo looks for no OAuth server. |
| `headers` | kilo reads the secret of the server from a variable of its environment, which Dagu sets for the attempt: `TOOL_BRIDGE_AUTH` for `dagu`, and `MCP_GATEWAY_AUTH` for `dagu-gateway`. The file holds no secret. |
| `timeout` | The time limit of the CLI for the connection and for one call: `timeout_sec` of the step, rounded up to a millisecond, or 2147483647 milliseconds, about 24.8 days, for a step with no `timeout_sec`, and at most that. kilo would end a call with a longer limit at once. |

The rules of the agent allow the tools of both servers, so the CLI runs each call of such a tool and
asks no one. kilo names a tool `<server>_<tool>`, with `_` for each character other than an ASCII
letter, a digit, `_` or `-`, so no tool of the bridge takes the name of a tool of the gateway. kilo
passes a name of any length to the model.

**Check at start.** kilo connects to its MCP servers before its first model request. It runs on
without a server that it cannot reach, writes no event about it, and exits with 0. When the bridge
got no request with the secret of the attempt before the CLI ended, the attempt fails with the kind
`error` and the reason `bridge_unavailable`, also when the CLI answered. The same holds for the MCP
gateway, with the reason `gateway_unavailable`. A failure of the kind `auth_required` or
`rate_limited` of the gateway of Spec 094 keeps its kind.

### Stream of `kilo`

**Extraction.** The CLI writes one JSON event per line. Dagu ignores a line that is not JSON. A step
of the model runs from an event `step_start` to its event `step_finish`, and each event `text` is a
text part that ended. The text result is the text parts of the last step, joined with line ends.
When a line of the last step is an object that does not decode, or is longer than Dagu reads, the
final answer is lost: the attempt fails with `no_result`, and no earlier step stands in for it.

**tool_calls.** Each event `tool_use` is a call that ended, a call of a tool that the rules deny
included. kilo writes a call when it ends, so the list orders the calls by the time at which each
started.

| Call | Name |
| --- | --- |
| `dagu_<name>` | `<name>` |
| `dagu-gateway_<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `read`, `write`, `edit` | `read`, `write`, `edit` |
| `apply_patch` | `edit` |
| `grep`, `glob` | `search` |
| `bash` | `shell` |
| Any other name | The name that kilo gave |

**Token counts.** The step records the `tokens` of each event `step_finish`, one model request each.
Its input tokens are `input`, `cache.read` and `cache.write`, and its output tokens `output` and
`reasoning`.

**Detection with kilo.** kilo reports no failure kind. A failed model request ends the CLI with an
event `error` and the exit code 1, so a failed attempt has the kind `error` unless the relay of the
attempt gives another ([Failure kinds](#failure-kinds)). kilo sends a model request that failed with
the status 429 or 5xx, or that the model API marks as one to try again, up to five more times,
after the wait that the answer asks for or a wait that grows.

| Kind | Case |
| --- | --- |
| `ok` | Exit code 0, no event `error`, and the last step ended with the reason `stop` and has a text. |
| `error` | Any other case. |

| Reason | Case |
| --- | --- |
| `error` | The CLI wrote an event `error`, such as for a failed model request, a model that answered nothing, three identical calls in one model answer, or a call that kilo would ask a person about. |
| `exit` | The CLI exited with a code other than 0 and wrote no event `error`. A failed start writes no event. |
| `turn_failed` | The last step ended with another reason, such as `length`. |
| `no_result` | The CLI exited with the code 0 and did not end its last step, or wrote no text in it, or Dagu lost the final answer. |
| `max_tool_iterations` | The relay of the attempt refused a model turn over the limit. See [The provider `kilo`](#the-provider-kilo). |
| `interrupted` | A stop or a timeout of the step ended the CLI. |
| `bridge_unavailable`, `gateway_unavailable` | The CLI did not reach the tool bridge or the MCP gateway. See [Tool bridge of `kilo`](#tool-bridge-of-kilo). |
| `command`, `stdout` | Dagu could not write the config file of the attempt or the result. |
| A reason of Spec 093 | The gateway of the attempt failed a model request. See [Spec 093](093-model-connections.md#errors). |
| A reason of Spec 095 | A server of `mcp_servers` failed at use, or its MCP gateway failed. See [Spec 095](095-mcp-servers.md#errors). |

## `agent.run` on a worker

A worker reports whether it supports the contract of this section, for each [provider](#provider)
that it runs: each built-in CLI by name, and the entries of `harnesses` together. The coordinator
sends a run of a DAG with an `agent.run` step, with or without a model connection, counting the
steps and the handler steps of the DAG and of each local DAG of its file, only to a worker that
reports this support for the provider of each such step, and only when the coordinator supports it
too. This holds for a queued run, a run bound to a worker
node and a retry. The match keeps its other rules, such as `worker_selector` and the connection
consumers of [Spec 094](094-ai-gateway.md#version-check).

A worker runs an `agent.run` step only when it supports the contract and the coordinator that sent
the run also states that it supports it. Otherwise the worker fails a run whose DAG or a local DAG
of it has an `agent.run` step before any step runs, with the error:

```text
the coordinator that sent this run does not run agent.run on a worker; upgrade the coordinator
```

A step that reaches its executor without that statement, as in a child run that the worker runs in
its own process, fails before the CLI starts with `step "<name>": ` and the same error.

How each side states its support is left to the implementation. A worker or a coordinator of an
older release states none: a coordinator that supports the contract never sends a run with an
`agent.run` step to an older worker, and under an older coordinator such a step fails on every
worker.

A step sends its model requests through the relay to the gateway in the coordinator ([Spec
094](094-ai-gateway.md#where-the-gateway-runs)). The worker never holds the key. A step of a CLI with an adapter always uses a model connection, and a step of a
provider with no adapter runs on the CLI's own sign-in on the worker ([Model](#model)).

When a task returns, the worker tries to remove the work directory and the staging directories that
it made for the run. A removal can fail, and the worker then logs it. An abrupt end of the process
leaves the files.

### No worker that runs `agent.run`

A run bound to a worker node keeps its admission rules ([Spec 089](089-node-targeting.md)), and
fails at once when that worker is up and does not run `agent.run`. A queued run of a worker that
fell silent stays queued, as Spec 089 says. Another run whose matching workers run
every other consumer of its connections ([Spec 094](094-ai-gateway.md#version-check)) but not
`agent.run` follows the rules for a run with no matching worker: the coordinator holds a direct
dispatch for `coordinator.worker_wait_timeout`, or refuses it at once when the timeout is 0, and a
run of the scheduler's queue stays queued. `Runnable` and `WorkerReady` are false with the reason
`NoMatchingWorker` and a message that names `agent.run` and tells to upgrade the matching workers.
A dispatch that fails has the error:

```text
no worker runs agent.run: upgrade the matching workers
```

A held run whose wait passes while its matching workers still lack only `agent.run` fails with the
same error.

### The contract

A worker reports the status of each step, with its child runs, to the coordinator. In a task, the
DAG names each skill by its name, its description and its hash, and holds no file of a skill. The
contract adds:

- The coordinator keeps the stream file of each execution of the step, masked, as a local run keeps
  it, also for a failed execution: one file for the step, with the name that a local run gives it,
  next to the stdout log of the step that the coordinator keeps, and a record for each execution in
  the order of the executions. Dagu removes the file with the logs of the run. When the stream
  cannot be saved whole, as when the coordinator keeps no logs, an otherwise successful attempt
  fails with the reason `stdout`, as in a local run ([Failure kinds](#failure-kinds)). The file
  reaches the coordinator and ends as the log streams of the step do, so an error that comes after
  the data reached the coordinator can leave the record in the file while the attempt fails with
  the reason `stdout`.
- The child runs of the tool bridge report to the coordinator as the child runs of a local run do.
  The references to them travel in the step status, so they follow the rules of step status.
- The worker gets every file of each skill that a step reads, for every provider, as the
  coordinator reads it from the skills directory of the run's namespace when the step starts
  ([Spec 090](090-agent-tools.md#skill-list)). A step whose provider mounts the skills mounts them
  as the section of its provider states. The coordinator sends an attempt only a skill that a step of
  its DAG, or of a DAG of the same file, names, and only while the attempt runs. It reads only
  inside the skills directory of the run's namespace and follows no link: a skills directory that is
  a link gives no skill. A skill that the worker cannot get whole fails the step, and an
  `agent.run` step with `skills_mount`. The worker keeps the files of each version of a skill for
  the attempt in a folder that only the worker user can write. When the skill still has a version
  that the worker keeps, the coordinator sends no file, and the step reads that folder after it
  checks the version again. The coordinator sends each version of a skill to an attempt at most
  three times: once, and again after a transfer that failed. The limits apply per coordinator
  process; a restart or another replica starts a fresh count. Each file keeps its execute bit, and
  a change of an execute bit alone makes a new version.
- A DAG of `dags` that the worker gets by name from the coordinator comes as its text alone,
  without the base config and the file that a local run gives it. The step fails when it starts,
  before its CLI starts and before the other checks of a tool DAG, with an error that names the DAG
  and says to put it in the file of the step. A local DAG of the file of the step, also of a child
  DAG that the worker got as text, or a DAG of a DAG folder of the worker, keeps the rules of a local
  run ([Tool bridge](#tool-bridge)).

## UI contract

The agent card of the canvas has the same slots as a `chat.completion` card: Model, Tools and
Skills. A card has no other slot. The DAG tools are rows of the Tools slot, and the prompt has no
card in this version.

| Slot | Shows |
| --- | --- |
| Model | The connection and the model, when the step has a connection, and else the provider and the model. A click opens the Model section of the editor form. The node has no model controls. |
| Tools | The tools of the step: the DAG tools of `dags`, the MCP servers and the built-in tools. |
| Skills | The skills of the step. |

A slot with no tool or no skill is a small round "+" node. A click on it opens the section of the
slot in the editor form, with the control that adds an entry focused. The form is the only place to
pick an entry: the canvas has no list of choices of its own in this version. A slot with an entry is
a card with a row for each entry. [Spec 090](090-agent-tools.md#ui-contract) defines the placement
of the slots in each direction of the graph.

The canvas draws an agent node in the same way as a `chat.completion` node. The run view draws the
same slots read-only, from the DAG of the run, with no "+" node.

The editor form of an agent node has these sections: Model, System message, Prompt, Tools, Skills,
Limits and Output. The provider is required. Its list has every built-in CLI, and the field also
takes the name of an entry of `harnesses`. The section Model is the Model section of [Spec
093](093-model-connections.md#step-forms). The Limits section has the keys `max_tool_iterations`
and `max_tool_calls`. The Tools section shows the DAG tools of `dags`, the category `builtin` of the
tool map, and the servers of `mcp_servers`: connections ([Spec
095](095-mcp-servers.md#step-forms)) and inline entries. It offers only the built-in tools of the
provider, and a tool that the CLI turns on only together with others turns on and off with them. A
provider without an MCP gateway gets no MCP servers.

The editor and the Connections page take the built-in CLIs from `GET /cli-providers`, which does not
change while the server runs. Each entry gives the name of the CLI, its program, whether `agent.run`
drives it or runs it as a [text agent](#text-and-acp-agents), the protocols of its adapter in the
order of [Spec 093](093-model-connections.md#choosing-the-protocol), each with the effort levels that
the CLI accepts on it, the keys of the step whose [capability](#capabilities) it has, and its
built-in tools, each with the tools that turn on only together with it. A CLI with no adapter has no
protocols. Any signed-in user may read the list, also while connections are off.

The run view shows the same sections, read-only.

## Errors

`dagu validate` rejects these cases with a nonzero exit code.

- an unknown key, a duplicate key or a value of the wrong type in the `with` of `agent.run`
- no provider, or a provider that names neither a built-in CLI nor an entry of `harnesses`
- a key that needs a capability that the provider lacks
- an error of the keys `connection`, `model` and `effort` of [Spec
  093](093-model-connections.md#errors), a step whose provider has an adapter and no model
  connection, and with `ai.require_connections: true` a step whose provider has no adapter
  (`connection_required`)
- a name of `tools.builtin` that the provider does not have, turns on only with others, or cannot
  turn on with another name of the step
- the list form of `tools`. It is valid on `chat.completion` only.
- an error of the tool map or of an inline entry of Spec 090, such as the key `if` on an entry, or
  an inline entry named `dagu`
- an error of `mcp_servers` of [Spec 095](095-mcp-servers.md#errors)
- a `max_tool_calls` below 1
- a skill that does not exist, a skill that breaks the format of Spec 096, or an item of `skills` that is not a name.
  See [Spec 090](090-agent-tools.md).
- an entry of `dags` named `load_skill` or `read_skill_file` on a step that has the tool `load_skill`
- a skill of a text agent or a local ACP agent whose name another step of the DAG takes from GitHub
  ([Spec 067](067-harness.md#skills))
- a `shell` entry with no `allow`, or a pattern that matches all commands
- an `output_schema` that is not closed, above 100000 bytes, with a property named `tool_calls` or a
  property name that an output reference cannot name, or beside another form of named outputs
- a secret reference in `prompt`, `stdin`, `system` or `args`
- `prompt` and `prompt_files` together, or neither of them
- an entry of `fallback` with no `provider`, with a key other than `provider`, `connection`,
  `model`, `effort` and `args`, or whose provider lacks a capability that a key of the step needs
- `fallback` on a chat step, an `ask_user` step or a conversation step
- a `secrets` list on an agent node ([Spec 103](103-step-secrets.md#the-key))
- `container` on an agent node, or an agent node in a DAG with `container`

These cases fail the attempt at run time:

- an unknown field, a duplicate field or a schema mismatch in the result
- no structured result of a step with `output_schema`
- the limit `max_tool_iterations` reached before an answer
- a tool bridge that the CLI did not reach (`bridge_unavailable`)
- an MCP gateway that the CLI did not reach (`gateway_unavailable`)

On a worker, these cases also apply ([`agent.run` on a worker](#agentrun-on-a-worker)):

| Case | Result |
| --- | --- |
| A run with an `agent.run` step, when workers match the other rules and none runs `agent.run` | The rules of [No worker that runs `agent.run`](#no-worker-that-runs-agentrun). |
| A run with an `agent.run` step on a worker whose coordinator does not state that it runs [the contract](#the-contract) | The run fails before any step runs. |
| A DAG of `dags` that a worker gets by name from the coordinator | The step fails before its CLI starts. |

## Examples

A step:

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
      connection: cle1
      model: sonnet
      prompt: "Review the patch ${PATCH_ID}."
      system: Report only real defects.
      max_tool_iterations: 20
      tools:
        builtin: { read: true, search: true }
```

A step with two DAG tools, an MCP server and built-in tools. The DAG `ops_notify` is in the same
file as the step. Claude Code gets the tools `mcp__dagu__lookup-ticket`, `mcp__dagu__ops_notify`
and `mcp__dagu_gateway__docs__search`, and `Read`, `Grep` and `Glob`. The DAG file names the MCP
server, so the step needs no MCP connection. RFC 026 counts `search` as a write tool, so the step lists
it in `unattended` ([Spec 095](095-mcp-servers.md#one-key)):

```yaml
  - id: support
    action: agent.run
    with:
      provider: claude
      connection: cle1
      model: sonnet
      prompt: "Answer the ticket of the customer ${CUSTOMER_ID}."
      max_tool_calls: 10
      dags:
        - name: lookup-ticket
          params:
            CUSTOMER_ID: ${CUSTOMER_ID}
            QUESTION:
              from_ai:
                description: The question of the customer
        - name: ops_notify
      mcp_servers:
        - name: docs
          url: ${MCP_URL}
          tools: [search]
          unattended: [search]
      tools:
        builtin: { read: true, search: true }
```

A step with an MCP server that needs a token. `tracker` is an `mcp` connection of the namespace. The
agent sees only the two tools of `tools`, and the token stays in the MCP gateway of the step. The
tools of such a server count as write tools, so the step lists them in `unattended` ([Spec
095](095-mcp-servers.md#one-key)):

```yaml
  - id: triage
    action: agent.run
    with:
      provider: claude
      connection: cle1
      model: sonnet
      prompt: "Triage the issue ${ISSUE_ID}."
      mcp_servers:
        - connection: tracker
          tools: [search_issues, get_issue]
          unattended: [search_issues, get_issue]
```

A check of the typed result and of `tool_calls`:

```yaml
  - id: check
    depends: [review]
    env:
      - VERDICT: ${steps.review.outputs.verdict}
      - TOOL_CALLS: ${steps.review.outputs.tool_calls}
    with: { shell: bash }
    run: |
      test "$VERDICT" = accept &&
        printf '%s' "$TOOL_CALLS" | jq -e 'index("search") != null'
```

Wait up to one hour for a rate limit of the provider: set `retry_policy` on the step. Twelve retries
at intervals of 300 seconds wait up to one hour, and only the code 75 starts a retry.

```yaml
  - id: review
    action: agent.run
    retry_policy: { limit: 12, interval_sec: 300, exit_code: [75] }
    with:
      provider: claude
      connection: cle1
      model: sonnet
      prompt: "Review the patch ${PATCH_ID}."
```

A step with a chat provider fails:

```text
field 'with.provider': the provider is neither a built-in CLI ("aider", "amp", ...) nor an entry of harnesses
```

A step with the list form of `tools` fails:

```text
field 'with.tools': the list form of tools is valid on chat.completion only, and it is deprecated; an agent.run step lists its DAG tools in the key dags
```

A fixture puts a script named `claude` in `PATH`. The script prints this stream and exits with 0:

```text
{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[]}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","id":"t1","input":{}}]}}
{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"done","structured_output":{"verdict":"accept"}}
```

The outputs are `verdict` equal to `accept` and `tool_calls` equal to `["search"]`.

## Conformance

Black-box tests are in `conformance/spec091_agent_node/`. Each driven provider has a fake CLI that
prints canned events of its stream and records its arguments, the names of its environment and its
working directory. The fakes share one runtime with a small MCP client, which calls the tool bridge
and the MCP gateway of the attempt. Each project has a model connection for each protocol. Its model
API is a stub that a fake calls only to get a 401 or to pass a turn.

One contract test runs the same cases for every driven provider: a text result, `args`, `stdin`
after the prompt, a DAG tool call through the tool bridge, an MCP gateway call, the `tool_calls`
that record them, a 401 that gives `auth_required`, and the limit `max_tool_iterations`. A case that needs a capability that the
provider lacks is skipped. A new driven provider adds its fake and joins the test. Other tests cover
the flags of each provider, a text agent with `prompt_files`, `stdin` and `args`, `fallback`, the
typed reply of a provider with no schema input, the errors of [Provider](#provider), [Built-in
tools](#built-in-tools) and [Capabilities](#capabilities). The tests of [`agent.run` on a
worker](#agentrun-on-a-worker) start a coordinator and a worker: the provider gets the key from the
coordinator, the step gets the masked result, the coordinator keeps the stream file, a DAG of `dags`
that the worker gets by name fails the step, and the worker logs a work directory that it cannot
remove. No test needs an external service or the user ID 0.

## Not covered by this spec

- Refinement loops between agents and gates: the graph features above define them.

## Open items

Each item of this table has a default. The default applies until the owner decides.

| Item | Default |
| --- | --- |
| `--strict-mcp-config` works with a `--mcp-config` file that has no server. | Dagu always passes both flags. |
| The CLI finds the skills of its config directory under `--setting-sources user`, with the bare mode off. | Measured with Claude Code 2.1.347: it finds them. It finds none of a folder that `--add-dir` adds, whose skills load only with the setting source `project`. Mount as in [Skills of `claude`](#skills-of-claude). |
| `--tools ""` also removes the tool `Skill`. | Dagu adds `Skill` to `--tools` and `--allowedTools` when it mounts a skill. The CLI then lists `Skill` in its tools and calls it. |
| The `type` of a server of the MCP config, and the status of a reached server in `system/init`. | `http` and `connected`. Measured with Claude Code 2.1.311: the event lists each server with the status `connected`. |
| Commands that `dontAsk` runs with no rule (the read-only command set). | Accepted. |
| The way that the CLI matches a `shell` pattern with a shell operator. | Write patterns with no operator. |
| The result texts of a rate limit and of a rejected key, and the exit codes of the CLI. | As in [Stream of `claude`](#stream-of-claude). |
| A human checkpoint after `auth_required`. A step needs a way to enter `waiting` before it ends. | The step fails. The idea is a new executor result `waiting`. |
| The place of the stream file. | Next to the stdout log. |
| The match of a command pattern with no final ` *`, and of a command with a group or a control character. | The CLI decides. |
| A property schema with no `type` and no `properties`, such as `{}`, accepts any value, an object with any keys included. | Accepted. The rules of [Typed result](#typed-result) apply to a schema with `type: object`, `properties`, `patternProperties`, `additionalProperties` or `unevaluatedProperties`. A schema with only keywords that restrict an object, such as `required`, is not an object schema. |

## ACP session close

`agent.run` over ACP shares the executor of Spec 067: an opened session is closed
with `session/close` before transport teardown when the agent advertises
`sessionCapabilities.close`. The request is bounded and best effort; its failure
is a step-log warning and does not change the result, the output or fallback.
A closed session stays loadable where the agent supports `session/load`.

## A2A tool progress

`agent.run` steps that drive an ACP agent use the same shared handler as `harness.run`, so the A2A tool progress of [Spec 067](067-harness.md#a2a-tool-progress) applies to them unchanged.
