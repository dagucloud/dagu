# Spec 091: Agent Node

## Status

Partially implemented.

`dagu validate` and the loader check an `agent.run` step. Dagu runs a step of the built-in provider
`claude` on a model connection in a local run. The loader refuses a step that uses a part of the
action that has no runtime yet, with an error that names the part: a provider other than the
built-in `claude`, and the key `mcp_servers`. A DAG with such a step does not load, so Dagu never
saves, queues or runs it.

The checks are:

- the closed `with` of [The action](#the-action), with the keys `prompt`, `system`, `provider`,
  `connection`, `model`, `effort`, `max_tool_iterations` and `max_tool_calls`
- [Provider](#provider) and [Keys of the other providers](#keys-of-the-other-providers)
- the errors of [Spec 093](093-model-connections.md#errors) that `dagu validate` finds: a
  `connection` that is not a literal, a `connection` with no `model`, `adapter_missing` and
  `effort_unsupported`. An agent node is untrusted, so a provider with an adapter that names no
  `connection` takes `llm.connection` of the DAG, and a step on that connection with no `model`
  takes `llm.model`.
- the keys `dags`, `tools` with the category `builtin`, and `skills` of the provider `claude`, as
  [Spec 090](090-agent-tools.md) defines them: the entries and their `params`, the tool names, the
  list form of `tools`, the category `builtin`, and the skills with their files and limits
- a secret reference in `prompt` or `system`, through the step scope of
  [Spec 103](103-untrusted-steps.md): an agent node is untrusted. A `secrets` list on the step. A
  secret reference in a fixed input of a DAG tool, as for `chat.completion`.
- a reference to agent data in `prompt`, `system` or a fixed input of a DAG tool ([Spec
  104](104-agent-output.md))
- the closed schema of the step key `output_schema`, as [Typed result](#typed-result) defines it
- `untrusted: false` on the step, and the [default](103-untrusted-steps.md#default-of-the-key) of
  the key `untrusted` for the other steps of the DAG, with the interim refusal of Spec 103 for a
  step that runs its process in a container or on another host

A step with `container` is refused. An agent node in the body of a `foreach` step or in a DAG of
`type: agent` gets an error that names the place. `dagu validate` prints every error of a step, and
then the refusals of the step, such as
`key "mcp_servers" of agent.run is not supported by this version of Dagu yet`.

The runtime of a `claude` step: the [flags](#flags-of-the-claude-provider) with the built-in tools
of `tools.builtin` and the tools of the bridge, an MCP config with the server `dagu` of the bridge or
no server, the adapter of `claude` of
[Spec 093](093-model-connections.md#adapters) on the relay of the attempt, the text result, the
[typed result](#typed-result) of `output_schema` with `--json-schema`, `tool_calls`, the stream
file, and the [failure kinds](#failure-kinds) with the exit codes 75 and 77 and no retry of
`auth_required`. A step with no model connection fails before its CLI starts with
`connection_required`. A step on a worker fails before its CLI starts, since an agent worker of
[Spec 092](092-agent-workers.md) runs it.

The [Skills](#skills) of a `claude` step in a local run: the mount with `--add-dir`, the tool `Skill`,
the modes with and without isolation, the reason `skills_mount`, and `skillDefinitions` in the record
of the step. Until the store of the versions of [Spec 090](090-agent-tools.md#skill-list) exists,
the mount reads each skill from the skills directory when the attempt starts. A skill whose hash is
no longer the version that the run names fails the attempt with `skills_mount`, and the error names
the skill. The embedded engine API gives its runs no skills directory yet, so a step with skills fails
there with `skills_mount` before its CLI starts.

The [tool bridge](#tool-bridge) serves the entries of `dags`: its lifetime, address,
authentication, list and call, names and limits, with `max_tool_calls` and its default of 100 calls
in an attempt, the check at start with `bridge_unavailable`, and the record of the effective catalog
and of the child run of each call, as `chat.completion` records them. The check reads the first
event `system/init` and stops the CLI when that event does not give the server `dagu` the status
`connected`; a stream with no such event gets no check. Each
DAG of `dags` gets the check of a tool DAG of [Spec 059](059-chat-completion.md#tool-calling) when
the step starts, not yet the check of [Spec 104](104-agent-output.md#when-dagu-checks). Until D03
(#4189) decides how a tool DAG reads an input that the agent sets, a tool of the bridge takes none:
the step fails when it starts if an entry of `dags` leaves an input of its DAG to the agent, and a
call with arguments gets an error result. The step also fails when it starts if a step of a tool DAG
is not a command step that runs on this host or has `approval`, if the DAG has `type: agent` or
shares its file with another DAG, or if the child run would go to a worker. A child run of a call runs the definition and the base config
that the step checked, in a work directory of its own.

Not implemented: the MCP gateway of the step; the other admission errors of Spec 093; the UI
contract; and the conformance tests in `conformance/spec091_agent_node/`.

[Spec 090](090-agent-tools.md) and [Spec 092](092-agent-workers.md) are its companions. Each open
item has a default. See [Open items](#open-items).

## Scope

This spec defines:

- the action `agent.run` and the keys of an agent node
- the flags of the `claude` provider
- the tool bridge of a CLI agent
- the mount of the skills of a CLI agent
- the typed result, `tool_calls` and the failure kinds
- the slots of the agent card in the editor

This spec does not define:

- the key `dags`, the tool map with its category `builtin`, and the inline entry of
  `mcp_servers`. See [Spec 090](090-agent-tools.md).
- the place where a CLI agent runs and the routing of a run to an agent worker. See Spec 092.
- the step keys `secrets` and `untrusted`, and the isolation of an untrusted step. See
  [Spec 103](103-untrusted-steps.md).
- the references that a step may make to agent output. See [Spec 104](104-agent-output.md).
- the egress proxy. See [Spec 105](105-egress-proxy.md).
- a model API. A step that calls a model API uses `chat.completion`. See [Spec
  059](059-chat-completion.md).
- `harness.run`. See [Spec 067](067-harness.md).
- the items in [Not covered by this spec](#not-covered-by-this-spec)

## Goal

An author builds one agent node. A CLI agent runs behind it. The node gives a typed result and a
failure kind that a workflow can use.

The step records its model and its token counts as [Spec 093](093-model-connections.md#runs) states.
The raw stream of the CLI also has the cost that the CLI reports. The events `llm.usage.recorded` of
Dagu are for the model calls that Dagu makes itself.

## Terms

An agent node is one step with the action `agent.run`.

A CLI provider is a built-in provider of Spec 067, such as `claude`, or an entry of `harnesses`
that is not an ACP entry. A chat provider is a provider of Spec 059, such as `anthropic`, `openai`
or `local`.

An attempt is one run of the CLI agent. A retry of `retry_policy` makes a new attempt.

A turn is one model request.

## The action

A step with `action: agent.run` has a closed `with`. An unknown key, a duplicate key or a value of
the wrong type is a validation error. The error names the key. For a value of the wrong type, it
also names the expected type. No error prints a value of the `with`, since a misplaced value can
hold a secret.

A validation error has the form `field '<path>': <message>`. `dagu validate` prints it after the
name of the block of the step, as in `field 'steps': field 'with.provider': <message>`. The
examples of this spec show the inner part.

| Key | Type | Rule |
| --- | --- | --- |
| `prompt` | string | A template. The step MUST give it. |
| `system` | string | Optional. Text that the CLI adds to its instructions. |
| `provider` | string | The step MUST give it. It MUST be a CLI provider. See [Provider](#provider). |
| `connection`, `model`, `effort` | string | The model of the step, as [Spec 093](093-model-connections.md#keys) defines these keys. See [Model](#model). |
| `dags` | list | Optional. The DAG tools of [Spec 090](090-agent-tools.md). Each entry has a `name` and optional `params`. |
| `tools` | map | Optional. The tool map of [Spec 090](090-agent-tools.md): the category `builtin`. |
| `mcp_servers` | list | Optional. The MCP servers. An entry names an `mcp` connection ([Spec 095](095-mcp-servers.md#one-key)), or names a server with `url`: the inline entry of [Spec 090](090-agent-tools.md#mcp-servers). |
| `skills` | list | Optional. A list of skill names. See [Skills](#skills). |
| `max_tool_iterations` | integer | Optional. At least 1. The limit of turns of the CLI. It has the name that `chat.completion` has. |
| `max_tool_calls` | integer | Optional. At least 1. Default 100. The limit of the calls of the tool bridge in one attempt. See [Tool bridge](#tool-bridge). |

These step keys apply to an agent node:

| Step key | Rule |
| --- | --- |
| `output_schema` | Optional. A closed JSON Schema. See [Typed result](#typed-result). |
| `timeout_sec` | Optional. Dagu stops the step at this limit. |
| `retry_policy` | Optional. As for any step, with the rules of [Failure kinds](#failure-kinds). |
| `repeat_policy` | Optional. [Spec 075](075-repeat-policy.md). Each repetition is a new execution of the step. |
| `preconditions` | Optional. A gate that Dagu evaluates before the step. |
| `secrets`, `untrusted` | [Spec 103](103-untrusted-steps.md#the-key-1). An agent node is always untrusted, so it cannot have `secrets`. [Default of the key](103-untrusted-steps.md#default-of-the-key) gives the default of the other steps of its DAG. |

An unknown key gives the unknown-field error of [Spec 002](002-yaml-schema.md#command), which does
not include the value, so a mistyped key that holds a secret does not leak it.
The list form of `tools` is valid on `chat.completion` only. On `agent.run` it is a validation error
that names the key `dags`.

`agent.run` compiles to `harness.run` when Dagu loads the DAG. The saved DAG holds the `agent.run`
step and the compiled configuration.

### Provider

The provider of the step MUST be a CLI provider. A literal name is required: a value reference
such as `${PROVIDER}` is a validation error.

- A built-in CLI provider that is not a chat provider is valid.
- An entry of `harnesses` of the DAG is valid, except an ACP entry.
- A chat provider is a validation error. The error names `with.provider` and tells the author to
  use `chat.completion`. The names `gemini` and `opencode` are chat providers and CLI providers.
  They are chat providers for this check.
- An ACP provider, an unknown provider or no provider is a validation error. With no provider, the
  error is `agent.run needs a provider; it names the CLI provider`.

Model names do not translate between providers.

### Model

[Spec 093](093-model-connections.md) gives an agent node its model. The step names a model
connection, a model and an effort level with the keys `connection`, `model` and `effort`. The
connection and the model can also come from the `llm` block of the DAG.
[Keys](093-model-connections.md#keys) defines these keys and the order in which a step takes them.
This spec adds only their flags. See [Flags of the claude provider](#flags-of-the-claude-provider).

An agent node with a CLI provider is untrusted ([Spec 103](103-untrusted-steps.md#the-key-1)), so it
never uses the CLI's own sign-in. [Policy](093-model-connections.md#policy) states what it uses
instead:

- With the provider `claude`, the step uses a model connection. The adapter of `claude` points the
  CLI at the gateway of the attempt, so the CLI never holds the key. See
  [Adapters](093-model-connections.md#adapters) and [Model
  Traffic](093-model-connections.md#model-traffic).
- A CLI provider other than `claude` follows the same policy. With an adapter, it uses a model
  connection. With no adapter, it gets its key from the key injection of the egress proxy ([Spec
  105](105-egress-proxy.md#key-injection)).

## Orchestration stays in Dagu

An `agent.run` step is one step of a graph. The flow around it uses the features of Dagu. This spec
adds no controller.

| Need | Dagu feature |
| --- | --- |
| Stages and order | `depends` |
| A check of a typed field | A `run` step that reads the field in a form of [Spec 104](104-agent-output.md#the-two-allowed-forms) |
| Parallel judges | `parallel` with an `agent.run` child. A process runs one untrusted step at a time, so the judges run at once only on separate workers ([Spec 103](103-untrusted-steps.md#isolation)). |
| An attempt loop | `retry_policy`, or `repeat_policy` on the agent step |
| A new round after a failed verify | A chain of `code_<n>` and `verify_<n>` steps. See [Spec 092](092-agent-workers.md#how-the-verify-loop-works). |
| A decision of a person | `human.task` |
| A wait | `wait.until`, `wait.file`, `wait.http` |

A gate is a step that Dagu runs. An agent never decides whether its own result passes.

`repeat_policy` repeats one step. A group of steps does not repeat. An agent step can run the tests
itself, with a `builtin` shell pattern. A verify step that Dagu runs gives the verdict. When the
verdict is a failure, the author chains more rounds of an agent step and a verify step in the same
DAG. See [Spec 092](092-agent-workers.md#how-the-verify-loop-works).

## Prompt template

The key `prompt` is a template. Dagu resolves the value references of Spec 003 in it, such as
`${PARAM}` and `${steps.<id>.outputs.<name>}`. Dagu runs no command substitution. The template has
no condition, no loop and no include. A reference to a DAG secret in `prompt` or `system` is a
validation error. The check covers each form that Dagu or a shell expands: `${NAME}`, `$NAME`,
`${NAME:-word}` and `${env.NAME}`.

## Keys of the other providers

A CLI provider other than `claude` supports only `prompt`, the keys `connection`, `model` and
`effort` of [Spec 093](093-model-connections.md#keys), `mcp_servers` when [Spec
095](095-mcp-servers.md#clis) gives the CLI an MCP adapter, and `timeout_sec`. This spec defines the
flags and the tool bridge of `claude` only. A step with another key of the table of [The
action](#the-action) and such a provider is a validation error, such as `system`, `dags` or `tools`.
The error has this form:

```text
field '<path>': key "<key>" is not supported by the provider "<provider>": <reason>
```

## Keys and flags of `claude`

| Key | CLI value |
| --- | --- |
| `system` | `--append-system-prompt`. The CLI keeps its own prompt. |
| `prompt` | The prompt of `-p`. |
| `connection` | No flag. The adapter of `claude` points the CLI at the gateway of the attempt ([Spec 093](093-model-connections.md#adapters)). |
| `model` | `--model`. A model alias or a full name. |
| `effort` | `--effort`. |
| `output_schema` | `--json-schema`. |
| `max_tool_iterations` | `--max-turns`. A step with no key passes no `--max-turns` flag. |
| `tools.builtin` | `--tools`, `--allowedTools` and `--disallowedTools`. See [Spec 090](090-agent-tools.md). |
| `dags` | The tool bridge, in `--mcp-config`. Each tool is the allow rule `mcp__dagu__<name>`. |
| `mcp_servers` | The MCP gateway of the step, as one server named `dagu_gateway` in `--mcp-config` ([Spec 095](095-mcp-servers.md#clis)). Each tool that the gateway offers is the allow rule `mcp__dagu_gateway__<tool>`. |
| `skills` | Files in the agent directory, which `--add-dir` passes. The tool `Skill` is in `--tools` and `--allowedTools`. See [Skills](#skills). |
| `max_tool_calls` | The tool bridge refuses a call over the limit. |
| `timeout_sec` | Dagu stops the step. |

`agent.run` and `chat.completion` have the same key `max_tool_iterations`. The meaning at the limit
differs. For `agent.run`, the CLI stops at the limit and the attempt fails with the reason
`max_tool_iterations`. For `chat.completion`, the step still succeeds when the limit stops the loop
([Spec 059](059-chat-completion.md)).

## Flags of the claude provider

For the provider `claude`, Dagu builds the command in this order. A flag is absent when its key is
absent.

| Order | Flag | Source |
| --- | --- | --- |
| 1 | `-p <prompt>` | The prompt. |
| 2 | `--output-format stream-json --verbose` | Always. |
| 3 | `--no-session-persistence` | Always. |
| 4 | `--permission-mode dontAsk` | Always. |
| 5 | `--model <value>` | The model of the step, from `model` or the `llm` block ([Spec 093](093-model-connections.md#keys)). |
| 6 | `--effort <level>` | `effort`. It comes right after `--model`. |
| 7 | `--append-system-prompt <text>` | The merged `system`. |
| 8 | `--tools <names>` | The built-in tools. `""` when there is none. |
| 9 | `--allowedTools <rule>...` | The allow rules: the built-in tools, then the tools of the bridge, then the tools of the MCP gateway. One flag. Each rule is one argument. |
| 10 | `--disallowedTools <rule>...` | The deny rules. |
| 11 | `--strict-mcp-config --mcp-config <path>` | Always. The path is the MCP config that Dagu writes for the attempt. With no bridge and no `mcp_servers`, the config has no server. |
| 12 | `--add-dir <dir>` | The agent directory, when a skill is mounted. |
| 13 | `--max-turns <n>` | `max_tool_iterations`. |
| 14 | `--json-schema <json>` | `output_schema`, as one line. |
| 15 | `--setting-sources user` | Always. The adapter of `claude` loads only the settings of the empty config directory of the attempt ([Spec 093](093-model-connections.md#clis)). |

| Neutral entry | CLI value |
| --- | --- |
| `read`, `write`, `edit` | `Read`, `Write`, `Edit` |
| `search` | `Grep` and `Glob` |
| `shell` | `Bash`. Each pattern gives the rule `Bash(<pattern>)`, an allow or a deny rule. |
| A mounted skill | `Skill`, in `--tools` and in `--allowedTools`. |

Dagu does not pass `--bare`: the mount of [Skills](#skills) is measured with the bare mode off. A
`with` key of an `agent.run` step never becomes a free CLI flag.

The prompt, the system text and the schema are arguments of the CLI process, and any local user can
read them ([Spec 103](103-untrusted-steps.md#limits)). They must hold no secret. [Prompt
template](#prompt-template) refuses a secret reference in the prompt and the system text.

The MCP config has the server `dagu` of the tool bridge, and the server `dagu_gateway` of the MCP
gateway when the step has `mcp_servers`. The gateway names each tool
`<connection>__<server>__<tool>`, `<connection>__<tool>` for an `mcp` connection, or
`<name>__<tool>` for an inline entry, so two entries never give one name. The CLI takes at most 64
characters for the name `mcp__dagu_gateway__<tool>`, so a gateway tool with a name of more than 45
characters fails the step when it starts, and the error names the tool. Dagu does not cut the name.
The servers are in the order of their names. The `type` of each server is `http`. The file has the
mode 0400; with isolation, the restricted user reads it as [Spec 103](103-untrusted-steps.md#isolation)
"Files of the attempt" states. Dagu deletes it at the end of the attempt.

Each server of `mcp_servers`, a connection or an inline entry, reaches the CLI only through the MCP
gateway of the step. The gateway holds the credential of a connection and the header values of an
inline entry, and the agent holds only the gateway token of the step
([Spec 095](095-mcp-servers.md#one-key)).

## Skills

The `skills` key of `agent.run` is a list of skill names. [Spec 096](096-skills.md) defines the
skill folders, the format, the rules that refuse a skill and the limits. [Spec 090](090-agent-tools.md)
defines the key. The key is valid with the provider `claude`. A CLI provider other than `claude`
does not support it.

Dagu mounts the whole folder of each skill, in the version that the run names
([Spec 090](090-agent-tools.md#skill-list)), in `<agent directory>/.claude/skills/<name>/`. The
mount holds the original bytes of `SKILL.md` and every file of `references/`, `assets/` and
`scripts/`. Dagu does not rewrite `SKILL.md`. The agent directory is a new directory of the attempt.
Dagu passes it with `--add-dir` and adds the tool `Skill` to the tool lists. Dagu deletes the
directory at the end of the attempt.

The worker user owns the agent directory and every file in it. With isolation ([Spec
103](103-untrusted-steps.md#isolation)), the CLI runs as the restricted user. Each directory and
file has the group of the restricted user, each directory the mode 0750 and each file the mode
0440, so the CLI can read a skill and cannot change it. With `untrusted.isolation: off`, each
directory has the mode 0700 and each file the mode 0400. The CLI then runs as the owner and can
change the directory, as it can change any file of the worker user ([Spec
103](103-untrusted-steps.md#without-isolation)). Dagu never runs a script of a skill and gives no
file the execute permission. A skill holds no secret: Dagu does not evaluate value
references in the body of a skill.

The real CLI finds the mounted skills. Claude Code 2.1.311 lists each one in the field `skills` of the
event `system/init`, and lists the agent directory in `additional_directories`. The tool `Skill` gives
the text of `SKILL.md` to the model.

On an agent worker, the skills of the DAG reach the worker in the workspace bundle of the run. The
worker reads them from the bundle and does not read the skills directory of the coordinator.

An `agent.run` step has no tool `load_skill`, because the CLI reads the files. The record of the
step lists the skills in `skillDefinitions`: the name, the description and the hash of each skill.

## Tool bridge

The tool bridge gives a Dagu tool (an entry of `dags`) to a CLI agent. It is an MCP
server of Dagu. It is not the endpoint of [Spec 020](020-mcp-server.md). A server of
`mcp_servers` does not go through the bridge: the CLI connects to the MCP gateway of the step
([Spec 095](095-mcp-servers.md#one-key)).

**Lifetime.** Dagu builds the effective catalog of the Dagu tools as in Spec 090 when the step
starts. Then it starts the bridge. The bridge exists for one attempt. Dagu stops it when the attempt
ends, also when the attempt fails or Dagu stops the step. After this, no listener remains. A request
that is open at that time gets the status 401, unless its response has already started: that
response ends with its connection.

A step with no entry of `dags` starts no bridge. The bridge runs in the process that
executes the step. A tool call starts a child run in the normal way. The child run is trusted: it
does not run as the restricted user of [Spec 103](103-untrusted-steps.md#isolation). A stop request
of the step also stops the child runs.

**Address.** The bridge uses the MCP streamable HTTP transport at the path `/mcp`, on the address
`127.0.0.1` and a random free port. The MCP config has one server named `dagu` with the URL and the
header `Authorization: Bearer <secret>`.
A proxy of the environment must not get the requests of the CLI to the bridge or to the MCP
gateway, which also serves on `127.0.0.1` ([Spec 095](095-mcp-servers.md#on-an-agent-worker)): put
`127.0.0.1` and `localhost` in `NO_PROXY` ([Spec
092](092-agent-workers.md#environment-of-the-worker)).

**Authentication.** Dagu makes a new secret for each attempt: 32 random bytes from the system random
generator. The secret is bound to the run and the step. The bridge refuses any other value with the
status 401 and compares in constant time. Dagu masks the secret in the raw stream and in the stderr
of the step. Dagu never writes it in a log, a record or an error. The MCP config holds the secret.
Only the user that runs the CLI and the worker user can read it. For an untrusted step with
isolation, the user that runs the CLI is the restricted user ([Spec 103](103-untrusted-steps.md#isolation), "Files
of the attempt").

**List and call.** `tools/list` returns the effective catalog: the name, the description and the
input schema of each tool. Fixed inputs of `params` are not in the schema. `tools/call` runs the
tool as in Spec 090. The result is the JSON text of the outputs. A failed child run, an unknown tool
or a refused call gives a result with `isError` true, and the step does not fail.

**Names.** The CLI takes at most 64 characters for the name `mcp__dagu__<name>`. A tool with a
name of more than 53 characters fails the step when it starts. Dagu does not cut the name.

**Limits.** The bridge runs one call at a time, in order of arrival. Dagu cuts a result at
`agent_tools.tool_result_max_bytes` of the configuration and keeps valid UTF-8.
`agent_tools.max_tools` limits the catalog. A call over `max_tool_calls` gets an error result, and
the attempt continues. The built-in tools and the tools of `mcp_servers` do not count.

**Check at start.** The CLI reports each MCP server in the event `system/init` (`mcp_servers`, with
`name` and `status`). When the server `dagu` does not have the status `connected`, the attempt
fails with the kind `error` and the reason `bridge_unavailable`. When the server `dagu_gateway`
does not have the status `connected`, the attempt fails with the kind `error` and the reason
`gateway_unavailable`. A failure of the kind `auth_required` or `rate_limited` keeps its kind. A
bridge or an MCP gateway that cannot start gives the same failure.

**Record.** Dagu stores the effective catalog of the bridge with the node, as for `chat.completion`,
and the child run of each call. The record has no secret and no header value.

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

**Extraction.** Dagu takes `structured_output` of the last message with `type: "result"` in the
stream. The stream has one JSON object per line. Dagu ignores a line that is not JSON. Dagu never
reads JSON from the free text field `result`.

**Validation.** Dagu validates the value against the schema. An unknown field or a duplicate field
is an error. The error names the key, the expected type and the value, cut at 80 bytes. Dagu checks
an integer with all its digits; an integer outside the 64-bit range is a `schema_mismatch`, because
it cannot be checked exactly. Dagu publishes each number in the form that it checked, as the step
stores outputs: an integer in plain digits, a number with a fraction as the nearest 64-bit float. A
number with a fraction whose nearest 64-bit float is an integer above 2^53 is a `schema_mismatch`,
because no text of that float denotes it exactly. Text that is not valid UTF-8 is `invalid_json`.
Dagu masks the secrets of the run in each decoded key and string before the check, and in the whole
error text; an error quotes no key of a duplicate field. A result whose stdout text, line end
included, still holds a secret, such as in a number, fails with the reason `stdout`, and so does a
result above `max_output_size`, or whose stdout text or outputs with `tool_calls` are above it,
before Dagu writes it. The schema argument holds no secret of the run in any spelling, or the step
fails before its CLI starts.

| Reason | Case |
| --- | --- |
| `no_result` | No result message, or no `structured_output`. |
| `invalid_json` | The result is not valid JSON, or has a duplicate field. |
| `schema_mismatch` | The value does not match the schema, or has an unknown field. The CLI reports `error_max_structured_output_retries`. |

Each reason is a failure of the kind `error`. A failed attempt publishes no output.

**Outputs.** On success, the step writes the result as one line of JSON to stdout, with keys in
sorted order. Each property is the output `${steps.<id>.outputs.<name>}`, as in Spec 012 and Spec
059. A step with no `output_schema` has a text result: the field `result` of the last result
message. Dagu writes it to stdout and publishes no property. The raw stream of the CLI goes to a
file next to the stdout log, with the suffix `.stream.jsonl`.

**tool_calls.** A successful attempt publishes the output `${steps.<id>.outputs.tool_calls}`. It is
a JSON array of strings, one entry for each tool call of the agent, in order. A workflow can compare
it with a claim of the agent.

The list has each `tool_use` block of the stream, except the tool `StructuredOutput`. A call that
the CLI denied is in the list. Dagu normalizes the names:

| Call | Name |
| --- | --- |
| `mcp__dagu__<name>` | `<name>` |
| `mcp__dagu_gateway__<tool>` | `<tool>`, the name that the MCP gateway gives the tool |
| `Read`, `Write`, `Edit` | `read`, `write`, `edit` |
| `Grep`, `Glob` | `search` |
| `Bash` | `shell` |
| Any other name | The name that the CLI gave. |

**Free text.** Dagu never puts the free text of an agent in another step. The stdout, the stream and
the `result` text are not interpolated. A prompt has only the references that the author wrote in
it. A later step reads agent data only in the forms of [Spec 104](104-agent-output.md).

## Failure kinds

Each attempt has one kind: `ok`, `auth_required`, `rate_limited` or `error`. Dagu writes
`agent: attempt ended <kind>` to stderr for each failed attempt of the CLI. A failure before the CLI
starts, such as a failed start check, writes no such line.

The step exit code is 77 for `auth_required` and 75 for `rate_limited`. For `error` it is the
process exit code, or 1. A workflow can select these codes with `continue_on` and `retry_policy`.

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

## UI contract

The agent card of the canvas has the same slots as a `chat.completion` card.

| Slot | Shows |
| --- | --- |
| Model | The connection and the model, when the step has a connection, and else the provider and the model. In the edit view, the node has the model controls of [Spec 093](093-model-connections.md#step-forms). |
| Tools | The tools of the step: the Dagu tools, the MCP servers and the built-in tools. |
| Skills | The skills of the step. |

A slot with no tool or no skill is a small round "+" node. It opens the list of choices of the slot.
A slot with an entry is a card with a row for each entry. [Spec 090](090-agent-tools.md) defines the
placement of the slots in each direction of the graph.

The canvas draws an agent node in the same way as a `chat.completion` node. The run view draws it
in the same way.

The editor form of an agent node has these sections: Model, System message, Prompt, Tools, Skills,
Limits and Output. The provider is required, and the list of providers has the CLI providers only.
The section Model is the Model section of [Spec 093](093-model-connections.md#step-forms). The
Limits section has the keys `max_tool_iterations` and `max_tool_calls`. The Tools section shows the
DAG tools of `dags`, the category `builtin` of the tool map, and the servers of `mcp_servers`:
connections ([Spec 095](095-mcp-servers.md#step-forms)) and inline entries.

The editor shows `untrusted` for an agent node. The run view shows the same sections, read-only.

## Errors

`dagu validate` rejects these cases with a nonzero exit code.

- an unknown key, a duplicate key or a value of the wrong type in the `with` of `agent.run`
- no provider, a chat provider, an unknown provider or an ACP provider
- an error of the keys `connection`, `model` and `effort` of [Spec
  093](093-model-connections.md#errors)
- a key that the provider cannot run
- the list form of `tools`. It is valid on `chat.completion` only.
- an error of the tool map or of an inline entry of Spec 090, such as the key `if` on an entry, or
  an inline entry named `dagu`
- an error of `mcp_servers` of [Spec 095](095-mcp-servers.md#errors)
- a `max_tool_calls` below 1
- a skill that does not exist, a skill that breaks the format of Spec 096, or an item of `skills` that is not a name.
  See [Spec 090](090-agent-tools.md).
- the key `skills` with a CLI provider other than `claude`
- a `shell` entry with no `allow`, or a pattern that matches all commands
- an `output_schema` that is not closed, above 100000 bytes, with a property named `tool_calls` or a
  property name that an output reference cannot name, or beside another form of named outputs
- a secret reference in `prompt` or `system`
- a `secrets` list on an agent node ([Spec 103](103-untrusted-steps.md#the-key))

These cases fail the attempt at run time:

- an unknown field, a duplicate field or a schema mismatch in the result
- no `structured_output` in the result of a step with `output_schema`
- the limit `max_tool_iterations` reached before an answer
- a tool bridge that the CLI did not reach (`bridge_unavailable`)
- an MCP gateway that the CLI did not reach (`gateway_unavailable`)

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
server, so the step needs no connection. RFC 026 counts `search` as a write tool, so the step lists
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

A step with an MCP server that needs a token. `tracker` is an `mcp` connection of the project. The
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

A check of the typed result and of `tool_calls`. The step reads them in the forms of [Spec
104](104-agent-output.md#the-two-allowed-forms):

```yaml
  - id: check
    depends: [review]
    untrusted: false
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
field 'with.provider': the provider "anthropic" is a chat provider, and agent.run runs a CLI provider; use chat.completion to call a model API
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

Black-box tests go in `conformance/spec091_agent_node/`. No test is there yet. The tests run a fake
`claude` executable that prints canned `stream-json` lines and records its arguments. For the tool
bridge, the fake runs a small MCP client that reads the MCP config and calls the bridge. A local
OpenAI-compatible model API serves the test of `chat.completion`. Each project has a model
connection that the fixtures name. Its model API is a stub that the fake `claude` never calls. No
test needs an external service or the user ID 0.

## Not covered by this spec

- Untrusted values in the data of a step. [Spec 104](104-agent-output.md) checks the references to
  agent data, not the data.
- Refinement loops between agents and gates: the graph features above define them.

## Open items

Each item has a default. The default applies until the owner decides.

| Item | Default |
| --- | --- |
| `--strict-mcp-config` works with a `--mcp-config` file that has no server. | Dagu always passes both flags. |
| The CLI finds skills in a folder that `--add-dir` adds, with the bare mode off. | Measured with Claude Code 2.1.311: it finds them. Mount as in [Skills](#skills). |
| `--tools ""` also removes the tool `Skill`. | Dagu adds `Skill` to `--tools` and `--allowedTools` when it mounts a skill. The CLI then lists `Skill` in its tools and calls it. |
| The `type` of a server of the MCP config, and the status of a reached server in `system/init`. | `http` and `connected`. Measured with Claude Code 2.1.311: the event lists each server with the status `connected`. |
| Commands that `dontAsk` runs with no rule (the read-only command set). | Accepted. |
| The way that the CLI matches a `shell` pattern with a shell operator. | Write patterns with no operator. |
| The result texts of a rate limit and of a rejected key, and the exit codes of the CLI. | As in [Failure kinds](#failure-kinds). |
| Whether `agent.run` and `harness.run` become one action. Open in [Spec 093](093-model-connections.md#status). | `agent.run` stays an action of its own, with the keys of this spec. |
| A human checkpoint after `auth_required`. A step needs a way to enter `waiting` before it ends. | The step fails. The idea is a new executor result `waiting`. |
| The place of the stream file. | Next to the stdout log. |
| The match of a command pattern with no final ` *`, and of a command with a group or a control character. | The CLI decides. |
| A property schema with no `type` and no `properties`, such as `{}`, accepts any value, an object with any keys included. | Accepted. The rules of [Typed result](#typed-result) apply to a schema with `type: object`, `properties`, `patternProperties`, `additionalProperties` or `unevaluatedProperties`. A schema with only keywords that restrict an object, such as `required`, is not an object schema. |
| The server name of the MCP gateway and the names of its tools. Spec 095 does not state them. | `dagu_gateway`, with the tool names of [Flags of the claude provider](#flags-of-the-claude-provider). |
