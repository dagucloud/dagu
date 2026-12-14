# Spec 090: Agent Tools

## Status

Partially implemented.

Implemented:

- The key `dags` in the `with` of a `chat.completion` step and in the `llm`
  block, with the key `name` of an entry. The tool name of an entry, the
  limit of 64 characters, and the error of two entries with one tool name
  follow [Tool names](#tool-names). A tool has the description of its DAG,
  or `Run the DAG <name>.`.
- The deprecated list form of `tools` on `chat.completion`, the error of
  the list form beside `dags`, and the warning of `dagu validate`.
- The error of a map in `tools` on `chat.completion`.
- The key `params` of an entry of `dags`: fixed inputs and `from_ai`. For
  now `dagu validate` also rejects a reference to a secret in a fixed input,
  by the name of the secret or of the variable that an env secret reads,
  whole or by a JSON path such as `${TOKEN.key}`, because Dagu does not
  mask the params of a child run.
- The [Limits](#limits) on `chat.completion`: the keys `max_tools` and
  `tool_result_max_bytes` in `with` and in the `llm` block, the
  configuration block `agent_tools`, and the stop at start when
  `DAGU_AGENT_TOOLS` exists. The catalog of DAG tools counts against
  `max_tools`.
- The key `skills` in the `with` of a `chat.completion` step and in the
  `llm` block, the tools `load_skill` and `read_skill_file`, the section
  `Skills` of the system message, and the errors of
  [Skill errors](#skill-errors). For now the DAG that Dagu saves for the run
  holds the name, the description, the hash and the body of each skill, the
  path, the size and the SHA-256 of each text file of `references/` and
  `scripts/`, and the text of each file that `read_skill_file` returns,
  instead of a store of the versions. The limit of 4 MiB of
  [Skill list](#skill-list) bounds this text. A run on a worker and a child
  DAG that runs in the same process use the skills of the DAG of the run, as
  [Skill list](#skill-list) states: neither reads a skills directory. A
  run on a worker that calls a DAG of another file whose steps use skills
  fails when the worker reads that DAG from the coordinator, which sends it
  without its skills.
- The [Record](#record) and the [Skill record](#skill-record) of a
  `chat.completion` step: the source `dag:<name>` of a DAG tool and
  `skills` of `load_skill` and `read_skill_file`, and the name, the
  description and the hash of each skill. A secret value of the run in the
  description of a skill is masked, as in the system message. The tool
  `respond` of [Spec 059](059-chat-completion.md) is not a tool of the
  catalog and has no source.
- The checks of the keys `dags`, `tools` and `skills` of an `agent.run`
  step: the entries of `dags`, the tool map with the category `builtin`, the
  error of the list form of `tools`, and the skills with the errors of
  [Skill errors](#skill-errors). `dagu validate` reports them
  ([Spec 091](091-agent-node.md#status)).
- The runtime of the key `skills` of an `agent.run` step of the provider
  `claude` in a local run: the mount of
  [Spec 091](091-agent-node.md#skills-of-claude). For now the mount reads each skill
  from the skills directory when the attempt starts, and fails when the
  skill no longer has the version that the run names.
- The runtime of the key `skills` of an `agent.run` step of the provider
  `codex` in a local run: the tools `load_skill` and `read_skill_file` of
  the tool bridge of [Spec 091](091-agent-node.md#the-provider-codex), the
  section `Skills` in its system text, and their [Record](#record) with
  the source `skills`. They serve the skills that the DAG of the run holds,
  as for `chat.completion`.
- The runtime of [The builtin category](#the-builtin-category) on a step of
  the provider `claude`: the flags of
  [Spec 091](091-agent-node.md#flags-of-the-claude-provider).
- The runtime of the key `dags` on a step of the provider `claude`: the
  effective catalog of its entries, served by the tool bridge of
  [Spec 091](091-agent-node.md#tool-bridge), and its [Record](#record):
  the tools of the bridge with the source `dag:<name>`.
- The sections of the editor form of a `chat.completion` step in the
  [UI contract](#ui-contract), and the label `MCP` of its MCP servers.
- The built-in tools of the provider of an `agent.run` step in its editor
  form, with the label `Built-in`.
- The skills that the editor offers, as the [UI contract](#ui-contract)
  states.
- The DAG tools of `dags` in the editor form of a `chat.completion` step
  and of an `agent.run` step, with the label `DAG`: a pick of a DAG of the
  DAGs directory, the note of the list form of `tools` and the key `dags`
  that the first add or remove of a DAG tool writes, and the `params` of
  an entry read-only.
- The slots of the canvas beside a step of the main lane, in their places
  for each direction of the graph, and the card of a slot with an entry,
  with the label of each kind of tool.
- The inline entry of [MCP servers](#mcp-servers) on `chat.completion`,
  and on `agent.run` and `harness.run` of `claude`, in a local run and on
  a worker, with its errors of [Errors](#errors). The editor shows an
  inline entry by its place, read-only, with "Edit this in YAML".

Not implemented yet: the store of the versions of a skill; the key
`tool_for`; and the rest of the [UI contract](#ui-contract): the slots of
a handler step. Each change that
implements a part of this spec updates this status.

## Scope

This spec defines:

- the `skills` key of a step
- the use of skills by a step: the system message and the tools `load_skill`
  and `read_skill_file`
- the key `dags` of `chat.completion` and `agent.run`, and the keys `name` and
  `params` of an entry
- the tool map in `with.tools` of `agent.run`
- the inline entry of `mcp_servers`, which names an MCP server in the DAG
  file, and the place of the tools of `mcp_servers` in the catalog
- the limits of the catalog
- tool steps, which a step declares with `tool_for`
- the effective catalog of a step and its record
- the category `builtin` in `with.tools` of `agent.run`

This spec does not define:

- the loop of tool calls. See [Spec 059: Chat Completion Action](059-chat-completion.md).
- the format of a skill, the skill folder and the API of the skills. See
  [Spec 096: Skills](096-skills.md).
- the tool bridge of a CLI agent, the mount of the skills of a CLI agent and
  the other keys of `agent.run`. See [Spec 091: Agent Node](091-agent-node.md).
- the action catalog of an agent DAG. See [Spec 032: Agent DAGs](032-agent-dag.md).
- the approval of a tool call by a person
- MCP servers that Dagu starts as a local process
- the key `mcp_servers` and its entries that name a connection, and the
  MCP gateway. See [Spec 095](095-mcp-servers.md#one-key).
- the model of a step. See [Spec 093](093-model-connections.md#steps).
- remote action packages as tools
- REST, MCP server, authentication or authorization behavior, and Web UI
  behavior other than the [UI contract](#ui-contract)

## Goal

A workflow author gives tools to a model in two places. The key `dags` lists the
DAGs that the model can call. The key `mcp_servers` names the MCP servers, in
the DAG file or through a connection. The author writes each tool one time. A
CLI agent also has its own tools. The author selects them in the category
`builtin` of `tools`. The author gives instructions to the model in skills.

## Related Specs

- [Spec 007: Value Resolution Steps](007-value-resolution-steps.md)
- [Spec 009: Step Reference](009-step-reference.md)
- [Spec 023: Preconditions](023-preconditions.md)
- [Spec 032: Agent DAGs](032-agent-dag.md)
- [Spec 059: Chat Completion Action](059-chat-completion.md)
- [Spec 091: Agent Node](091-agent-node.md)
- [Spec 093: Model Connections](093-model-connections.md)
- [Spec 095: MCP Servers](095-mcp-servers.md)
- [Spec 096: Skills](096-skills.md)
- [Spec 102: Projects](102-projects.md)
- [Spec 104: References to Agent Output](104-agent-output.md)

## Terms

A tool is a function that the model can request. It has a name, a description
and a JSON Schema for its arguments.

The key `dags` is a list of entries. Each entry gives one DAG as a tool. The tool
map is the value of `with.tools`. A category is one key of the tool map. An entry
is one item of `dags`. An inline entry is an item of `mcp_servers` with `url`.

A skill is a folder that holds the instructions of one task. The file `SKILL.md`
of the folder defines the skill. See [Spec 096](096-skills.md).

A tool step is a step that has `tool_for`. It runs only when the model calls it.

The catalog is the list of tools that Dagu offers to the model in one step.

The effective catalog is the catalog after Dagu resolves the parameters and
reads the tools of each MCP server.

## Skills

A skill gives instructions to the model. The model reads the instructions only
when it needs them. This keeps the system message short.

[Spec 096: Skills](096-skills.md) defines the skill folders, the format of
`SKILL.md`, the rules that refuse a skill, the hash and the API.
[Spec 091](091-agent-node.md) defines how the skills reach a CLI agent.
This section defines the `skills` key of a step and the use of a skill by a
`chat.completion` step.

### Skill files

A step reads its skills from the skills directory of its project, as
[Spec 096](096-skills.md#terms) states: the directory `skills` at the top of
the DAG directory of the project. A library DAG reads the skills of the project
that runs it. Dagu reads no other directory for skills: not a `skills`
directory next to the DAG file or in a parent directory.

The folder `skills/<name>/` defines the skill `<name>`. A skill that does not
follow the format of Spec 096 is refused: Dagu never loads it.

A skill is local. Dagu does not fetch a skill from a remote source. Dagu does
not run a script of a skill. Dagu does not follow a reference to another skill.

### Skill list

The `skills` key is a list of skill names. Each item is a string. An object
item is a validation error. A value that is not a list gives the same error on
both actions: `skills must be a list of skill names`. An empty list is valid.
The key is valid in the `with` of a `chat.completion` step, in the `with` of an
`agent.run` step, and in the `llm` block. In the `llm` of another action, such
as `browser.run`, it is a validation error. A step names at most 20 skills. Dagu
counts the names before it reads a folder. A name that occurs twice counts
once. The catalog of the skills is the lines `- <name>: <description>`. Its
estimate is at most 2000 tokens: the size in bytes divided by 3.7, as for the
body in [Spec 096](096-skills.md#the-rules). The text of the skills of a step
is at most 4194304 bytes (4 MiB): the bodies, and the files that
`read_skill_file` returns.

Dagu reads the skill folders when it loads the DAG. The DAG that Dagu saves for
the run names each skill by its name and its hash, the version of
[Spec 096](096-skills.md#the-hash), and holds no file of a skill. Each attempt
of the run, on any host, uses that version. Dagu stores the files of a version
once, however many runs name it, and keeps them at least as long as a stored
run names the version. A DAG with no `skills` key does not read the skills
directory.

### Use at run time

Each skill of the list is loadable. Dagu adds the tool `load_skill` to
the catalog when the list is not empty. This applies to `chat.completion`,
and to an `agent.run` step whose provider serves skills through tools.
[Spec 091](091-agent-node.md#skills) defines the skills of an `agent.run`
step, and states for each agent provider whether the step has these tools.

The tool `load_skill` has one input, `name`. The schema of `name` lists the
names of the skills. The tool returns the body of the skill. Dagu limits the
result with the limit `tool_result_max_bytes`. A name outside the schema gives
an error result to the model.

When a skill has a text file in `references/` or `scripts/`, Dagu adds the
tool `read_skill_file` too. It has two inputs, `name` and `path`. It returns
the text of one such file of the version that the run names. The file
`.gitkeep` is not such a file. Any other path, and a file that Spec 096 marks
`file-too-large-to-read`, give an error result to the model. The path is
the path of the file in the skill folder, with `/` separators, as the result
of `load_skill` lists it; another spelling gives an error result. Dagu limits
the result with the limit `tool_result_max_bytes`.

The result of `load_skill` lists the files that `read_skill_file` returns,
at most 100. When a skill has more, the result gives the number of the files
that it does not list.

Dagu adds the section `Skills` to the first system message of each request. It
puts a system message first when the request has none. The section lists each
skill as `- <name>: <description>`. It tells the model to call `load_skill`
with a name. The session record of the step does not hold this section.

A step with no skill gets no section, and no tool `load_skill` or
`read_skill_file`.

The tools `load_skill` and `read_skill_file` take places in the catalog. They
count against `max_tools`. On a step that has the tool `load_skill`, a DAG tool
or a tool step with the name `load_skill` or `read_skill_file` is a validation
error.

Dagu does not evaluate value references in the body of a skill.

### Skill record

The record of the catalog shows `load_skill` and `read_skill_file`, when the
step has them, as tools with the source `skills`.

Dagu also saves the skills of the step with the session record. For each skill,
the record has the name, the description and the hash. The record has no body.

### Skill errors

`dagu validate` rejects these cases. It exits with a nonzero code. The error
names the skill, the file and the rule.

- a skill that does not exist
- a skill that breaks a rule of the format. See [Spec 096](096-skills.md).
- more than 20 skills in one step, a catalog above 2000 tokens, or more than
  4 MiB of skill text in one step. The error gives the number and the limit.
- an item of `skills` that is not a string

## The key dags

`with.dags` of a `chat.completion` step or of an `agent.run` step is a list. The
key is also valid in the `llm` block of a DAG. Each entry gives one DAG as a
tool. An entry has these keys.

| Key | Type | Rule |
| --- | --- | --- |
| `name` | string | Required. The name of a DAG. |
| `params` | map | Optional. See [params](#params). |

An unknown key in an entry, or a value that is not a list, is a validation error.
The error gives the path of the key. An empty list is valid.

To offer an action to a model, write a DAG with one step that runs the action.
Then list the DAG in `dags`. The inputs of the action are the params of the DAG.
On an `agent.run` step, the DAG reads an input that the model sets only in the
forms of [Spec 104](104-agent-output.md#the-two-allowed-forms).

The DAG is a DAG of the DAGs directory, or a DAG of the same file. A DAG that
Dagu cannot find fails the step when it starts. The error names the DAG. The
tool takes its schema from the declared
parameters of the DAG, as in Spec 059. The tool description is the
description of the DAG. For a DAG with no description, the tool description is
`Run the DAG <name>.`

A call runs the DAG as a child run, as
[Spec 059](059-chat-completion.md#tool-calling) states for a DAG of the list
form. The fixed inputs of the entry join the arguments of the model in the
params of the child run.

A tool DAG must not evaluate text that the model sets.
[Spec 059](059-chat-completion.md#tool-calling) states the check of a
`chat.completion` step. [Spec 104](104-agent-output.md#when-dagu-checks)
states the check of an `agent.run` step: an input that the model sets is
agent data.

### params

`params` is a map from an input name to a value. It is valid on an entry of
`dags`.

A value is fixed, unless it is an object with the key `from_ai`. That object
has no other key; an object deeper in a fixed value is fixed data, whatever
its keys.
Dagu resolves a fixed value when it builds the catalog. The schema that the
model sees does not contain a fixed input. A model argument that names a
fixed input gives an error result, as for each input that the schema does not
show.

`from_ai: true` leaves the input to the model. `from_ai` can instead be an
object with the key `description`. That text replaces the description of the
input in the schema that the model sees.

An input that `params` does not name stays open for the model. A `params` key
that the schema does not declare fails the step when it starts.

## The tool map

`with.tools` of an `agent.run` step is a map. It has a closed schema. Each key
is a category.

| Category | Type | Entries |
| --- | --- | --- |
| `builtin` | object | The built-in tools of the CLI agent. See [The builtin category](#the-builtin-category). |

An unknown category, an unknown key in an entry, or a duplicate key is a
validation error. The error gives the path of the key. A string in place of
the map is a validation error. A list is valid only in the deprecated list form:
see [The list form of tools](#the-list-form-of-tools-deprecated).

On a `chat.completion` step, `tools` takes only the list form. A map there is a
validation error. The CLI agent of `agent.run` gets the tools of `dags` through
the tool bridge of [Spec 091](091-agent-node.md#tool-bridge).

### The list form of tools (deprecated)

The list form of `tools` is deprecated. Use the key `dags`.

`tools` can be a list of DAG names. This is the form of `tools` of
[Spec 059](059-chat-completion.md). It stays valid in `with.tools` and in the
`llm` block of the DAG. It is not valid on an `agent.run` step: there, a list
is a validation error that names the key `dags`.

- Each name is an entry of `dags` with no `params`. The list
  `[lookup, refund]` is the same as `dags: [{name: lookup}, {name: refund}]`.
- The tool name is the name of the DAG that Dagu loads. If this DAG has no name,
  the tool name is the name in the list. The key `dags` gives the tool name from
  the key `name`.
- An item that is not the name of a DAG is a validation error. The error gives
  the path of the item.
- `tools` has one form. Do not put a map in a list.
- The list form and the key `dags` in the same step are a validation error. Use
  one of them.
- `dagu validate` accepts the list form and exits with code 0. It prints the
  warning of a deprecated construct of
  [Spec 002](002-yaml-schema.md#command):
  `Step "<step>": the list form of tools is deprecated. Use dags.` In the `llm`
  block, the construct is named `DAG` in place of `Step "<step>"`.

## MCP servers

A step names each MCP server in `mcp_servers`, as
[Spec 095](095-mcp-servers.md#one-key) states. An entry names a connection with
`connection`, or names the server in the DAG file with `url`: an inline entry.
An inline entry needs no connection, so the DAG file alone runs the step.
`with.tools` has no category for MCP servers.

An inline entry has these keys.

| Key | Type | Rule |
| --- | --- | --- |
| `name` | string | Required. Follows the rule of a connection name in [Spec 107](107-connections.md#names). |
| `url` | string | Required. The scheme MUST be `http` or `https`. No user information: a credential goes in `headers`. |
| `headers` | map | Optional. String values. A name and a value follow the rules of a header of a static connection in [Spec 095](095-mcp-servers.md#static-credentials). |
| `tools` | list | Optional. As for an entry that names a connection. |
| `unattended` | list | Optional. As for an entry that names a connection. |

An entry has `connection` or `url`, never both. Two inline entries with the
same `name`, an inline entry whose `name` is the connection of another entry,
and the name `dagu`, which belongs to the tool bridge of Spec 091, are
validation errors.

Dagu resolves `url` and the `headers` values when the step starts. A value can
hold a value reference, such as a secret that the step gets
([Spec 103](103-agent-sandbox.md#step-secrets)). Each reference is
replaced by its value once, by lookup alone: a value that a reference
brings in is used as it is, even when it holds text such as `${NAME}`, no
command runs, and no variable of the host process is read. A reference
with no value, such as a missing variable or a JSON path such as
`${CREDS.token}` that selects nothing, fails the step, and the error names
the reference. Dagu does not write a resolved value in a log or in a
record.

A credential belongs in a secret. Dagu stores the DAG as written, so a
literal value of `url` or `headers` is stored and shown with the DAG, as a
literal value of `env` is.

On a step that runs a CLI, `agent.run` or `harness.run`, the `url` and the
`headers` values MUST NOT refer to a secret, by its name or by the variable
that an `env` secret reads, because the CLI would hold the value. A server
that needs a key takes an `mcp` connection there. `dagu validate` refuses a
reference to a secret that the DAG declares, and the step fails when it
starts, before the CLI starts, when a value holds any secret of the step,
such as one of a runtime profile or one that a variable passes on. On a `chat.completion` step, the
values can refer to a secret that the step gets.

The [MCP gateway](095-mcp-servers.md#mcp-gateway) of Spec 095 serves an
inline entry, in the process of the step, also on a worker. It sends the
header values only to `url`, follows no redirect, and removes the values,
each secret value of the step that they hold, also through a variable set
to a secret, whatever its length, and `url` past its host, from what the server returns, as for a static connection, so the agent never sees
them. RFC 026 counts each tool of an
inline entry as a write tool, as for a static connection. The gateway lists
the tools when the step starts. A
failed listing, or one of more than 1,000 tools or 1,000 pages, fails the step,
as for a tool catalog of [Spec 107](107-connections.md#tool-catalog).

On a `chat.completion` step, the tools that the gateway offers join the
catalog. [Spec 095](095-mcp-servers.md#tool-names) gives their tool names, with
the `name` of an inline entry in place of a connection. Each one takes part in the check of
[Tool names](#tool-names) and counts against `max_tools`.

On an `agent.run` step, the CLI agent reaches every server of `mcp_servers`
through the gateway, as Spec 095 states.

## Tool names

Dagu computes the tool name of an entry of `dags` from its `name`. It replaces
each character outside `[A-Za-z0-9_-]` with `_`. The DAG `ops.notify` gives the
tool `ops_notify`. An author cannot give another tool name.

A tool name MUST NOT be longer than 64 characters. A longer name is a
validation error.

Two entries of `dags` that give the same tool name are a validation error. The
error names the two entries by their paths, such as `llm.dags[0]` and
`llm.dags[1]`. Two entries with the same `name` are the same error. For this
check, a tool step counts as an entry of `dags` of each of its targets.

The tool names of `mcp_servers` are known when the step starts. A name that
another tool of the catalog has fails the step. The error names the two
sources.

On a step that has the tool `load_skill`, the names `load_skill` and
`read_skill_file` are a validation error.

The name `respond` is a validation error when the step has `output_schema`.

## Tool steps

`tool_for` is a list of step references. See [Spec 009](009-step-reference.md).
It is valid only in a DAG of `type: graph`. Each target MUST be a
`chat.completion` step. A tool step serves each of its targets.

The plan never schedules a tool step. It runs only when a model calls it.

`depends` of a tool step lists the steps whose outputs the tool step reads.
Each target step also waits for these steps. A dependency that depends on
a target is a cycle and a validation error.

A step MUST NOT depend on a tool step. A tool step MUST NOT have `router`.

Dagu evaluates the `preconditions` of a tool step when it builds the catalog.
Dagu does not offer a tool step that has an unmet precondition.

A tool step is a tool of the catalog of each target. It takes part in the
check of [Tool names](#tool-names) and counts against `max_tools`.

The tool name comes from the `id` of the step, or its `name` when there is no
`id`. The character rule and the length rule of [Tool names](#tool-names)
apply. Dagu does not truncate the name or add a suffix. The tool description is the
`description` of the step. When the step has none, it is the description of
its custom action. Otherwise it is a generated sentence that names the step.

The schema is as follows.

- For a step that runs a custom action, it is the `input_schema` of the
  action. Inputs that the `with` of the step supplies are not in it.
- For a step that runs `dag.run`, it is derived as in
  [Spec 032](032-agent-dag.md).
- For any other step, the tool has no arguments.

A tool step must not evaluate text that the model sets: an input of this
schema. The target step fails when it starts if the template of the custom
action puts such an input into a command, a script, a precondition or an
`eval`. An env entry of the template whose value holds such an input counts
as an input, as in [Spec 059](059-chat-completion.md#tool-calling). The child DAG of a `dag.run` tool step gets the check of a tool DAG in
[Spec 059](059-chat-completion.md#tool-calling).

A call resets the step and runs it. One call is one run, the retries and
repeats of the step included. Calls to one tool step run one at a time,
from one target or from several: a call made while the step runs waits for
that run to end. One tool step runs at most 5 times in one DAG run, across all
its targets. A later call is refused as a tool error.

The result for the model has the status, the declared outputs, and a tail of
stdout and stderr. Dagu limits the result to `tool_result_max_bytes` bytes. A
truncated result stays valid UTF-8.

A failed tool step is an observation for the model. It does not fail the DAG
run by itself. When the target steps succeed and a tool step stays failed, the
DAG run ends `partially succeeded`.

A tool step that the model never called, or that Dagu did not offer, ends
`skipped`.

## Limits

| Limit | Default | Rule |
| --- | --- | --- |
| `max_tools` | 64 | At least 1. Limits the effective catalog. |
| `tool_result_max_bytes` | 524288 | At least 0. Limits one tool result sent to the model. 0 means no limit. |

The keys `agent_tools.max_tools` and `agent_tools.tool_result_max_bytes` of the Dagu
configuration set these limits for each step of the process. A
`chat.completion` step can also set `max_tools` and `tool_result_max_bytes` in
its `with` or in the `llm` block. A value on the step wins for that step. An
`agent.run` step has no key for these limits: the keys of the configuration
apply to the catalog of its tool bridge. A value outside the range is a validation error, or an error at the start of Dagu for a
key of the configuration.

The block `agent_tools` is file only. If the variable `DAGU_AGENT_TOOLS` exists in the environment,
Dagu stops at start. The error names the variable and the key, and never shows the value:

```text
config: the environment variable DAGU_AGENT_TOOLS is not read: set the block agent_tools in the configuration file
```

The limit of the connection, of `tools/list` and of a call of an inline entry
is 30 seconds. It is fixed.

## The effective catalog

Dagu builds the effective catalog when the step starts. It does these actions
in order:

1. Take the entries of `dags`, then the tool steps that serve the step, then
   the servers of `mcp_servers`, each in the order that the author wrote them.
   Then take `load_skill` and `read_skill_file`, when the step has them.
2. Resolve `params`, and the `url` and `headers` of each inline entry. Drop
   each tool step that has an unmet precondition.
3. Read the tools of each server of `mcp_servers`.
4. Compute the tool names and check them.
5. Check the number of tools.

The catalog has at most `max_tools` tools. A larger catalog fails the step. The
error gives the number and the limit.

Dagu offers the same catalog on each request of the step. It does not build
the catalog again during the step.

A call to a name outside the catalog gets the result `tool "<name>" not found`.
The loop continues, as in [Spec 059](059-chat-completion.md).

### Record

Dagu saves the effective catalog with the session record of the step. For
each tool, the record has the name, the description, the schema and the
source. The source is one of `dag:<name>`, `step:<tool name>`, `mcp:<name>` or
`skills`. For `mcp`, `<name>` is the connection or the `name` of an inline
entry.

The record of an `agent.run` step holds the tools of its tool bridge: the
entries of `dags`, and `load_skill` and `read_skill_file` when the bridge
serves them. The CLI lists the tools of `mcp_servers` through the
gateway, so the record does not hold them.

The record has no header values and no fixed input values.

## The builtin category

The category `builtin` of `with.tools` of an `agent.run` step selects the
built-in tools of the CLI agent. It is valid on `agent.run` only. The CLI agent
runs these tools itself. The key `dags` reaches the CLI agent through the tool
bridge. The servers of `mcp_servers` reach it through the gateway of
[Spec 095](095-mcp-servers.md#one-key).

The keys of `builtin` are `read`, `write`, `edit`, `search` and `shell`. Any
other key is a validation error. Each agent provider of
[Spec 091](091-agent-node.md#built-in-tools) states which of these keys it has.
A key that the provider of the step does not have is a validation error. The
value of the first four is `true`. The value of `shell` is an object with
`allow` (a non-empty list of command patterns) and `deny` (a list of command
patterns).

A command pattern is a command prefix. A final ` *` means any arguments. The
pattern `git diff *` matches `git diff --stat`. A pattern that is `*` or empty
is a validation error. The value `shell: true` is a validation error.

Dagu passes each tool and each pattern to the CLI. The CLI decides if a command
matches a pattern. Write a pattern with no shell operator. A `deny` pattern wins
over an `allow` pattern.

[Spec 091](091-agent-node.md) defines the flags of the provider `claude` that
Dagu builds from this category.

## Custom actions that wrap a chat step

A custom action template MAY be a `chat.completion` step with `dags` or `tools`.
Dagu evaluates its tools in the same way as for a direct step.

## UI contract

The editor shows three kinds of tool: a DAG tool, an MCP server and a built-in
tool. Each kind has one label: `DAG`, `MCP` or `Built-in`. Each place of the
editor that shows a tool uses the same label for its kind. A chat step takes
DAG tools and MCP servers. An agent step takes DAG tools, MCP servers and the
built-in tools of its provider. The run view shows the tools of a step
read-only, as the DAG of the run defines them. It shows no count of calls for
each tool in this version.

The canvas draws the slots of [Spec 091](091-agent-node.md#ui-contract) beside
a `chat.completion` node and an `agent.run` node. A `harness.run` node has no
slots. In a graph from top to bottom, the Model slot sits to the left of the
node, and the Skills slot, then the Tools slot, sit to the right. In a graph
from left to right, the Model slot sits above the node, and the Skills slot,
then the Tools slot, sit below.

The editor form of a `chat.completion` step has the sections of an agent node
([Spec 091](091-agent-node.md#ui-contract)), and an Options section. Its
Prompt section has the keys `prompt` and `messages`. Its Tools section shows
the DAG tools of `dags` and the servers of `mcp_servers`. Its Limits section
has the keys `max_tools`, `tool_result_max_bytes` and `max_tool_iterations`.
Its Options section has the sampling keys `temperature`, `top_p` and
`max_tokens`.

The editor shows a note on a step with the list form of `tools`. It writes the
key `dags` when the author first adds or removes a DAG tool.

The editor shows the `params` of an entry of `dags` read-only, with the action
"Edit this in YAML". The form does not edit `params` until D03 (#4189) decides
`from_ai` on `agent.run`.

The editor offers the skills that the API of
[Spec 096](096-skills.md#the-api) lists. A pick writes the name in
`with.skills`. A skill with an error is shown as not usable, with the reason
of the server.

## Errors

`dagu validate` rejects these cases. It exits with a nonzero code. The error
gives the path of the key.

- an unknown category, an unknown key or a duplicate key in the tool map, in
  an entry or in an inline entry. The error names the key, as
  [Spec 002](002-yaml-schema.md#command) states.
- a value of `tools` that is neither a map nor a list of DAG names
- a value of `dags` that is not a list, or a value of `builtin` that is not
  an object
- an item of the deprecated list form of `tools` that is not the name of a DAG
- an entry with no `name`, or an inline entry with no `name` or no `url`
- an input of `params` with `from_ai` and another key. The error names the
  input and the other key.
- an entry of `mcp_servers` with both `connection` and `url`
- two entries or tool steps that give the same tool name, a tool name above
  64 characters, two inline entries with the same `name`, or an inline entry
  whose `name` is the connection of another entry
- a tool map on a `chat.completion` step
- an inline entry named `dagu`
- an inline entry on an `agent.run` or `harness.run` step whose `url` or
  `headers` refer to a secret. The error tells to use an `mcp` connection.
- a skill that does not exist, or a skill that breaks the format. See [Skill errors](#skill-errors).
- the list form of `tools` on an `agent.run` step
- the list form of `tools` and the key `dags` in the same step
- a `shell` entry of `builtin` with no `allow`, or a pattern that matches all
  commands
- a `builtin` category that selects no tool, a value of `read`, `write`,
  `edit` or `search` other than `true`, or a value of `shell` that is not an
  object
- a `max_tools` below 1, or a negative `tool_result_max_bytes`
- `tool_for` outside a graph DAG, or with a target that is not `chat.completion`
- a step that depends on a tool step
- a cycle that `tool_for` and `depends` make

These cases fail the step at run time.

- a DAG of an entry of `dags` that Dagu cannot find
- a `params` key that the schema does not declare
- a tool DAG or a tool step that evaluates text that the model sets
- an inline entry whose `url` or `headers` value holds a reference with no
  value. The error names the reference.
- an inline entry on an `agent.run` or `harness.run` step whose `url` or
  `headers` take a value from a secret
- an inline entry whose `url` is not `http` or `https`, or has user
  information, once resolved, or whose resolved header value breaks the rules
  of a header value. The error about `url` holds no part of it.
- a tool in `tools` of an inline entry that the server does not list
- an inline entry whose server lists more than 1,000 tools or 1,000 pages
- a failed connection to an MCP server during the build of the catalog
- a failure of an entry that names a connection. See
  [Spec 095](095-mcp-servers.md#errors).
- a tool name of `mcp_servers` that another tool has
- a catalog of more than `max_tools` tools

## Examples

A skill, `skills/refund-policy/SKILL.md`:

```markdown
---
name: refund-policy
description: Rules for a refund
---
# Refund policy

Refund an order in 30 days. Ask a manager for a larger amount.
```

A step that uses the skill:

```yaml
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Refund 12 euros for c-42
      skills:
        - refund-policy
      dags:
        - name: refund
```

The model sees the DAG tool `refund` and the tool `load_skill`.

A DAG with the key `dags`, an inline MCP server and fixed inputs:

```yaml
type: graph
params:
  - CUSTOMER_ID
  - MCP_URL
steps:
  - id: triage
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Handle the new ticket.
      dags:
        - name: refund
          params:
            CUSTOMER_ID: ${CUSTOMER_ID}
            AMOUNT:
              from_ai:
                description: Amount to refund, in euros
        - name: ops_notify
          params:
            text: { from_ai: { description: Message to post } }
      mcp_servers:
        - name: docs
          url: ${MCP_URL}
          tools: [search]
          unattended: [search]
---
name: ops_notify
description: Post a message on the ops channel
params:
  - text
steps:
  - action: log.write
    with:
      message: ${text}
```

The model sees the tools `refund`, `ops_notify` and `docs__search`. The DAG
`ops_notify` wraps the action `log.write`. The DAG file names the server, so
it needs no connection. RFC 026 counts `search` as a write tool, so the step
lists it in `unattended` to call it without a person.

A tool entry with an unknown key fails validation. An entry has a closed schema:

```yaml
dags:
  - name: refund
    retries: 3
```

```text
llm.dags[0]: unknown field "retries".
```

An unknown key of the tool map, of an entry, of an inline entry, of `builtin`,
of `shell` or of `from_ai` gives the same error, in the form of
[Spec 002](002-yaml-schema.md#command). The error names the field and the key,
and never the value.

A duplicate tool name fails validation:

```yaml
dags:
  - name: ops_notify
  - name: ops.notify
```

```text
field 'llm.dags[1]': tool name "ops_notify" is also the tool name of llm.dags[0] (value: ops.notify)
```

The path of a key starts with `llm` on a `chat.completion` step, and with `with`
on an `agent.run` step. The paths in these examples are the paths of a
`chat.completion` step.

A tool step:

```yaml
type: graph
steps:
  - id: discover
    run: ./discover.sh
    output: BASE_URL

  - id: lookup
    depends: discover
    tool_for: [triage]
    description: Search the knowledge base
    action: http.request
    with:
      url: ${BASE_URL}/search

  - id: triage
    depends: discover
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Answer the question with the knowledge base.
```

## Conformance

The binary-level tests are in `conformance/spec090_agent_tools/`. They cover
part of the implemented behavior on `chat.completion` steps. The table lists
what each test proves. They use a local OpenAI-compatible endpoint and need no
external service. The tests of [Spec 091](091-agent-node.md) will cover the
keys `dags` and `tools` of `agent.run` and its tool bridge.

| Test | Proves |
| --- | --- |
| `TestDAGWithoutDescriptionGetsADefault` | A DAG with no description is offered with the description `Run the DAG <name>.` |
| `TestFixedInputIsHiddenAndApplied` | A fixed input of `params` is absent from the schema that the model sees and reaches the child run. A `from_ai` description replaces the description of the input. |
| `TestModelArgumentForAFixedInputIsAnErrorResult` | A model argument that names a fixed input gives an error result, and no child run gets the value of the model. |
| `TestValidateRejectsBadToolEntries` | `dagu validate` rejects a tool map on `chat.completion`, an item of the list form that is not a DAG name, the list form beside `dags`, an unknown key of an entry and an entry with no `name`, with the path of the key. |
| `TestValidateRejectsAKeyBesideFromAI` | `dagu validate` rejects an input of `params` with `from_ai` and another key, with the path of the input and the other key, and without the value. |
| `TestValidateAcceptsTheDeprecatedToolsList` | `dagu validate` accepts the list form of `tools` with exit code 0 and prints the deprecation warning. |
| `TestValidateRejectsBadToolNames` | Two entries with one tool name, also after the character rule, and a tool name above 64 characters are validation errors that name the paths. |
| `TestMaxToolsFailsTheStep` | A catalog above `max_tools` fails the step with the number and the limit, and the model gets no request. |
| `TestConfigMaxToolsAppliesToEachStep` | `agent_tools.max_tools` of the configuration limits a step with no limit, and the value of the step wins. |
| `TestToolResultIsCutAtTheLimit` | A tool result above `tool_result_max_bytes` is cut to the limit, keeps its head and splits no character. |
| `TestValidateRejectsLimitsOutOfRange` | `dagu validate` rejects a `max_tools` below 1 and a negative `tool_result_max_bytes`. |
| `TestAgentToolsConfigIsClosedAndStrict` | An unknown key, a duplicate key, a wrong type and a value out of range in `agent_tools` stop Dagu, and a string value is shown by its kind only. |
| `TestAgentToolsConfigIsFileOnly` | `DAGU_AGENT_TOOLS` stops Dagu without showing its value, and the variables of the keys set nothing. |
| `TestConfigValuesPrintTheAgentToolsLimits` | `dagu config --values` prints each key of `agent_tools` with its value and its source. |
| `TestSkillsSectionAndLoadSkillTool` | A step with skills gets the section `Skills` in the system message and the tool `load_skill`, whose schema lists the names. The section holds no body. |
| `TestLoadSkillReturnsTheBodyOnEachCall` | `load_skill` returns the body of the skill on each call. |
| `TestReadSkillFile` | `read_skill_file` returns the text of a file of `references/`, and a path outside the files of the skill gives an error result with no text of the other file. |
| `TestLoadSkillCountsAgainstMaxTools` | `load_skill` counts against `max_tools`. |
| `TestValidateRejectsBadSkills` | `dagu validate` rejects a missing skill, a skill that breaks a rule of Spec 096, an item that is not a name, and a DAG tool named `load_skill`, with the item, the skill and the rule. |
| `TestSkillsNextToTheDAGFileAreNotRead` | A folder `skills` next to the DAG file is not read: only the folder `skills` of the DAGs directory is. |
| `TestValidateRejectsSkillTextAboveTheLimit` | `dagu validate` rejects a step with more than 4 MiB of skill text, in one skill or in several that each fit below it, with the number and the limit. |
| `TestDispatchedRunUsesTheSkillsOfTheRun` | A run on a worker with no skills directory uses the skills of the DAG of the run. The step messages API returns the source of each tool and the name, the description and the hash of each skill. |
| `TestValidateRejectsASecretInAFixedInput` | `dagu validate` rejects a reference to a secret in a fixed input: on `chat.completion` by the name of the secret, by the variable that an env secret reads, and by a JSON path into the secret; on `agent.run` by a JSON path into the secret. |
| `TestSkillRecordMasksASecretInTheDescription` | A secret value of the run in the description of a skill is masked in the record of the step and in the system message. |
