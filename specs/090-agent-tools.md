# Spec 090: Agent Tools

An AI step can give its model tools to call, such as DAGs and the tools of MCP servers. It can also
give the model skills: instructions that the model reads when it needs them. This spec defines the
keys that list both.

## Scope

This spec defines:

- the key `dags`, which offers DAGs as tools
- the key `tools`, which turns on the tools that a coding agent has itself
- the entry of `mcp_servers` that names an MCP server by its URL
- the key `tool_for`, which makes a step of the DAG a tool
- the key `skills`, and how the model reads a skill
- the names, the limits and the record of the tools of a step
- how the editor shows tools and skills

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `chat.completion`, and what happens in a call of a DAG tool | [Spec 059](059-chat-completion.md#tool-calling) |
| `agent.run`, and the tools and skills that each agent supports | [Spec 091](091-agent-node.md) |
| `harness.run`, which has its own rules for skills | [Spec 067](067-harness.md#skills) |
| DAGs with `type: agent`, whose steps are the tools of the agent | [Spec 032](032-agent-dag.md) |
| The key `mcp_servers`, and the MCP gateway | [Spec 095](095-mcp-servers.md) |
| The files, the format and the API of skills | [Spec 096](096-skills.md) |
| The tool `ask_user`, with which a model asks a person | [Spec 114](114-agent-conversations.md#steps-that-ask-the-person) |

## Goal

The workflow author lists what a model can use. The model decides when to use it.

In this example, a model handles a support ticket:

```yaml
params:
  - CUSTOMER_ID
steps:
  - id: triage
    action: chat.completion
    with:
      connection: local-llm
      model: local-model
      prompt: Handle the new ticket of the customer.
      dags:
        - name: refund
          params:
            CUSTOMER_ID: ${params.CUSTOMER_ID}
            AMOUNT:
              from_ai:
                description: Amount to refund, in euros
      mcp_servers:
        - name: docs
          url: https://docs.example.com/mcp
          tools: [search]
          unattended: [search]
      skills:
        - refund-policy
---
name: refund
description: Refund an order of a customer.
params:
  - CUSTOMER_ID
  - AMOUNT
steps:
  - run: ./refund.sh "$CUSTOMER_ID" "$AMOUNT"
    output: RESULT
```

The model gets three tools:

- `refund` runs the DAG `refund`. The model chooses `AMOUNT`. The workflow fixes `CUSTOMER_ID`, which
  the model does not see.
- `docs__search` is the tool `search` of the MCP server `docs`. The key `unattended` allows it to run
  although no person approves the call.
- `load_skill` returns the instructions of the skill `refund-policy`.

## Terms

- **DAG**: a workflow, written in YAML. One file can hold several DAGs.
- **Child run**: a run of a DAG that a step of another run starts.
- **AI step**: a `chat.completion` step, which sends a prompt to a model, or an `agent.run` step, which
  gives a task to a coding agent.
- **Agent CLI**: a coding agent that runs as a command-line program, such as Claude Code.
- **Model**: the AI model that calls the tools. In an `agent.run` step, it is the model of the agent.
- **Tool**: a function that the model can call. It has a name, a description and a schema that defines
  its inputs.
- **Catalog**, or effective catalog: the list of tools that Dagu offers the model of one step.
- **Error result**: the answer to a tool call that failed. The model reads the error, and the step goes
  on.
- **Connection**: a service that Dagu stores under a name, with its credential. A model connection, such
  as `local-llm` in the example, gives access to a model. An MCP connection gives access to an MCP
  server.
- **MCP server**: a program that offers tools through the Model Context Protocol.
- **Tool bridge**: the MCP server through which Dagu gives its own tools to an agent CLI
  ([Spec 091](091-agent-node.md#tool-bridge)).
- **Skill**: a folder with instructions for one kind of task. Its main file is `SKILL.md`.
- **Validation error**: a mistake in a DAG that `dagu validate` reports, with a nonzero exit code. A DAG
  with such a mistake does not run.
- **Namespace**: a part of a Dagu server with its own DAGs and skills
  ([Spec 102](102-namespaces.md)).
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.

## Where to write the keys

| Key | `with` of `chat.completion` | `with` of `agent.run` | `llm` block of the DAG |
| --- | --- | --- | --- |
| `dags` | Yes | Yes | Yes |
| `mcp_servers` | Yes | Yes | No |
| `skills` | Yes | Yes | Yes |
| `tools` | Only the [old list form](#the-old-list-form-of-tools) | The tools of the agent CLI | Only the old list form |
| `max_tools`, `tool_result_max_bytes` | Yes | No | Yes |

The key `tool_for` is different. It belongs to the step that becomes a tool. See
[Tool steps](#tool-steps).

**The `llm` block.** This block of a DAG holds common settings of its `chat.completion` steps. The keys
in it apply to each step that has only `prompt` or `messages` in `with`. A step with any other key there
gets no tool, skill or limit from the block. An `agent.run` step never does.

An action such as `browser.run` can have an `llm` block of its own. `skills` in it is a validation error.

**Custom actions.** The template of a custom action can be a `chat.completion` step with these keys.
They work there as on any step.

An unknown key, a repeated key or a value of the wrong type is a validation error.

## The key `dags`

`dags` lists the DAGs that the model can call. Each entry offers one DAG as a tool:

| Key | Type | Meaning |
| --- | --- | --- |
| `name` | string | Required. The name of the DAG. |
| `params` | map | Who sets each input of the DAG. See [params](#params). |

Dagu looks for the DAG in the same file first, and then in the DAGs directory. When it finds none, the
step fails at its start, and the error names the DAG.

The model learns what the tool does from the DAG:

- The description of the tool is the `description` of the DAG. For a DAG with none, it is
  `Run the DAG <name>.`
- The inputs of the tool are the params that the DAG declares.

Each call starts a child run, whose outputs go back to the model.
[Spec 059](059-chat-completion.md#tool-calling) defines the call for `chat.completion`.
[Spec 091](091-agent-node.md#tool-bridge) defines it for `agent.run`, and which DAGs can be tools there.

`dags` takes DAGs only. To offer an action, such as `http.request`, write a DAG with one step that runs
the action, and list that DAG.

### params

`params` decides who sets each input of the DAG:

| Value of an input in `params` | Who sets the input |
| --- | --- |
| None: `params` does not name the input | The model |
| `from_ai: true` | The model |
| `from_ai` with `description` | The model. It sees this description instead of the one in the DAG. |
| Any other value | The workflow. The input is fixed to this value. |

These rules apply to a fixed input:

- The model does not see it. A call that sets it anyway gets an error result, and no child run starts.
- Its value can hold references, such as `${params.CUSTOMER_ID}`. Dagu resolves them when the step
  starts.
- It must not refer to a secret, because the child run stores its params unmasked. Such a reference is
  a validation error. Declare the secret in the DAG of the tool instead.

An input with `from_ai` and another key beside it is a validation error. An input that the DAG does not
declare fails the step when it starts.

### The old list form of `tools`

On a `chat.completion` step and in the `llm` block, `tools` can be a list of DAG names, such as
`tools: [lookup, refund]`. This form is deprecated: use `dags`. It still works, and
`dagu validate` prints a warning:

```text
Step "<step>": the list form of tools is deprecated. Use dags.
```

Each name works like an entry of `dags` without `params`, with one difference. The tool gets the name
that the DAG gives itself, which can differ from the name in the list.

A step with both the list form and `dags` is a validation error. So is the list form on an `agent.run`
step.

## The `builtin` category

On an `agent.run` step, `tools` is a map with one category, `builtin`. It turns on tools that the agent
CLI has itself:

```yaml
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Review the last commit.
      tools:
        builtin:
          read: true
          search: true
          shell:
            allow: ["git *"]
            deny: ["git push *"]
```

- `read`, `write`, `edit` and `search` work on files. Each takes only the value `true`. To leave a tool
  off, leave out its key.
- `shell` runs commands. It has the required list `allow` and the optional list `deny`, both of command
  patterns.

A `builtin` map that turns on nothing is a validation error. So is a tool that the CLI of the step does
not have. [Spec 091](091-agent-node.md#built-in-tools) lists the tools of each CLI.

**Command patterns.** A pattern is the beginning of a command. A final ` *` stands for any arguments:
`git diff *` allows `git diff --stat`. A command that matches both lists is denied.

- The agent CLI decides whether a command matches, and some CLIs have rules of their own
  ([Spec 091](091-agent-node.md#shell-patterns)).
- Write no shell operator, such as `|` or `&&`, in a pattern.
- An empty pattern, the pattern `*` and the value `shell: true` are validation errors. They would allow
  every command.

## MCP servers

`mcp_servers` offers the tools of MCP servers. An entry can name an MCP connection
([Spec 095](095-mcp-servers.md#the-key-mcp_servers)), or the URL of a server. This section defines the second kind,
the **inline entry**. It needs no setup in Dagu.

```yaml
secrets:
  - name: DOCS_TOKEN
    provider: env
    key: DOCS_TOKEN
steps:
  - id: ask
    action: chat.completion
    with:
      connection: local-llm
      model: local-model
      prompt: How does a customer reset a password?
      mcp_servers:
        - name: docs
          url: https://docs.example.com/mcp
          headers:
            Authorization: Bearer ${DOCS_TOKEN}
          tools: [search, read_page]
          unattended: [search, read_page]
```

| Key | Type | Meaning |
| --- | --- | --- |
| `name` | string | Required. A name for the server, by the [rules of a connection name](107-connections.md#names). |
| `url` | string | Required. An `http` or `https` URL, without a user name or a password in it. |
| `headers` | map | HTTP headers for each request, by the [rules of a static connection](095-mcp-servers.md#static-credentials). |
| `tools` | list | The tools to offer. Without this key, the model gets every tool of the server. |
| `unattended` | list | The tools that can run although no person approves the call. |

Dagu cannot know which tools of an inline server change something, so it treats each one as a tool that
does. A call of a tool that `unattended` does not name gets an error result.

An inline entry also works on a `harness.run` step whose CLI takes `mcp_servers`
([Spec 095](095-mcp-servers.md#clis)). Dagu does not start an MCP server as a local process.

**Names.** These are validation errors:

- an entry with both `connection` and `url`
- two inline entries with the same `name`
- an inline entry whose `name` is the connection of another entry
- the name `dagu`, which belongs to the tool bridge

**References.** `url` and the header values can hold references, which Dagu resolves when the step
starts. It only inserts values: it runs no command in the text, and does not read the environment of
the Dagu process. A reference with no value fails the step. The error names the reference.

**Secrets.** Dagu stores and shows the DAG file as written, so do not write a credential in it:

- On a `chat.completion` step, put the credential in a secret, as in the example.
- On an `agent.run` or `harness.run` step, use an MCP connection for a server that needs a key. There,
  `url` and `headers` must not refer to a secret, so that the agent CLI cannot get its value. A
  reference to a secret of the DAG is a validation error. If a value holds a secret in another way, the
  step fails when it starts.

**Requests.** The process that runs the step sends the requests, so a worker must be able to reach the
server. Dagu sends the headers only to `url` and follows no redirect. It removes the header values from
what the server returns, so the model does not see them.

**Start of the step.** Dagu asks the server for its tools. The step fails when:

- the server cannot be reached or gives no valid list
- the list has more than 1,000 tools
- the server does not have a tool that `tools` or `unattended` names
- `unattended` names a tool that `tools` leaves out
- `url` or a header breaks a rule of the table above, once its references are resolved

## Tool steps

A tool step is a step of the DAG that a model can run. Its key `tool_for` lists the `chat.completion`
steps whose models get it as a tool. These steps are its targets. In this example, the model of
`triage` can run `lookup`:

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
      method: GET
      url: ${BASE_URL}/search

  - id: triage
    depends: discover
    action: chat.completion
    with:
      connection: local-llm
      model: local-model
      prompt: Answer the question with the knowledge base.
```

A tool step runs only when a model calls it. The workflow never starts it.

**Where it is valid.** `tool_for` takes step references ([Spec 009](009-step-reference.md)). These are
validation errors:

- `tool_for` in a DAG that does not have `type: graph`
- a target that is not a `chat.completion` step
- a step that depends on a tool step
- a tool step that is a router ([Spec 040](040-router-route.md))

**Dependencies.** `depends` of a tool step names the steps whose outputs it reads. Its targets wait for
these steps too. If one of them depends on a target, the DAG has a cycle, which is a validation error.

**Preconditions.** Dagu checks the `preconditions` of a tool step ([Spec 023](023-preconditions.md))
when a target starts. If they are not met, the model does not get the tool.

**What the model sees.** The name of the tool is the `id` of the step, or its `name` when it has no
`id`. The description is the `description` of the step, or else the one of its custom action, or else a
sentence that names the step. The inputs depend on what the step runs:

| The step runs | Inputs of the tool |
| --- | --- |
| A custom action | The `input_schema` of the action, without the inputs that the `with` of the step sets |
| `dag.run` | The params of the DAG that the step does not set, as in [Spec 032](032-agent-dag.md#the-action-catalog) |
| Anything else | None |

**Calls.** Each call runs the step once, with its retries and repeats. Calls of one tool step run one at
a time, also when they come from several targets. A tool step runs at most 5 times in one DAG run, over
all its targets. A later call gets an error result.

**Result of a call.** The model gets the status of the step, its declared outputs, and the end of its
stdout and stderr.

**Status.** A tool step that never ran ends `skipped`. A tool step that fails does not fail its target
or the DAG run by itself: the model reads the failure and can go on. When the targets succeed and a tool
step is still failed at the end, the DAG run ends `partially succeeded`.

## Tool names

A model calls a tool by its name. Dagu makes the name, and the author cannot choose another one:

| Tool | Name |
| --- | --- |
| A DAG of `dags` | The `name` of the entry |
| A tool step | The `id` or the `name` of the step |
| A tool of an MCP server | The server and the tool, such as `docs__search` ([Spec 095](095-mcp-servers.md#tool-names)) |

Each character other than an ASCII letter, a digit, `_` or `-` becomes `_`. The DAG `ops.notify` gives
the tool `ops_notify`. The [old list form](#the-old-list-form-of-tools) keeps the name of the DAG as it
is.

**Length.** The name of a DAG tool or a tool step has at most 64 characters. So has every name in a
`chat.completion` step. An agent CLI has a limit of its own ([Spec 091](091-agent-node.md#tool-bridge)).

**Two tools with one name.** This is an error, also when the names differ only in a character that
becomes `_`. So a step cannot offer the same DAG twice, for example with different `params`.

**Reserved names.** A DAG tool or a tool step cannot take the name of a tool that Dagu adds:

| Name | Reserved when |
| --- | --- |
| `load_skill`, `read_skill_file` | The model reads the skills of the step [through these tools](#use-at-run-time) |
| `respond` | A `chat.completion` step has `output_schema` ([Spec 059](059-chat-completion.md#structured-output)) |
| `ask_user` | The step has `ask_user: true` |

When a DAG tool or a tool step breaks one of these rules, it is a validation error. Dagu learns the names
of MCP tools only from the server. When one of them breaks a rule, the step fails at its start. The error
names both tools when two have one name.

## Skills

A skill holds instructions that only some tasks need, such as the refund rules of a company. The model
first sees only the name and the description of each skill. It reads the instructions when a task calls
for them, so a long skill does not fill every request.

### Skill files

The skill `<name>` is the folder `skills/<name>/` in the DAG directory of the namespace
([Spec 096](096-skills.md#terms)). A DAG of the [library](102-namespaces.md), which all namespaces
share, uses the skills of the namespace that runs it.

Dagu looks nowhere else. It does not read a `skills` folder beside the DAG file, and does not fetch a
skill from a remote source.

### Skill list

`skills` is a list of skill names. It has these limits for one step:

| What | Limit |
| --- | --- |
| Skills. A repeated name counts once. | 20 |
| Names and descriptions of the skills, in total | About 7,400 bytes, which Dagu counts as 2,000 tokens |
| Instructions of the skills, and the files that the model can read, in total | 4 MiB |

A skill that mentions another skill does not bring it along. List both.

**When Dagu reads a skill.** Dagu checks the skills when it loads the DAG. Each step reads its skills
again when it starts, and uses them as they are then. So an edit during a run applies to the steps that
start after it. The DAG that Dagu saves for the run names each skill, but does not hold its text.

**On a worker.** The step gets its skills from the coordinator, so the worker needs no copy. One case
fails: a run on a worker cannot call a DAG of another file whose steps use skills, when the worker has
to get that DAG from the coordinator. Put both DAGs in one file.

### Use at run time

A `chat.completion` step gives its model the skills in three parts. Some agent CLIs get them in the same
way, and others read the skill as files. [Spec 091](091-agent-node.md#skills) lists the way of each CLI.

1. The system message gets a section `Skills` with the name and the description of each skill. The
   section tells the model to call `load_skill`. The recorded messages of the step do not show it.
2. The tool `load_skill` takes the `name` of a skill. It returns the instructions, and the paths of the
   files that the model can read.
3. The tool `read_skill_file` takes the `name` of a skill and the `path` of a file. It returns the text
   of the file.

Rules for the files:

- The model can read the text files in the folders `references/` and `scripts/` of a skill. When no
  skill of the step has one, there is no tool `read_skill_file`.
- The model must give the path as `load_skill` lists it. Any other path gets an error result.
- A file over 256 KiB cannot be read.
- `load_skill` lists up to 100 files of a skill. For more, it gives the number of the files that it
  leaves out.

Dagu never runs a script of a skill, and never replaces a value reference in its text.

### Skill errors

A step cannot use its skills when:

- a skill does not exist
- a skill breaks a rule of its format ([Spec 096](096-skills.md#the-rules))
- the list breaks a limit of [Skill list](#skill-list)
- an item of the list is not a string

Each case is a validation error. The error names the skill, and the broken rule or the limit. A skill
can also change after the DAG was loaded, so Dagu checks again when the step starts. Then the step
fails.

## Limits

Two limits keep the requests to the model small:

| Key | Default | Meaning |
| --- | --- | --- |
| `max_tools` | 64 | The most tools in the catalog of a step. At least 1. |
| `tool_result_max_bytes` | 524288 | The largest result of one tool call, in bytes. A longer text is cut at the limit. 0 means no limit. |

The block `agent_tools` of the Dagu configuration sets both for every step. A `chat.completion` step can
set its own values, which win. An `agent.run` step always uses the configuration.

A value out of range on a step is a validation error. A wrong value or an unknown key in `agent_tools`
stops Dagu at start. `dagu config --values` prints the two values that apply, and where each comes from.

Only the configuration file sets `agent_tools`. No environment variable does. If the variable
`DAGU_AGENT_TOOLS` exists, Dagu stops at start:

```text
config: the environment variable DAGU_AGENT_TOOLS is not read: set the block agent_tools in the configuration file
```

The calls of MCP servers have more limits, such as a time limit
([Spec 095](095-mcp-servers.md#limits)).

## The effective catalog

Dagu builds the catalog once, when the step starts. Every request of the step offers the same tools.

On a `chat.completion` step, the catalog holds these tools, in this order:

1. the DAGs of `dags`
2. the tool steps that have the step as a target
3. the tools of `mcp_servers`
4. `load_skill` and `read_skill_file`

Within each group, the tools have the order in which the author wrote them. All of them count against
`max_tools`, and so does `ask_user`. The tool `respond` of a step with `output_schema` does not. A
catalog with too many tools fails the step before the first request to the model. The error gives the
number and the limit.

On an `agent.run` step, the catalog holds only the tools of the tool bridge: the DAGs of `dags`, and
`load_skill` and `read_skill_file` where the agent reads its skills through them. The agent CLI gets its
built-in tools and the tools of `mcp_servers` in other ways, so they do not count against `max_tools`.

A call of a tool that is not in the catalog gets the error result `tool "<name>" not found`.

### Record

The run records the catalog of each AI step: the name, the description, the inputs and the source of
each tool in it. The source tells where the tool comes from:

| Source | Tool |
| --- | --- |
| `dag:<name>` | A DAG of `dags` |
| `step:<tool name>` | A tool step |
| `mcp:<name>` | A tool of an MCP server. The name is the connection, or the `name` of an inline entry. |
| `skills` | `load_skill` or `read_skill_file` |

The run also records the name, the description and the [hash](096-skills.md#the-hash) of each skill. The
hash tells which version of the skill the step read.

The record holds no value of a fixed input or of a header.

## UI contract

**Labels.** The editor shows three kinds of tool, and marks each kind with the same label everywhere:
`DAG`, `MCP` or `Built-in`.

**Canvas.** An AI step has three slots beside it: Model, Skills and Tools.
[Spec 091](091-agent-node.md#ui-contract) defines what they show. Their place depends on the direction
of the graph:

| Direction of the graph | Model | Skills, then Tools |
| --- | --- | --- |
| Top to bottom | Left of the step | Right of the step |
| Left to right | Above the step | Below the step |

A `harness.run` step has no slots.

**Form of a `chat.completion` step.** It has the sections of an agent node
([Spec 091](091-agent-node.md#ui-contract)), and the section Options. These sections differ:

- Prompt has `prompt`, `messages`, `files` and `max_file_chars`.
- Tools has the DAG tools and the MCP servers.
- Limits has `max_tools`, `tool_result_max_bytes` and `max_tool_iterations`.
- Options has `temperature`, `top_p` and `max_tokens`.

**Tools in the form.** The author adds and removes DAG tools in the form. Two parts are read-only there,
with the note "Edit this in YAML":

- the `params` of a DAG tool
- an inline MCP server, which the form shows only by its position in the list, since the entry can hold a
  credential

A step with the old list form of `tools` shows a note. The first change of a DAG tool in the form
rewrites the list as `dags`.

**Skills in the form.** The form offers the skills of the namespace. A skill with an error cannot be
picked, and shows the reason.

**Run view.** A run shows the tools of its steps read-only, as the DAG of the run defines them.

## Errors

A validation error names the path of the key. For a `chat.completion` step, the path has `llm` where the
author wrote `with`. For an `agent.run` step, it has `with`.

These are the errors of an entry with an unknown key, and of two DAGs that give one tool name:

```text
llm.dags[0]: unknown field "retries".
field 'llm.dags[1]': tool name "ops_notify" is also the tool name of llm.dags[0] (value: ops.notify)
```
