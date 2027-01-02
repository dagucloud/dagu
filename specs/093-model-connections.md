# Spec 093: Model Connections

A model connection is a model API and its key, stored in Dagu under a name. A step names the connection and a
model, and Dagu adds the key to each request, so no key is ever written in a workflow.

## Scope

This spec defines:

- the fields, the key and the status of a model connection
- presets, which fill in the settings of well-known model providers
- shared keys, which connections in several namespaces use
- the list of models that Dagu reads from a provider
- the step keys `connection`, `model` and `effort`, and the same settings in the `llm` block of a DAG
- which agent CLIs can use a model connection, and what changes when they do
- the setting that makes every step use a model connection
- the pages, forms, routes and roles for all of this

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Connections in general: names, storage, events, the CLI, and every other kind of connection | [Spec 107](107-connections.md) |
| The path of a model request, and why one is refused | [Spec 094](094-ai-gateway.md) |
| The other keys of `chat.completion` | [Spec 059](059-chat-completion.md) |
| The other keys of `harness.run` | [Spec 067](067-harness.md) |
| The other keys of `agent.run` | [Spec 091](091-agent-node.md) |
| MCP servers of a step | [Spec 095](095-mcp-servers.md) |
| Namespaces and the base config | [Spec 102](102-namespaces.md) |

## Goal

Without a connection, each step brings its own access to a model: a key in an environment variable, or a CLI
that someone signed in to on the host. Such a key is copied to every place that needs it, and has to be
replaced in each of them.

With a model connection, someone adds the key once:

```sh
dagu connection add model anthropic-main --preset anthropic --key-stdin < key.txt
```

Every kind of step that calls a model then names it in the same way:

```yaml
working_dir: ./repo
steps:
  - id: summarize
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Summarize the release notes.

  - id: fix
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      effort: high
      prompt: Fix the failing test.
```

A new key then goes in one place, and no workflow changes. The step `fix` also works without a connection, on
the sign-in that the CLI already has. So a personal machine needs no setup.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Namespace**: a part of a Dagu server with its own DAGs and connections ([Spec 102](102-namespaces.md)).
- **Model provider**: the service that runs the models, such as Anthropic, or a server in your own network.
- **CLI**: a coding agent that runs as a command-line program, such as `claude`. The step key `provider` names
  it.
- **Own sign-in**: the access to a model that a CLI finds by itself on the host, in its login, its settings or
  an environment variable.
- **Preset**: default settings that Dagu has for one model provider.
- **Shared key**: one key that connections in several namespaces use.
- **Gateway**: the part of Dagu that adds the key to a model request ([Spec 094](094-ai-gateway.md)).
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator
  is the Dagu process that sends runs to the workers.
- **Protocol**: the form of a model API. A model provider can serve several:

| Protocol | API |
| --- | --- |
| `anthropic-messages` | Anthropic Messages: `POST /v1/messages` |
| `openai-chat` | OpenAI Chat Completions: `POST /chat/completions` |
| `openai-responses` | OpenAI Responses: `POST /responses` |
| `gemini-generate-content` | Gemini API: `POST /v1beta/models/{model}:generateContent` and `:streamGenerateContent` |

## Model connections

A model connection is a connection of [Spec 107](107-connections.md) with the provider `model`. It belongs to
one namespace. Only the steps of [Steps](#steps) can use it. When anything else names it, such as an
`http.request` step or a `secrets` entry, the run fails before its first step:

```text
connection "anthropic-main": a model connection serves only model steps
```

### Fields

| Field | Name in the API | Meaning |
| --- | --- | --- |
| Preset | `preset` | One of the [presets](#presets), or `custom`. It cannot change later. |
| Protocols | `protocols` | The protocols that the connection serves, at least one. Each has a base URL and an auth form. |
| Models URL | `modelsUrl` | Where Dagu reads the [models list](#models-list). Only `custom` sets it. |
| Allowed models | `allowedModels` | The only model IDs that a request can name. Empty allows every model. |

**Protocols.** The preset fills them in. You can change a base URL or an auth form, or remove a protocol. You
can add a protocol only with `custom`.

**Base URL.** It is an `https` URL with no user name, query or fragment. `custom` and the presets for local
models also accept `http`. The UI then warns that the key crosses the network unencrypted.

**Auth form.** It is the header that carries the key: `x-api-key`, `x-goog-api-key`, or `bearer` for
`Authorization: Bearer`.

**Models URL.** It names one protocol of the connection, which decides the auth form and the format of the
list. That protocol cannot be `gemini-generate-content`. The rules for a base URL of `custom` apply to it too.

**Allowed models.** Write each ID exactly as the model provider receives it. The list takes up to 1000 IDs of
at most 256 bytes. [Model traffic](#model-traffic) defines what it refuses.

### Credentials

A connection gets its key in one of three ways:

| Kind | Where the key is | Who sets it up |
| --- | --- | --- |
| Own key | In the connection | A manager of the namespace |
| Shared key | In a [shared key](#shared-keys) of the server | An admin |
| No key | Nowhere. Only the presets for local models allow it. | A manager of the namespace |

- **A key is never shown again.** Pages and routes only tell that a key is set, and when.
- **Dagu does not try the key when you save it.** Use Test to try it, on a connection that has a models list.
- **A new key works at once.** Rotating a key replaces it, and the next request uses the new one. You rotate a
  shared key once for all its connections.
- **The key is an API key**, of at most 8192 bytes. A token of a subscription, such as the one from
  `claude setup-token`, does not work. To use a subscription, run the CLI on its own sign-in, with
  `harness.run` or [with `agent.run`](#the-own-sign-in-with-agentrun).

### Connection status

| Status | Meaning |
| --- | --- |
| `connected` | The connection is ready. It starts with this status. |
| `needs_reconnect` | The model provider rejected the key. The UI shows "Key rejected". |

A connection becomes `needs_reconnect` when a request of a step gets the answer that the key is not valid, such
as HTTP 401. Every later request then fails with `reconnect_required`, until someone rotates the key. A
rejected shared key affects all its connections.

Dagu sends one `connection.needs_attention` event for the rejection, however many runs meet it
([Spec 107](107-connections.md#events)). It points to Rotate on the Connections page.

Two answers do not change the status:

- HTTP 403, since a key can be denied one model and still work for others
- any error while Dagu reads the models list

### Shared keys

A shared key lets an admin add a key once and give it to many namespaces. The admin creates the key, and then
uses Share to pick namespaces. In each of them, Share creates a connection with the name of the key.

- **All namespaces.** The admin can also pick all of them. A namespace that is created later then gets a
  connection too.
- **Name conflicts.** When a picked namespace already has a connection of that name, Share changes nothing, and
  the error names each such namespace.
- **What a manager can do.** The connection takes its preset, protocols and models URL from the key. A manager
  of the namespace can only set its allowed models, or remove it. Other namespaces are not affected.
- **Rotate and delete.** An admin can rotate a key while connections use it. A key in use cannot be deleted,
  and the error names its connections.

Only Share connects a namespace to a shared key. A request to create a connection that names one is refused.

### Binding

A key is bound to its connection's URLs: Dagu sends it only to the hosts of the base URLs and of the models
URL. [Spec 107](107-connections.md#binding) defines binding for every kind of connection.

- **Changed URLs.** When the connection has a key, a request that adds or changes one of its URLs must hold the
  key again. Otherwise a person who cannot see the key could send it to a server of their own.
- **Redirects.** A request that the model provider redirects fails.
- **Local URLs.** `localhost` in a base URL is the Dagu host. A run on a worker that uses such a connection
  fails before its first step.
- **Secret URLs.** The path of a URL can hold a secret. So pages, routes, errors and the audit log show only
  its origin, which is the scheme, host and port. Dagu also removes the key and such paths from every answer of
  the model provider.

### Presets

A preset gives the protocols, base URLs and auth forms of one model provider. One connection serves all its
protocols with one key.

| Preset | Protocol | Base URL | Auth form |
| --- | --- | --- | --- |
| `anthropic` | `anthropic-messages` | `https://api.anthropic.com` | `x-api-key` |
| `openai` | `openai-responses` | `https://api.openai.com/v1` | `bearer` |
| `openai` | `openai-chat` | `https://api.openai.com/v1` | `bearer` |
| `google-gemini` | `gemini-generate-content` | `https://generativelanguage.googleapis.com` | `x-goog-api-key` |
| `google-gemini` | `openai-chat` | `https://generativelanguage.googleapis.com/v1beta/openai` | `bearer` |
| `mistral` | `openai-chat` | `https://api.mistral.ai/v1` | `bearer` |
| `deepseek` | `openai-chat` | `https://api.deepseek.com` | `bearer` |
| `deepseek` | `anthropic-messages` | `https://api.deepseek.com/anthropic` | `x-api-key` |
| `xai` | `openai-chat` | `https://api.x.ai/v1` | `bearer` |
| `xai` | `openai-responses` | `https://api.x.ai/v1` | `bearer` |
| `groq` | `openai-chat` | `https://api.groq.com/openai/v1` | `bearer` |
| `openrouter` | `openai-chat` | `https://openrouter.ai/api/v1` | `bearer` |
| `openrouter` | `anthropic-messages` | `https://openrouter.ai/api` | `bearer` |
| `openrouter` | `openai-responses` | `https://openrouter.ai/api/v1` | `bearer` |
| `zai` | `openai-chat` | `https://api.z.ai/api/paas/v4` | `bearer` |
| `zai` | `anthropic-messages` | `https://api.z.ai/api/anthropic` | `bearer` |
| `together` | `openai-chat` | `https://api.together.ai/v1` | `bearer` |

These presets are for local models. They accept `http` and need no key. `vllm` and `litellm` have no default
URL, so you enter the one of your server:

| Preset | Protocol | Base URL | Auth form |
| --- | --- | --- | --- |
| `ollama` | `openai-chat` | `http://localhost:11434/v1` | `bearer` |
| `ollama` | `anthropic-messages` | `http://localhost:11434` | `bearer` |
| `ollama` | `openai-responses` | `http://localhost:11434/v1` | `bearer` |
| `vllm` | `openai-chat` | For example `http://<host>:8000/v1` | `bearer` |
| `vllm` | `anthropic-messages` | For example `http://<host>:8000` | `x-api-key` |
| `litellm` | `openai-chat` | For example `http://<host>:4000/v1` | `bearer` |
| `litellm` | `anthropic-messages` | For example `http://<host>:4000` | `x-api-key` |

Every preset except `deepseek` and `zai` also has a models list. For any other provider, choose `custom` and
enter the settings yourself. `custom` always needs a key.

## Models list

Dagu reads the list of models from the model provider, and keeps it with the connection or the shared key. The
list only helps people to choose a model. It never stops a save or a run, even when it is old, empty or wrong.

For each model, the list has the ID. A provider that serves the list in the Anthropic format also gives a
display name and the effort levels of the model. The list also has the time of the last good read and the last
error.

**When Dagu reads it.** Dagu reads the list after the connection is created, its key is rotated or a URL
changes, and when a person selects Reload or Test. It also reads a list again in the background when someone
opens it and it is older than `ai.models_refresh_hours`. It never reads on a schedule. After a failed read,
opening the list starts no new read for 60 seconds.

**When a read fails.** Dagu keeps the last good list and shows the error beside it.

**Which providers have one.** The list needs a models URL, which the connections of `deepseek` and `zai` do not
have, and a `custom` connection has only when you set it. A connection that no longer serves the protocol of
its models URL has no list either.

**Limits.** The list holds at most 5000 models. A longer list is cut and marked as `truncated`.

## Steps

### Keys

`chat.completion`, `agent.run` and `harness.run` take these keys in `with`:

| Key | Value |
| --- | --- |
| `connection` | The name of a model connection in the namespace of the run. It cannot be a reference such as `${NAME}`. |
| `model` | A model ID, as the model provider writes it, or an [alias](#model-aliases) of the CLI. It can be a reference. |
| `effort` | How hard the model thinks: `low`, `medium`, `high`, `xhigh` or `max`. `chat.completion` has the key `thinking` instead ([Spec 059](059-chat-completion.md)). |

An entry of `fallback` in `agent.run` and `harness.run` takes the same three keys. `harness.run` also takes them
from the block `harness` of the DAG ([Spec 067](067-harness.md#defaults-for-a-dag)).

The `llm` block of a DAG takes `connection` and `model`, as a default for its steps. In the base config, it is
the default for every DAG of the namespace:

```yaml
llm:
  connection: anthropic-main
  model: claude-sonnet-4-6
```

A DAG can change this default in its own `llm` block:

- A `connection` replaces the inherited provider and model.
- A `provider` or a list in `model` replaces the inherited connection and its model.
- A block with only the ID of a `model` keeps the inherited connection.

`llm.connection` does not apply to the model that directs a DAG with `type: agent`.

#### Which connection a CLI step uses

For a CLI that [can use a model connection](#clis), the connection is:

| The step has | `agent.run` uses | `harness.run` uses |
| --- | --- | --- |
| `connection` | That connection | That connection |
| No `connection`, but the DAG has `llm.connection` | `llm.connection` | The CLI's own sign-in |
| Neither | The own sign-in of `claude` or `codex`. For any other CLI, validation fails with `connection_required`. | The CLI's own sign-in |

This holds for the step and for each entry of `fallback` on its own. `ai.require_connections` refuses the
own sign-in in both columns, and `harness.run` then uses `llm.connection` instead. See [Policy](#policy).

An `agent.run` step or handler of a base config does not take an `llm.connection` that only the DAG sets. Without
a connection of its own, it fails validation with `connection_required` in such a DAG.

On its own sign-in, `harness.run` passes `model` and `effort` to the CLI without a check
([Spec 067](067-harness.md#model-and-effort)).

#### The own sign-in with `agent.run`

An `agent.run` step of `claude` or `codex` without a connection runs on the sign-in that the CLI has on the
host, for the operating system user of Dagu:

```yaml
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      prompt: Summarize the changes in the last release.
```

The attempt loads as little as [on a connection](#what-the-cli-does-not-load). Only the sign-in comes from the
user. The CLI itself reads and renews it. Dagu only tells the CLI where it is, and never reads, copies, logs or
stores it. Variables that Dagu removes for a connection, such as `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`
and `OPENAI_API_KEY`, are removed here too. A relative `CLAUDE_CONFIG_DIR` or `CODEX_HOME` starts at the working
directory of the step. On macOS, a relative `CLAUDE_CONFIG_DIR` stays as written, because its text names the entry
of the keychain.

| | `claude` | `codex` |
| --- | --- | --- |
| Where the CLI finds the sign-in | Where `claude auth login` stores it: on macOS in the keychain, elsewhere in a file of `~/.claude`. A step that sets `CLAUDE_CONFIG_DIR` uses the sign-in of that folder. | In the file `auth.json` of `~/.codex`, or of the folder that the step sets in `CODEX_HOME`. Dagu links the file into the setup of the attempt. |
| Version of the CLI | 2.1.144 or later | No extra limit |
| `model` | Optional. Without one, the CLI chooses. | Required |
| `max_tool_iterations` | Works | Needs a connection, because Dagu counts the model requests there |

Validation finds a `codex` attempt without `model`, and one with `max_tool_iterations`. When the references of
`model` resolve to an empty text, the step fails before a CLI starts. The step does not take `llm.model`, which
belongs to `llm.connection`.

`codex` cannot use its sign-in in two cases. The error then tells to set a connection:

- `codex` keeps the sign-in in the keychain of the system, not in `auth.json`.
- Dagu cannot create a link, which Windows allows only to some users.

An attempt without a sign-in fails with `auth_required`, and the error names the command to sign in.

In a [sandbox](117-sandbox.md#sign-in), an `agent.run` step of these CLIs still needs a connection.

**Settings of an organization.** An organization can manage settings at the vendor for the accounts of its
members. They come with the sign-in, so they still apply, hooks included.

**An agent can read the sign-in.** An agent with a built-in tool that reads files outside its folder, such as
`shell`, can read a sign-in that is in a file. Use a connection for a step that works on text that you do not
trust.

#### Which connection a chat step uses

A `chat.completion` step takes the first of these that it has:

1. a list of models in `model`, where each entry names its own `connection` or `provider`
2. `connection`
3. `provider`, with a key from outside a connection ([Spec 059](059-chat-completion.md))
4. `llm.connection` of the DAG
5. the other settings of the `llm` block

A list lets a chat step fall back from one connection to another:

```yaml
steps:
  - id: classify
    action: chat.completion
    with:
      model:
        - connection: anthropic-main
          name: claude-sonnet-4-6
        - connection: openrouter
          name: anthropic/claude-sonnet-4.6
      prompt: Classify the ticket.
```

#### Which model a step uses

A step with a connection but no `model` uses `llm.model`, when `llm.connection` names the same connection.
Otherwise validation fails:

```text
connection "x" needs a model: set model, or set llm.model in the DAG beside llm.connection: x
```

#### Combinations that fail validation

- `connection` beside `provider`, `base_url` or `api_key_name`, on a chat step or in an entry of its list. For
  a CLI step, `provider` names the CLI and stays.
- `connection` beside a list in `model`
- `connection` on a `harness.run` step or `fallback` entry whose `provider` is a reference

A provider that the DAG defines in `harnesses` cannot use a model connection
([Spec 067](067-harness.md#arguments)).

### Choosing the protocol

Dagu chooses the protocol. A step uses the first protocol in its own order that the connection also serves. For
`chat.completion`, the order is `anthropic-messages`, then `openai-chat`. For a CLI step, the table in
[Protocols and effort levels](#protocols-and-effort-levels) gives the order.

When the connection serves none of them, the run fails before its first step. The error names the protocols of
both sides. For example, `codex` cannot use a connection with the preset `anthropic`.

### Policy

An administrator can require that every model step uses a model connection, with
`ai.require_connections: true` in the [configuration](#configuration). These steps then fail with
`connection_required` before the run starts:

- a `chat.completion` step, or an entry of its list, that uses `provider`
- a `harness.run` attempt that has no connection. It first tries `llm.connection`, and fails when there is none
  or the CLI cannot use it.
- a `harness.run` attempt of a provider that cannot use a model connection, or whose `provider` is a reference
- an `agent.run` attempt that has no connection, neither its own nor `llm.connection`

The rule also covers handlers, the body of a `foreach` step and the other DAGs in the same file. `dagu validate`
and the MCP tool `dagu_change` ([Spec 022](022-mcp-change-tool.md)) reject such a DAG, and the editor warns about
it. On a worker, the configuration of the worker decides.

**What a connection does not protect.** Every step runs as the operating system user of Dagu. On a host that
stores the connections, a step can read the files of Dagu, and so the key. That host is the coordinator, or a
server that runs DAGs itself. To hide the key from agents and DAG authors, run the DAGs on a separate worker,
which never gets it ([Spec 094](094-ai-gateway.md#where-the-gateway-runs)).

## CLIs

### Protocols and effort levels

These CLIs can use a model connection:

| CLI | Protocols, in the order that Dagu tries them | Effort levels |
| --- | --- | --- |
| `aider` | `openai-chat`, `anthropic-messages`, `gemini-generate-content` | `low` to `max` with `openai-chat`, none with the others |
| `claude` | `anthropic-messages` | `low` to `max` |
| `cline` | `anthropic-messages`, `openai-chat`, `gemini-generate-content` | `low` to `xhigh` |
| `codex` | `openai-responses` | `low` to `max` |
| `copilot` | `anthropic-messages`, `openai-responses`, `openai-chat` | `low` to `max` |
| `deepseek` | `openai-chat`, `openai-responses`, `anthropic-messages`, `gemini-generate-content` | `low` to `max`, but only to `xhigh` with `gemini-generate-content` |
| `droid` | `anthropic-messages`, `openai-responses`, `openai-chat` | `low` to `xhigh` |
| `gemini` | `gemini-generate-content` | `low` to `high` |
| `goose` | `anthropic-messages`, `openai-responses`, `openai-chat` | None |
| `kilo` | `anthropic-messages`, `openai-responses`, `gemini-generate-content`, `openai-chat` | `low` to `max`, but only to `high` with `gemini-generate-content` |
| `opencode` | `anthropic-messages`, `openai-chat` | `low` to `max` |
| `pi` | `anthropic-messages`, `openai-responses`, `openai-chat` | `low` to `max` |
| `qwen` | `openai-chat`, `anthropic-messages` | None |

A level that the CLI never accepts fails validation with `effort_unsupported`. A level that it accepts only with
another protocol fails the run before its first step, with the same error.

The model can accept fewer levels than its CLI. Dagu only warns about that, in the editor. `droid` then
sometimes changes the level without an error, for a model that it knows by its ID.

Every other built-in CLI, such as `cursor` or `amp`, only runs on its own sign-in. `connection` on such a step
fails validation with `adapter_missing`.

### Model aliases

`claude` accepts the aliases `fable`, `haiku`, `opus` and `sonnet` as `model`. Dagu passes an alias to the CLI
unchanged, and the CLI decides which model it means. No other CLI has aliases.

### What the CLI does not load

With a model connection, each attempt starts the CLI with a new, empty setup. The sign-in, settings and earlier
sessions of the user on the host do not apply. Settings of the operator for telemetry, such as `OTEL_*`
variables, still do.

Some CLIs also skip files of the project:

| CLI | Project files that it does not load |
| --- | --- |
| `aider` | `.env` files |
| `claude`, `gemini` | Settings |
| `copilot` | Hooks, MCP servers and extensions |
| `droid` | Settings, hooks, MCP servers, skills, agents, and instruction files such as `AGENTS.md` |
| `kilo` | Settings, except those in older `kilo` project folders |
| `opencode` | Settings and skills |
| `pi` | Settings, extensions, skills, and instruction files such as `AGENTS.md` |
| `qwen` | Settings, hooks, MCP servers, skills and instruction files |

A `harness.run` step that relies on such a file behaves differently after you add a connection. For `agent.run`,
[Spec 091](091-agent-node.md#project-files-that-the-agent-loads-by-itself) lists the files that a CLI does load.

### Options and places that do not work

- **Options that change the model access.** A `harness.run` step with a connection cannot pass an option that
  changes the provider, URL, sign-in or server of the CLI. Examples are `cloud` for `codex`, and `server` or
  `managed: true` for `opencode`. Validation fails with `option_conflict`.
- **Short options.** Dagu cannot tell what a short option in `args` means, so it refuses each one, such as `-c`,
  with the same error. Write the long form. `copilot` and `gemini` accept short options.
- **Containers.** A step with a connection cannot run in a container, set on the step or on the DAG. Validation
  fails with `option_conflict`. A sandbox works ([Spec 117](117-sandbox.md)).
- **System-wide configuration.** An administrator can set up `codex`, `copilot`, `droid`, `gemini`, `goose`,
  `kilo` and `opencode` for every user of a host. Such a configuration can override the connection, so each
  attempt fails while it exists ([Spec 091](091-agent-node.md#conditions-on-the-host)). Dagu does not look for
  such a configuration of any other CLI, so there it can still override the connection. An attempt of
  `harness.run` on the own sign-in is not affected.

### Limits of single CLIs

- `aider` on Windows can open the browser when an error message holds a URL.
- `kilo` asks the model for up to 32000 output tokens. A model with a lower limit can refuse the request.
- `kilo` in a `harness.run` step still loads the folders `.kilo` and `.kilocode` in the home of the user.
- `opencode` always runs as a CLI, never in the managed server, and has no web search.

[Spec 091](091-agent-node.md#differences-between-driven-providers) lists more differences between the CLIs.

## Model traffic

A step never gets the key. It sends its model requests to the gateway, which adds the key and sends them on.
[Spec 094](094-ai-gateway.md) defines the path of a request. For a run on a worker, the gateway is in the
coordinator.

The gateway only passes on the requests that the protocol of the step needs. It refuses every other request, so
a step cannot use the key for another part of the provider's API.

**Allowed models.** When the connection has a list of allowed models, the gateway refuses a request for any
other model with `model_not_allowed`. Three cases need care:

- An alias such as `sonnet` works only when the list has the model ID that the CLI makes of it.
- A CLI can use a second, smaller model for some requests. The list needs that ID too.
- With a list, a request that lets the provider pick another model fails too, such as one with the fallback
  models of OpenRouter.

**Workers.** A run goes only to a worker whose version of Dagu supports model connections for each CLI of the
run ([Spec 094](094-ai-gateway.md#version-check)).

## Runs

The status of a step records its connection, model, effort level and CLI version, and the input and output
tokens that it used. The run page shows the tokens beside the step, and their sum beside the run. A step that
failed with `key_rejected` also offers Rotate for its connection.

A sum that leaves out counts that were not reported ends with `+`, such as `1.2M+`. A step with no reported
counts at all shows `—`, never 0.

Dagu gets the token counts from different places:

| The step runs on | Token counts |
| --- | --- |
| A model connection | Dagu reads them from the answers of the model provider. When these have none, `agent.run` takes the counts that the CLI reports, and `harness.run` shows them as not reported. |
| The own sign-in of `claude` or `codex` | Dagu receives them from the telemetry of the CLI. When it has none, `agent.run` takes the counts that `codex` reports. Counts of `claude` and of `harness.run` are then shown as not reported. |
| The managed server of `opencode` | Dagu takes the counts that the server reports. |
| Any other CLI on its own sign-in, or a CLI in a container | Shown as not reported |

To receive the telemetry of `claude` or `codex`, Dagu replaces the log exporter that is set for the CLI. If you
collect the logs of these CLIs yourself, you get none from such a step.

## Configuration

These keys are set in the configuration file. They have no environment variables.

| Key | Default | Meaning |
| --- | --- | --- |
| `ai.models_refresh_hours` | `24` | The age in hours at which Dagu reads a models list again, 0 to 720. With 0, it reads one only when the connection is created or changed, or on a Reload. |
| `ai.models_timeout_sec` | `20` | The longest time in seconds for one read of a models list, 1 to 300. |
| `ai.require_connections` | `false` | Whether each model step must use a model connection. See [Policy](#policy). |

A Reload or a Test can take five seconds longer than `ai.models_timeout_sec`. `dagu connection test` waits for
at least 60 seconds. A value over 55 may need a longer timeout there.

A value of the wrong type or out of range stops Dagu at the start, and the error names the key. An unknown key
under `ai` is only a warning. `dagu config --values` prints each value and where it comes from.
[Spec 094](094-ai-gateway.md#configuration) defines the keys under `ai.relay`.

## User interface

### Connections page

**Add** offers "Model API" as a kind of connection. The preset fills in the protocols, URLs and auth forms. The
choices for the key are Own key, No key for local models, and Shared key for an admin.

**The list** shows for each connection:

- when its key was set, or the name of its shared key
- its status
- which steps and CLIs it works with
- the DAGs that name it

**The page of a connection** also shows how many models its list has, when Dagu read it, and the last error. It
has these actions:

| Action | Effect |
| --- | --- |
| Rotate key | Replaces the key. An admin rotates a shared key at the shared key itself. |
| Reload | Reads the models list again. |
| Test | Reads the models list to try the key. |
| Remove | Removes the connection, and first shows where it is used. |

Reload and Test need a models list, so a connection without one does not have them.

**Shared keys** are a list of their own that only an admin sees. It has the actions Share, Rotate key and Delete,
and shows which namespaces have each key.

### Step forms

The editor shows the same fields for each kind of model step:

| Field | Content |
| --- | --- |
| Agent CLI | The CLI. A chat step does not have this field. |
| Connection | The connections of the namespace. One that the step cannot use is disabled and shows the reason. |
| Model | Suggestions from the models list and the aliases. You can also type any ID or a reference. |
| Effort | The levels that both the CLI and the model accept. |

The first item of Connection tells what the step uses without one, such as "Namespace default (`<name>`)" or "The
CLI's own sign-in". An `agent.run` step that can use neither needs a selection.

When you pick a connection on a chat step, the form removes `provider`, `base_url` and `api_key_name`, and
keeps the model.

Beside the [errors](#errors) that it can find before a run, the editor warns about these problems. They stop
neither a save nor a run:

- a model that is not in the models list, with the closest ID as a suggestion. A reference, an alias and a list
  that was cut give no warning.
- an effort level that the model does not have
- a model that is not one of the allowed models
- a connection whose key was rejected

## REST API

[Spec 107](107-connections.md#rest-api) defines the routes for connections. For model connections, these routes
are added or do more:

| Route | Use |
| --- | --- |
| `GET /connection-providers` | Also lists the presets. |
| `POST /connections` | Creates a model connection with `provider: model`. |
| `PATCH /connections/{name}` | Changes a connection. `key` rotates the key, and a blank `key` keeps it. |
| `GET /connections/{name}/models` | Returns the stored models list at once. |
| `POST /connections/{name}/models/reload` | Reads the models list and returns it. A failed read is not an HTTP error. The list holds the error. |
| `POST /oauth-apps`, `PATCH /oauth-apps/{id}` | Create or change a shared key, with `provider: model`. |
| `GET /oauth-apps/{id}/shares` | Lists the namespaces that have the shared key. |
| `POST /oauth-apps/{id}/shares` | Shares the key with `namespaces`, or with `all`. |
| `GET /model-choices` | Lists what a step can choose from: connections, models, effort levels and aliases, and why a connection does not fit. |

`GET /model-choices` takes `namespace`, `dag` and `consumer`. `consumer` is `chat.completion` or a CLI of
[CLIs](#clis). Any other value gives the status 400.

This request creates a connection with its own key:

```json
{
  "name": "anthropic-main",
  "provider": "model",
  "preset": "anthropic",
  "grant": "api_key",
  "key": "<the API key>"
}
```

`grant` is `api_key`, or `none` for a connection with no key. No response holds a key. `keySet` and
`keyUpdatedAt` tell whether one is set, and since when. An unknown field in a request gives the status 400,
and a body over 1 MiB gives 413.

[Spec 107](107-connections.md#cli) defines the commands `dagu connection add model` and
`dagu connection rotate`.

## Permissions

| Action | Needed role |
| --- | --- |
| Create, change, rotate, share or delete a shared key | `admin` |
| Create, change, rotate or remove a model connection | `manager` or higher in its namespace |
| Set the allowed models of a connection, also on a shared key | `manager` or higher in its namespace |
| Read or reload the models list, or test the connection | `developer` or higher in its namespace |
| Read the choices for a step | Whoever can edit the DAG and read the connections of its namespace |

## Audit

The audit log records each change of a model connection or a shared key, as for
[every connection](107-connections.md#audit). It also records:

- the old and the new origin when a base URL or the models URL changes, since the key goes there from then on
- each Reload, and whether it worked
- each Share

## Errors

**Validation errors.** `dagu validate`, the editor and the start of a run find them:

| Error | Cause |
| --- | --- |
| `adapter_missing` | The CLI cannot use a model connection. |
| `connection_required` | An `agent.run` step has no connection and [cannot use the own sign-in](#the-own-sign-in-with-agentrun), or [Policy](#policy) needs a connection. |
| `effort_unsupported` | The CLI does not accept the effort level. |
| `option_conflict` | An option would change the model access of the CLI, or the step runs in a container. |

**Errors at the start of a run.** They depend on the connection, so `dagu validate` cannot find them. The editor
warns about them:

| Error | Cause |
| --- | --- |
| `... cannot use connection ...` | The connection serves no protocol that the step can use. |
| `connection_required` | [Policy](#policy) needs a connection, and the CLI cannot use `llm.connection`. |
| `effort_unsupported` | The CLI does not accept the effort level with the protocol of the connection. |

A connection that does not exist in the namespace also fails the run here
([Spec 107](107-connections.md#admission-checks)).

**Errors while a step runs.** [Spec 094](094-ai-gateway.md#failure-reasons) lists all of them. These are the most
common:

| Error | Cause | What to do |
| --- | --- | --- |
| `key_rejected` | The model provider rejected the key. | Rotate the key. |
| `reconnect_required` | The key was rejected earlier. | Rotate the key. |
| `model_not_allowed` | The model is not one of the allowed models. | Choose another model, or add it to the list. |
| `model_unknown` | The model provider does not know the model. | Correct the model ID. |

The messages name the connection and the reason:

```text
codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses
connection "anthropic-main": key_rejected: the provider rejected the key; a manager can rotate it on the Connections page
connection "openai-team": model_not_allowed: model "gpt-5" is not in allowed_models of connection "openai-team"
```
