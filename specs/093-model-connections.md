# Spec 093: Model Connections

## Status

Partly implemented. The `experimental_connections` switch of Spec 107,
on by default, turns it off with connections.

Implemented so far:

- The provider `model` with the grants `api_key` and `none`: the
  [Fields](#fields) `preset`, `protocols`, and `allowed_models`, and an
  own key ([Credentials](#credentials)), kept encrypted with its base URLs
  in the connection's token state. A create is `connected` at once, and a
  rotation sets `connected`.
- The [Presets](#presets) as data of the server, for validation and
  defaults. `GET /connection-providers` lists the provider `model` with
  them: each protocol's base URL and auth, and the protocol of the models
  URL, yet no hint for a base URL that a person gives. `dagu connection
  providers` prints them.
- `POST /connections` with `provider: model`, and `PATCH
  /connections/{name}` with `key`, `protocols`, `models_url` of
  `custom`, and `allowed_models` ([REST API](#rest-api)): a write-only
  key, a blank key that keeps the stored one, a base URL or models URL
  change that needs the key again ([Binding](#binding)), closed bodies of
  at most 1 MiB, and responses and [Audit](#audit) entries that show
  origins, `keySet`, and `keyUpdatedAt`.
- The CLI of Spec 107 [CLI](107-connections.md#cli): `dagu connection
  add model`, `rotate`, which read the key from stdin or without echo on
  a terminal, and `list` and `show`.
- Every consumer of Spec 107 refuses a model connection: admission of
  `http.request`, `mcp.call`, and `secrets` entries, mail, the token
  broker, and the coordinator's token answers to workers.
- Admission of model steps: a model connection takes only the consumers
  of [Choosing the Protocol](#choosing-the-protocol), each through its
  protocol order or with `protocol_mismatch`; a model step on a
  connection of another provider, and a reference that mixes a model step
  with another consumer, fail; a run on a worker fails with a loopback
  base URL ([Binding](#binding)).
- The [Keys](#keys) of `chat.completion`: `with.connection`, a model
  entry's `connection` and `name`, and `llm.connection` of the DAG, in the
  order that Keys gives, with the [Errors](#errors) of `dagu validate`
  for `chat.completion`. Each connection that a chat step uses is a
  declared connection of Spec 107 with the consumer `chat.completion`, so
  admission and the editor check it, and the DAG uses the consumer `model`
  of Spec 094 [Version Check](094-ai-gateway.md#version-check), so only a
  worker that reports it gets such a run. In a local run, the step sends
  its model requests through the gateway of Spec 094
  [Local Mode](094-ai-gateway.md#local-mode), and on a worker through the
  gateway in the coordinator over [The RPC](094-ai-gateway.md#the-rpc),
  in the protocol that
  [Choosing the Protocol](#choosing-the-protocol) gives: the
  [Model Traffic](#model-traffic) rules apply, `allowed_models` included,
  and a failure names the connection and the reason of Spec 094. The
  step uses no other credential: in a run without a gateway, a step
  whose models name a connection fails before any request, whatever its
  other entries. A model list may mix a connection with provider entries,
  each with its own credential, so a failed connection entry falls back
  to the next entry as in Spec 059.
- The [Keys](#keys) of `harness.run`: `connection`, `model`, and `effort`
  of the step and of each `fallback` entry, also from the DAG-level
  `harness` block, on each CLI with an adapter of [CLIs](#clis); and
  `llm.model` of the DAG for an attempt on `llm.connection`. A
  `harness.run` step takes `llm.connection` only under
  [Policy](#policy), as the item of `ai.require_connections` states.
  `dagu validate` gives
  the [Errors](#errors) of these keys, `adapter_missing`,
  `effort_unsupported`, and `option_conflict`.
  Each attempt's connection is a declared connection with the CLI as its
  consumer, so admission and the editor check its protocol, and the DAG
  uses the consumer `model`. In a local run and on a worker, an attempt
  of such a CLI runs through the relay of its attempt, as its
  adapter in [Adapters](#adapters) states, and a failure names the
  connection and the reason of Spec 094. A step in a run without a
  gateway fails before any CLI starts, naming the step and the
  connection; the step uses no other credential. A DAG with an attempt
  of a CLI on a connection uses the consumer `model.<cli>` of that CLI,
  so such a run goes only to a worker that runs that adapter. A custom
  harness passes `connection` as a flag.
- The [Keys](#keys) of an `agent.run` step of a CLI with an adapter:
  its `connection`, `model` and `effort`, or `llm.connection` and
  `llm.model`, which it always takes, are a declared connection with the
  consumer of its CLI, and the step runs through the relay of its
  attempt, as the adapter of its CLI states. Such a step with no
  connection fails `dagu validate` and the load of its run with
  `connection_required`, before the first step. A step of a CLI that
  [Spec 091](091-agent-node.md#status) drives, but `claude`, records the
  token counts that the CLI reports, as [Runs](#runs) states.
- The key lookup of the gateway: a request gets the stored key with the
  base URLs and auth saved with it, only while the connection is
  `connected` and each base URL is on its bound hosts. It fails with
  `reconnect_required` while the connection is not `connected`, with
  `key_missing` without a key, and with `connection_unavailable` for a
  base URL off its bound hosts. A rejection of the stored key
  sets `needs_reconnect` as [Connection Status](#connection-status)
  states, and its one `connection.needs_attention` notification says
  "Key rejected" and points to Rotate. The gateway of a local run
  reports a rejection.
- The [Models List](#models-list) of a connection whose preset gives a
  checked models URL, which `deepseek`'s is not yet, and of a `custom`
  connection with `models_url`: the [Read](#read),
  the [Catalog](#catalog) in `connection-catalogs/`, and
  [When Dagu Reads](#when-dagu-reads), with `GET
  /connections/{name}/models`, `POST /connections/{name}/models/reload`,
  and Test, which reads the models, with their
  [Permissions](#permissions) and the [Audit](#audit) of each Reload. A
  read that a rotation or a removal overtakes saves nothing. A read has 5
  seconds beyond `ai.models_timeout_sec` for its waits for another read
  and its save, and a Reload or a Test answers when the read ends.
- The `ai` [Configuration](#configuration), from the configuration file
  only: `models_refresh_hours` and `models_timeout_sec` for the catalogs,
  with their range errors at start and a warning for an unknown key.
  `dagu config --values` prints each key of the block with its value and
  source.
- `ai.require_connections` of [Policy](#policy): a `chat.completion` step
  or model entry on the old keys, and each `harness.run` attempt on a
  CLI's own sign-in, of a custom harness, or of a provider that is a
  reference, fail admission with `connection_required` at the start of a
  run, in steps, foreach bodies, handlers, and local DAGs. The editor
  warns on each, and `dagu validate` and the MCP tool `dagu_change`
  ([Spec 022](022-mcp-change-tool.md)) reject each. A run uses the
  configuration of the process that runs it, a worker's on a worker.
  Under the policy of the process that runs the step, step 2 of the CLI
  order of [Keys](#keys) applies: an attempt of a CLI with an adapter that
  names no connection takes `llm.connection` of the DAG, its own or of the
  base config, with `llm.model` unless it sets a model. `dagu validate`
  and admission give such an attempt, in a handler of the base config
  too, the errors of an own connection, and admission fails it with
  `connection_required` when its CLI cannot use the connection: it is
  missing, is not a model connection, or serves none of the CLI's
  protocols. Whatever the policy, the DAG declares the connection for
  each such CLI, so the run goes only to a worker that reports that CLI's
  consumer, and the coordinator answers its binding and relays for it.
  That declaration never gets a token, and its check admits none of the
  DAG's other uses of the connection.
- `GET /model-choices` ([REST API](#rest-api)), for whoever may edit the
  DAG and read its connections ([Permissions](#permissions)): the model
  connections of the DAG's namespace, or of its workspace while namespaces
  are off, for a consumer of
  [Choosing the Protocol](#choosing-the-protocol). A connection that
  serves none of the consumer's protocols is listed disabled, with the
  reason. Each other one lists the effort levels that the CLI accepts on
  the protocol that it uses there, and the models of its stored catalog,
  with the effort levels that both the CLI there and the model accept, as
  [CLIs](#clis) states. It starts no read of a catalog, however old. The
  answer also names the DAG's `llm.connection`, and `llm.model` when it
  is one model, and the aliases of the CLI's adapter.
- The aliases of [CLIs](#clis): the `claude` adapter lists `fable`,
  `haiku`, `opus`, and `sonnet`, which the CLI documents, and passes them
  unchanged. The other CLIs document no aliases, so their adapters list
  none.
- The [Connections Page](#connections-page) for an own key and no key:
  Add offers Model API, whose preset fills the protocols, base URLs, and
  auth forms, with a password field for the key that each request clears,
  and a warning for an `http` URL. The list shows when the key was set,
  the status, "Key rejected" for `needs_reconnect`, and Works with. The
  connection's page also shows the catalog's count, date, and last error,
  and offers Rotate key, Reload, Test, and Remove, without Reload and Test
  for a connection with no models URL. A model field of the editor adds a
  connection through the same Add.
- Shared key and Share on the [Connections Page](#connections-page), for
  an admin only: Add of the Connections page offers Shared key, which
  creates the key and shares it with picked namespaces, or all namespaces,
  or workspaces while namespaces are off; a refused share keeps the key and
  names the namespaces, and a pick shares it again. The page lists the
  shared keys with their preset, origins, when the key was set, and
  status, and a key's dialog shows where it is shared, with Share, Rotate
  key, and Delete, which a key in use refuses with the connections that
  use it. A connection on a shared key shows the key's name, has no
  Rotate key, and keeps Remove for a manager of its namespace.
- The [Step Forms](#step-forms) of the visual editor, from `GET
  /model-choices`: the Agent CLI, Connection, Model, and Effort fields of
  `chat.completion`, `agent.run`, and `harness.run`; the first item of the
  Connection select, and the connections that the step cannot use, listed
  disabled with the reason; the models by display name and the adapter's
  aliases; the effort levels; the removal of a chat step's old keys at a
  pick; and the warnings. Each
  `fallback` entry keeps the fields of its schema. The first item of a
  `harness.run` step names the CLI's own sign-in also under
  [Policy](#policy), which the editor does not read. The forms read the
  DAG's own `harness` and `harnesses`, not those of the base config.
- [Shared Keys](#shared-keys): `POST /oauth-apps` with `provider: model`,
  `PATCH /oauth-apps/{id}` for its name, key, `protocols`, and
  `models_url`, `POST /oauth-apps/{id}/shares` with picked namespaces, or
  with all namespaces while namespaces are on, and `GET
  /oauth-apps/{id}/shares`, the share list, all admin only. While
  namespaces are off, a share picks workspaces. A connection on the key is
  `connected` at once, shows the key's name and status, and serves the
  key lookup, its catalog, which all its connections share, Test, and
  `GET /model-choices`. A rejection of the key sets the app's status, and
  a new key sets it back.

Not implemented yet: the items 4 and 6 of the
adapter [Contract](#contract), the item 5 for `harness.run` and for an
`agent.run` step of `claude`, the gateway of Spec 094 beyond
`chat.completion` and the adapters of [CLIs](#clis), Shared key in the
Add of a model field of the editor, the DAGs that name a connection on
its row and on Remove, and the connection of a model step in its status
([Runs](#runs)).

**Open items.** These points are not decided:

- Subscriptions, such as a Claude or ChatGPT plan. This draft stores no
  subscription credential: Spec 107 defines no OAuth app for the
  provider `model`, and Anthropic's terms restrict storing or relaying a
  subscription token in another product. A `harness.run` step uses the
  CLI's own sign-in for a subscription, and so does an `agent.run` step
  of a CLI with no adapter. An `agent.run` step of a CLI with an adapter
  has no path for one yet.
- Whether a page sums the token counts of [Runs](#runs) per connection,
  and through which index.
- The protocols that each preset serves. A value marked "To verify" is
  not checked.
- Whether a connection's read and the list of connections carry the
  catalog's count, date, and last error, as the example of
  [A Model Connection](#a-model-connection) and the
  [Connections Page](#connections-page) show. Spec 107 lets a list read
  only two records per connection, and the catalog is a third.

This spec extends [Spec 107: Connections](107-connections.md) with the
provider `model`. It uses [Spec 102: Namespaces](102-namespaces.md) for
ownership and base config. [Spec 059](059-chat-completion.md),
[Spec 067](067-harness.md), and [Spec 091](091-agent-node.md) define
the steps that use a model connection. [Spec 095](095-mcp-servers.md) and
[RFC 026](../rfcs/026-mcp-tools-for-ai-steps.md) give the same steps
their MCP tools.

## Scope

This spec defines:

- the provider `model` of a connection: its fields, credentials, status,
  and presets
- shared keys: one key that connections in several namespaces use
- the models list of a connection
- the step keys `connection`, `model`, and `effort` of `chat.completion`,
  `agent.run`, and `harness.run`, and the keys `connection` and `model` of
  the DAG-level `llm` block
- CLI adapters: what an adapter does, and which CLIs have one
- the policy that makes steps use model connections
- the model controls of the UI, and the routes they use

This spec does not define:

- connection records, names, ownership, the broker, binding, events,
  permissions, and audit, beyond what this spec adds. See Spec 107.
- the gateway that adds the key to each request. See Spec 094.
- MCP servers. See Spec 095 and RFC 026.
- the other keys of `chat.completion` (Spec 059), `harness.run`
  (Spec 067), and `agent.run` (Spec 091).

## Goal

- A workflow author names a connection and a model. The author never
  writes a key in a DAG, in a file, or in an environment variable.
- The same keys work for `chat.completion` and for every CLI that has an
  adapter, as [CLIs](#clis) lists them.
- An admin adds a key once, shares it with namespaces, and rotates it in
  one place.
- On a personal machine, an agent step runs with the CLI's own sign-in
  and no setup.
- An author sees a combination that cannot work while editing, not when
  a run fails.

## Overview

This section is informative. The sections after it state the rules.

An admin adds a provider's API key once, as a shared key, and shares it
with namespaces. A manager can instead add a key that only one namespace
uses. A DAG author names a connection and a model, and never writes the
key.

```mermaid
flowchart LR
  app["Shared key openai-team<br/>server-wide, added by an admin"]
  mgr["Manager of namespace A"]
  subgraph pa["Namespace A"]
    ca["Connection openai-team<br/>no key of its own"]
    own["Connection anthropic-main<br/>its own key"]
    s1["Step<br/>connection: openai-team"]
    s2["Step<br/>connection: anthropic-main"]
  end
  subgraph pb["Namespace B"]
    cb["Connection openai-team<br/>no key of its own"]
  end
  app -- Share --> ca
  app -- Share --> cb
  mgr -- adds --> own
  ca -- used by --> s1
  own -- used by --> s2
```

At run time, the CLI of a step sends its model requests to a relay, with
the relay secret as its key. The gateway adds the real key, and removes
it from every answer. The step holds only the relay secret.

```mermaid
sequenceDiagram
  participant C as CLI of the step
  participant R as Relay on 127.0.0.1
  participant G as Gateway<br/>coordinator, or the process of a local run
  participant P as Provider
  C->>R: model request, relay secret as the key
  R->>G: request
  Note over G: checks the operation and allowed_models<br/>drops the client's credentials<br/>adds the key
  G->>P: request with the key
  P-->>G: response
  Note over G: removes the key and the secret parts of URLs
  G-->>R: response
  R-->>C: response
```

A step that names no connection keeps the CLI's own sign-in, except an
`agent.run` step of a CLI with an adapter, so a personal machine needs no
setup. [Policy](#policy)
states when a step needs a connection.

## Terms

A model connection is a connection of Spec 107 with the provider `model`.

A protocol is the form of a model API: its paths, headers, and bodies.

| Protocol | API |
| --- | --- |
| `anthropic-messages` | Anthropic Messages: `POST /v1/messages` |
| `openai-chat` | OpenAI Chat Completions: `POST /chat/completions` |
| `openai-responses` | OpenAI Responses: `POST /responses` |
| `gemini-generate-content` | Gemini API: `POST /v1beta/models/{model}:generateContent` and `:streamGenerateContent` |

A preset is a row group of [Presets](#presets). It gives one provider's
defaults.

A shared key is an app of Spec 107 with the provider `model`. It holds one
key, and connections in several namespaces use it.

An adapter is the part of Dagu that points one CLI at the gateway of its
step. A CLI is a harness provider of Spec 067, such as `claude` or
`codex`.

A CLI's own sign-in is the credential the CLI finds by itself: its login
state, its config files, or its environment.

The gateway, the relay, and the relay secret are as in Spec 094.

## Model Connections

### Fields

A model connection has the Spec 107 metadata fields `name`, `namespace`,
`provider`, `app`, `grant`, and `holder`, and these fields:

| Field | Values and rules |
| --- | --- |
| `preset` | A preset ID, or `custom`. Fixed at creation |
| `protocols` | A map from a protocol to its `base_url` and `auth`. At least one entry. A preset fills it, and a person may remove an entry. `custom` sets each entry |
| `models_url` | `custom` only. A URL and the one protocol of the connection whose auth and response form a read uses, other than `gemini-generate-content`. See [Models List](#models-list) |
| `allowed_models` | Optional. Model IDs as the provider receives them, matched exactly. Empty means every model. At most 1000 distinct IDs, each 1 to 256 bytes of UTF-8 with no control character |

- `base_url` is an `https` URL with no user information, query, or
  fragment. A local-model preset and `custom` also accept `http`, and the
  UI warns that the key crosses the network unencrypted. `models_url`
  follows the rules of a `base_url` of `custom`, `http` included.
- `auth` is `x-api-key`, `x-goog-api-key`, or `bearer`: the key in the
  header of that name, or in `authorization: Bearer <key>`. Each sends an
  API key: a model connection holds no subscription token.
- `grant` is `api_key` or `none`. `app` names a shared key, and is empty
  otherwise. See [Credentials](#credentials). Spec 107 lists the provider
  `model` and these grants.
- `services`, `scopes`, `bound_hosts`, and `resource` do not
  apply.
- `allow_token_export` is always off. No step, `secrets` entry, or route
  reads the key of a model connection. Only the steps of [Keys](#keys)
  use one. Any other consumer that names one, such as `http.request` or a
  `secrets` entry with `provider: connection`, fails admission.

### Credentials

| Credential | `grant` and `app` | Where the key is | Who adds it |
| --- | --- | --- | --- |
| Own key | `api_key`, no `app` | In the connection's token state, encrypted | `manager` or above in the namespace |
| Shared key | `api_key`, `app` names a [shared key](#shared-keys) | In the app | An admin, through Share |
| No key | `none`, no `app` | Nowhere. Valid for a local-model preset only | `manager` or above in the namespace |

- A key is write-only. After a save, no route and no page shows it, or
  any value derived from it. Pages show only that a key is set, and when.
- A key is not empty, is valid UTF-8 with no control character, and has
  at most 8192 bytes. A save does not call the provider.
- A key is a provider's API key. A subscription token, such as the token
  of `claude setup-token`, is not a key of this spec. See
  [Status](#status).
- A rotation replaces the key in one place: the connection for an own key,
  the app for a shared key. Every connection on a shared key sends the new key
  from its next request. A key, its URLs, and its auth change together:
  each request uses the URLs and auth saved with the key it sends.
- The key is stored as Spec 107 [Records](107-connections.md#records)
  state: encrypted with the server's key, and never in the secret store.

### Connection Status

This spec adds these transitions to Spec 107, for the grants `api_key` and
`none`:

| From | To | When |
| --- | --- | --- |
| none | `connected` | The connection is created |
| `connected` | `needs_reconnect` | The provider rejects the stored key in its answer to a model request of a step that carried it: a 401, or a Gemini API error whose `ErrorInfo` reason is `API_KEY_INVALID`. A catalog read's 401 is only a catalog error |
| `needs_reconnect` | `connected` | The key is rotated |

- A rejection causes no refresh and no retry, since a key has no refresh.
  It changes the status only when the rejected key, with its URLs and
  auth, is still the stored one, so a late rejection from before a change
  does nothing.
- A 403 changes no status. It can deny one model and allow others.
- For a connection on a shared key, the rejection sets the app's status to
  `invalid` in place of the connection's, and a rotation of the app sets
  it back to `ok`. Every connection on the app shows the status.
- The change records the event `connection.needs_attention` of Spec 107,
  once, however many runs see the rejection. The UI calls this status "Key
  rejected". The event points to Rotate on the Connections page, not to
  a reconnect.

### Shared Keys

- A shared key is an app with the provider `model`. It holds `preset`,
  `protocols`, `models_url`, and the key, encrypted as Spec 107 keeps a
  client secret. It has no `kind`, `client_id`, `client_type`, or
  `endpoints`. Apps are server-wide, as Spec 107 states.
- Only an admin creates, changes, rotates, shares, or deletes a shared
  key. A rotation works while connections use the key. Only a delete
  needs the key unused.
- Only Share attaches a shared key to a namespace. A connection request
  that names a `model` app is refused.
- Share picks namespaces, or all namespaces. Dagu creates, in each picked
  namespace, a connection of the app's name with the grant `api_key` and
  that app. With all namespaces, a namespace created later gets one too.
  Share refuses a namespace that already has a connection of that name, and
  the error names the namespace.
- A connection on a shared key holds no key. It takes `preset`,
  `protocols`, and `models_url` from the app. A manager of its namespace
  may set its `allowed_models`, or remove it. Removing it leaves the
  connections of other namespaces working.
- An app that a connection uses cannot be deleted, as Spec 107 states.
  The share list shows where each connection is used.

### Binding

- The bound hosts of a model connection are the hosts of its `base_url`
  entries and of its models URL. A person adds no other host.
- Spec 107 [Binding](107-connections.md#binding) applies to the gateway
  and to the models reader, with one exception: a local-model preset or
  `custom` sends the key over `http` to a base URL that a person entered,
  and `custom` also to a `models_url` that a person entered.
- A redirect from a model request fails the request.
- A loopback base URL names the Dagu host. A run on a worker fails
  admission with such a connection, since its gateway is not there.
- On a connection or a shared key that holds a key, a change that adds
  or changes a base URL or a models URL needs the key again in the same
  request, so no one can send a stored key to a URL of their choosing.
- Each base URL and models URL is a credential past its origin, since a
  path or query can hold a secret. Dagu stores it encrypted, as the key.
  Reads, errors, and audit entries show only the origin.
- Dagu removes the key, and each URL past its origin or any part of it
  that can hold a secret, from everything a provider returns before Dagu
  stores it, shows it, or passes it to a
  step: responses, errors, and catalogs. A model ID that holds one is
  dropped.

### Presets

The presets are data of the server. A new row needs no change to a DAG.
Each preset lists the protocols its provider serves. One connection
serves all of them with one key.

| Preset | Protocol | Base URL | Auth | Models URL |
| --- | --- | --- | --- | --- |
| `anthropic` | `anthropic-messages` | `https://api.anthropic.com` | `x-api-key` | `https://api.anthropic.com/v1/models` |
| `openai` | `openai-responses` | `https://api.openai.com/v1` | `bearer` | `https://api.openai.com/v1/models` |
| | `openai-chat` | `https://api.openai.com/v1` | `bearer` | |
| `google-gemini` | `gemini-generate-content` | `https://generativelanguage.googleapis.com` | `x-goog-api-key` | |
| | `openai-chat` | `https://generativelanguage.googleapis.com/v1beta/openai` | `bearer` | `https://generativelanguage.googleapis.com/v1beta/openai/models` |
| `mistral` | `openai-chat` | `https://api.mistral.ai/v1` | `bearer` | `https://api.mistral.ai/v1/models` |
| `deepseek` | `openai-chat` | `https://api.deepseek.com` | `bearer` | To verify: `https://api.deepseek.com/models` |
| | `anthropic-messages` | `https://api.deepseek.com/anthropic` | `x-api-key` | |
| `xai` | `openai-chat` | `https://api.x.ai/v1` | `bearer` | `https://api.x.ai/v1/models` |
| | `openai-responses` | To verify: `https://api.x.ai/v1` | `bearer` | |
| `groq` | `openai-chat` | `https://api.groq.com/openai/v1` | `bearer` | `https://api.groq.com/openai/v1/models` |
| `openrouter` | `openai-chat` | `https://openrouter.ai/api/v1` | `bearer` | `https://openrouter.ai/api/v1/models` |
| | `anthropic-messages` | `https://openrouter.ai/api` | `bearer` | |
| | `openai-responses` | To verify: `https://openrouter.ai/api/v1` | `bearer` | |
| `zai` | `openai-chat` | `https://api.z.ai/api/paas/v4` | `bearer` | To verify |
| | `anthropic-messages` | `https://api.z.ai/api/anthropic` | To verify: `bearer` | |
| `together` | `openai-chat` | `https://api.together.ai/v1` | `bearer` | `https://api.together.ai/v1/models` |
| `ollama` | `openai-chat` | `http://localhost:11434/v1` | `bearer`, no key | `http://localhost:11434/v1/models` |
| | `anthropic-messages` | `http://localhost:11434` | `bearer`, no key | |
| | `openai-responses` | To verify: `http://localhost:11434/v1` | `bearer`, no key | |
| `vllm` | `openai-chat` | None. Hint: `http://<host>:8000/v1` | `bearer` | `<base_url>/models` of `openai-chat` |
| | `anthropic-messages` | None. Hint: `http://<host>:8000` | To verify | |
| `litellm` | `openai-chat` | None. Hint: `http://<host>:4000/v1` | `bearer` | `<base_url>/models` of `openai-chat` |
| | `anthropic-messages` | None. Hint: `http://<host>:4000` | `x-api-key` | |
| `custom` | Chosen by a person | Set by a person | Set by a person | `models_url`, or none |

- A preset gives defaults. A person may change a base URL or an auth form,
  and may remove a protocol. A person cannot add a protocol that the
  preset lacks; `custom` serves any provider.
- The local-model presets are `ollama`, `vllm`, and `litellm`. They accept
  `http` and the grant `none`. A row with no base URL needs one from
  the person.
- The models URL belongs to the protocol of its row, and a read uses that
  protocol's base URL and auth. When the URL starts with that protocol's
  default base URL, Dagu puts the connection's base URL in its place.
  Another URL holds only while that base URL keeps its default. A
  connection that changed it that way, or removed the protocol, has no
  models URL, so the key never goes to a host that a person did not set.
- The contributor of #3730 checked each value not marked "To verify"
  against the provider's documentation on 2026-11-04. The row of
  `gemini-generate-content` follows the requests of gemini CLI 0.73.0.

## Models List

### Catalog

- Dagu keeps a model catalog for each connection with a models URL, and
  one for each shared key, which its connections read. A catalog holds
  each model's ID, display name, and effort levels, the time of the last
  good read, `truncated`, and the last error with its time. It holds no
  secret.
- The catalog sits beside the tool catalogs of Spec 107, in
  `connection-catalogs/`.
- The catalog serves suggestions, display names, effort levels, the
  editor's warnings, and the suggestion of
  [`model_unknown`](#errors). It never blocks a run or a save.

### Read

- A read is a `GET` of the models URL, with the key in its auth form,
  through the binding rules. It follows no redirect.
- For `anthropic-messages`, the read sends `anthropic-version: 2023-06-01`
  and `limit=1000`. While `has_more` is true, it reads the next page with
  `after_id` set to the field `last_id`, up to 10 pages. A page whose
  `has_more` is true and whose `last_id` is not new is an error.
- For the OpenAI protocols, the read takes the field `data` of one
  response, and each item's `id`. A response with no `data` is an error.
- A response is at most 4 MiB. The catalog keeps the first 5000 IDs. It
  drops an empty ID, an ID over 256 characters, an ID that is not valid
  UTF-8, and a repeated ID. Dagu does not change an ID.
- `truncated` is true when the read stopped at 5000 IDs or 10 pages.
- For `anthropic-messages`, the catalog also keeps `display_name` and the
  effort levels whose field `capabilities.effort.<level>.supported` is
  true, from `low`, `medium`, `high`, `xhigh`, and `max`. A bad detail
  drops that detail and keeps the model.
- A failed read keeps the last good list and records the error: the
  provider's status, or the cause of the failure. The read never reads
  the body of an error response, since a provider can echo the key there.
- `ai.models_timeout_sec` limits one read, all its pages together. A read
  has 5 seconds more for its waits for another read and its save, so with
  the default a Reload or a Test answers within 25 seconds. A larger value
  can exceed the default timeout of 30 seconds of `dagu connection test`.

### When Dagu Reads

- A create, a rotation, a change of a base URL or of `models_url`, and a
  person's Reload start a read. The create, the rotation, and the change
  answer without waiting for it. Reload waits for it.
- A reader that finds the catalog older than `ai.models_refresh_hours`
  starts one read in the background and uses the catalog it has. Dagu
  runs no periodic task for catalogs.
- On one host, at most one read of a catalog runs at a time. A failed read
  answers the readers of its process for 60 seconds without a new read.

## Steps

### Keys

`chat.completion`, `agent.run`, and `harness.run` take these keys under
`with`. The DAG-level `llm` block takes `connection` and `model`.

| Key | Rule |
| --- | --- |
| `connection` | The name of a model connection of the run's namespace. A literal: a reference fails validation. `with.connection` and each `fallback` entry's `connection` on a provider with an adapter, the `connection` of each chat model entry, and `llm.connection` when the DAG has a step that can use it, are sources of Spec 107 [Declared Connections](107-connections.md#declared-connections) |
| `model` | A model ID of the connection, or an alias that the CLI's adapter lists. May be a `${...}` reference |
| `effort` | `low`, `medium`, `high`, `xhigh`, or `max`. `chat.completion` keeps `thinking` of Spec 059 instead |

A `chat.completion` step takes the first of these that applies:

1. A `model` list: each entry names its own `connection` or `provider`.
2. `connection`: that connection.
3. `provider`: the old keys of Spec 059, with no connection.
4. `llm.connection` of the DAG.
5. Spec 059 as it stands.

A CLI step takes the first of these that applies:

1. `connection`: that connection.
2. When [Policy](#policy) requires a connection: `llm.connection` of the
   DAG, when its adapter accepts one of the connection's protocols.
3. The CLI's own sign-in. `model` and `effort` keep Spec 067 behavior.

The same order for a CLI with an adapter, with [Policy](#policy):

```mermaid
flowchart TD
  c{"with.connection set?"}
  c -- yes --> use["That connection"]
  c -- no --> p{"agent.run step of a CLI with an adapter,<br/>or ai.require_connections?"}
  p -- no --> own["The CLI's own sign-in"]
  p -- yes --> l{"llm.connection serves<br/>a protocol of the CLI?"}
  l -- yes --> llm["llm.connection"]
  l -- no --> err["Fails with connection_required"]
```

- A CLI step with an adapter that names no connection can take
  `llm.connection` by step 2, so the DAG declares it for that CLI whatever
  the policy. A run uses it, and admission checks it, only under
  [Policy](#policy). The declaration lets a worker read the connection's
  binding, never its token.
- A step that takes a connection and sets no `model` takes `llm.model`
  when it is one model and `llm.connection` names the same connection.
  Otherwise it fails
  validation.
- A namespace's base config sets `llm` for every DAG of the namespace, as
  Spec 102 [Base Config](102-namespaces.md#base-config) states. So
  `llm.connection` in the base config is the namespace's default model.
  It does not configure the decision loop of an agent DAG, which keeps
  the model keys of Spec 032. A DAG's `llm` that sets `provider` or a
  model list replaces an inherited `connection` and its model, and one
  that sets `connection` replaces an inherited `provider`, its keys, and
  its model, so a connection of one level never pairs with a model or
  provider of another.
- `chat.completion` with `connection` rejects `provider`, `base_url`, and
  `api_key_name`. The connection's protocol decides the request. For
  `agent.run` and `harness.run`, `provider` names the CLI and stays.
- A model list entry of `chat.completion` takes `connection` and `name`,
  beside the entries with `provider` of Spec 059. An entry with
  `connection` rejects `provider`, `base_url`, and `api_key_name`, and
  always uses its connection's URLs and auth. A step-level `base_url` or
  `api_key_name` applies only to the entries with `provider`.
- In `harness.run`, `connection` is a reserved key for a provider with an
  adapter, never passed as a CLI flag. A custom harness keeps it as a
  flag in an attempt without `args`, and cannot take it in one with
  `args`, as Spec 067 [Arguments](067-harness.md#arguments) states. With `connection`, the adapter handles
  `model` and `effort`, and passes neither as a flag of its own name.
  Without it, both keep their Spec 067 behavior. Each `fallback` entry
  takes the same keys. A step whose `provider` is a reference cannot
  have `connection`, since its meaning depends on the provider.
- A step that uses a model connection, by any rule above, cannot have a
  CLI option that changes the CLI's provider, base URL, credential, or
  server, such as `server` or `managed: true` for `opencode`, or
  `cloud: true` for `codex`, since Codex Cloud uses its own sign-in.
  Such a step fails with `option_conflict`. Each adapter lists such
  options. Dagu reads each long option in `args` by its name, and refuses
  each short option, such as `-c`, of a CLI whose adapter lists any, since
  it cannot tell which option a short option names.

### Choosing the Protocol

A step uses the first protocol, in this order, that both the connection
and its consumer accept:

| Consumer | Protocols, in order |
| --- | --- |
| `chat.completion` | `anthropic-messages`, `openai-chat` |
| `aider` | `openai-chat`, `anthropic-messages`, `gemini-generate-content` |
| `claude` | `anthropic-messages` |
| `cline` | `anthropic-messages`, `openai-chat`, `gemini-generate-content` |
| `codex` | `openai-responses` |
| `copilot` | `anthropic-messages`, `openai-responses`, `openai-chat` |
| `deepseek` | `openai-chat`, `openai-responses`, `anthropic-messages`, `gemini-generate-content` |
| `droid` | `anthropic-messages`, `openai-responses`, `openai-chat` |
| `gemini` | `gemini-generate-content` |
| `goose` | `anthropic-messages`, `openai-responses`, `openai-chat` |
| `kilo` | `anthropic-messages`, `openai-responses`, `gemini-generate-content`, `openai-chat` |
| `opencode` | `anthropic-messages`, `openai-chat` |
| `pi` | `anthropic-messages`, `openai-responses`, `openai-chat` |
| `qwen` | `openai-chat`, `anthropic-messages` |

A step whose connection serves none of its consumer's protocols fails
admission with `protocol_mismatch`.

`cline` takes no `openai-responses`: its provider for that API adds a
hosted image tool that no setting removes, and its OpenAI-compatible
provider sends no effort on it.

`aider` takes no `openai-responses`: litellm, which sends its requests,
reaches that API only under a model name with the prefix
`openai/responses/`, which aider does not document.

### Policy

- An `agent.run` step of a CLI with an adapter never uses the CLI's own
  sign-in: it always uses a model connection. An `agent.run` step of a provider with no adapter runs on
  the CLI's own sign-in (Spec 091).
- Any other step with no model connection uses the CLI's own sign-in, or
  the old keys of `chat.completion`.
- With `ai.require_connections: true`, a step that would use a
  CLI's own sign-in, and a `chat.completion` step on the old keys, fail
  admission with `connection_required`. The rule applies to each model
  entry of a chat step and to each `fallback` attempt of `harness.run`.
  It also fails an attempt of a custom harness, which no adapter can
  point at the gateway.
- A step runs as the Dagu user, an `agent.run` step included. On a host
  that holds the connections, the coordinator or a server that runs DAGs
  locally, a step can read `<data_dir>`, which holds
  `auth/encryption_key` by default. There a connection does not hide its
  key from the agent or from DAG authors. Creating a connection on a
  server that runs DAGs locally says so, as Spec 107 states. A separate
  worker never holds the key ([Spec 094](094-ai-gateway.md#where-the-gateway-runs)).

## Adapters

### Contract

For a step with a model connection, an adapter:

1. Points the CLI at the gateway of its step for the chosen protocol: the
   relay address as the base URL, and the relay secret as the credential.
   The relay secret never appears in process arguments. It goes in an
   environment variable or in a file of mode `0600`, and step logs mask
   it, as RFC 026 masks the gateway token.
2. Removes every other credential source of the CLI: its provider
   variables, its stored login, and its project config files that can
   change the provider. The CLI runs with a home or config directory
   that holds no login. Of the host's environment, the adapter removes
   each variable that picks the CLI's model, route, key, effort,
   permissions, or what it loads, and passes the host's telemetry
   settings, such as `OTEL_*`, `LANGFUSE_*`, and goose's
   `SECURITY_PROMPT_CLASSIFIER_*`, through as the operator's choice.
3. Passes the model ID, and maps `effort` to the CLI's levels. For each
   attempt, the adapter gets the protocol, the relay address, the model,
   and the effort level, and gives each to the CLI only in the form that
   the CLI reads: a flag, a variable, or a file of the attempt's config
   directory. `gemini`, for example, has no effort flag and gets the level
   only in its settings.
4. Writes the step's `mcp_servers` (RFC 026) into the CLI's MCP config,
   when the CLI supports MCP. See Spec 095.
5. Reads the token counts from the CLI's JSON output, when the CLI
   reports them.
6. Names the CLI versions that its conformance tests ran with. Another
   version runs, and the step log says that the version is untested.

### CLIs

The values come from the help and documentation of Aider 0.86.2, Claude
Code 2.1.347, cline 3.0.76, codex-cli 0.177.4, GitHub Copilot CLI 1.0.126,
DeepSeek Harness (dsh) 0.3.0-rc.2, droid 1.33.0, gemini CLI 0.73.0, goose
1.63.0, Kilo Code CLI 7.8.40, opencode 2.5.1, pi 1.10.0, and Qwen Code
0.30.0. Each adapter's conformance test confirms them.

| CLI | Gateway | Removed | Model | Effort |
| --- | --- | --- | --- | --- |
| `aider` | Model settings `aider/extra_params`, which apply to every model above its own settings, with the model of `--model` as `model`, the litellm provider of the protocol as `custom_llm_provider`, the relay `base_url`, with `/v1beta` for the Gemini API, and the secret as `api_key` `os.environ/<variable>`, and on `openai-chat`, whose `extra_body` litellm sends as fields of the body, the model ID as `extra_body.model`. They are in `.aider.model.settings.yml` of a new home for each attempt, `HOME` and, on Windows, `USERPROFILE`, and `AIDER_MODEL_SETTINGS_FILE` names that file, so it loads after the model settings of the project, and no model settings of the project change the model, the protocol, the route, or the key. `.aider.model.metadata.json` of the home describes the model, so aider downloads no model catalog | Every `AIDER_`, `OPENAI_`, `ANTHROPIC_`, `GEMINI_`, and `LITELLM_` variable, `GOOGLE_API_KEY`, `USE_LITELLM_PROXY`, and `GITHUB_COPILOT_TOKEN`, which aider trades for a key at GitHub. The new home, so no login and no user config loads; git keeps the global config of the user, so the commits of aider keep the user's name. `PYTHON_DOTENV_DISABLED=1`, so no `.env` file of the user, the project, or `--env-file` loads. `AIDER_ANALYTICS`, `AIDER_CHECK_UPDATE`, `AIDER_SHOW_RELEASE_NOTES`, `AIDER_SHOW_MODEL_WARNINGS`, and `AIDER_DETECT_URLS` set to `false`, and `LITELLM_LOCAL_MODEL_COST_MAP=True`, so the CLI sends no analytics, checks for no update, opens no page of a warning, and fetches no URL of the prompt and no model catalog. `BROWSER=true`, so the URL of an error, which aider opens with Python's `webbrowser` when stdin ends, goes to `true` and no browser opens. Windows has no `true` command, so there aider can still open such a URL in the default browser. `alias`, `api-key`, `anthropic-api-key`, `openai-api-key`, `openai-api-base`, `set-env`, `env-file`, `model-settings-file`, `weak-model`, and `editor-model` are an `option_conflict` | `--model <provider>/<model>`, with the litellm provider of the protocol, `openai`, `anthropic`, or `gemini`, which keeps the protocol whatever the model ID. The same model is `--weak-model` and `--editor-model`, so every request names it | `--reasoning-effort` with `--no-check-model-accepts-settings`, since aider otherwise drops the level for a model outside its own list: `low` to `max` on `openai-chat`. None on `anthropic-messages` and `gemini-generate-content`, where litellm sends the level of aider in no field of the API |
| `claude` | `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` | `MAX_THINKING_TOKENS`, `CLAUDE_ENV_FILE`, `CLAUDE_AGENT_SDK_DISABLE_BUILTIN_AGENTS`, and every other `ANTHROPIC_` and `CLAUDE_CODE_` variable but those of telemetry, such as `CLAUDE_CODE_ENABLE_TELEMETRY`. A new, empty `CLAUDE_CONFIG_DIR` for each attempt, with `--setting-sources user`, so no project or local settings file loads. `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1`, so the CLI ignores the provider, endpoint, and credential variables of any settings file | `--model` | `--effort`: `low` to `max` |
| `cline` | The last used provider of a generated `providers.json` in `data/settings` of a new `CLINE_DIR` for each attempt, a private folder where the CLI keeps its settings and sessions: `anthropic`, `openai-compatible` or `gemini` for the protocol, with the relay `baseUrl`. The relay secret in `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` and `GEMINI_API_KEY` | Every `CLINE_`, `ANTHROPIC_`, `OPENAI_`, `GEMINI_` and `GOOGLE_GENERATIVE_AI_` variable, so no other config folder, provider, route or key loads. `CLINE_SESSION_BACKEND_MODE=local`, so the session runs in the process of the CLI and no hub daemon outlives the attempt with its key. `CLINE_TELEMETRY_DISABLED=1` and `CLINE_NO_AUTO_UPDATE=1`. `CLINE_TRUST_WORKSPACE=1`, so a CLI that refuses to run without a person in a folder that its data folder does not trust runs in the working directory of the step, which the author chooses. The options `key`, `config`, `data-dir` and `zen` are an `option_conflict` | `--model` | `--thinking`: `low` to `xhigh` |
| `codex` | `model_provider = "dagu"`, and `model_providers.dagu` with the relay `base_url`, `wire_api = "responses"`, `env_key`, a variable that holds the relay secret, and `request_max_retries` and `stream_max_retries` of 0, so the CLI retries no model request. They are in the `config.toml` of a new `CODEX_HOME` for each attempt, a private folder where the CLI keeps its state | Every `OPENAI_` and `CODEX_` variable, `OPENAI_API_KEY`, `OPENAI_BASE_URL`, and `CODEX_API_KEY` among them. The new `CODEX_HOME`, so no login and no user config loads; a project config cannot set the provider. `config`, whose values rank above every config file, and `profile` are an `option_conflict` | `-m` | `model_reasoning_effort` of the `config.toml`: the levels the model lists |
| `copilot` | `COPILOT_PROVIDER_BASE_URL` with the relay address, `COPILOT_PROVIDER_TYPE` and `COPILOT_PROVIDER_WIRE_API` of the protocol, and `COPILOT_PROVIDER_API_KEY` | Every other `COPILOT_` variable but `COPILOT_CACHE_HOME`, `COPILOT_PROVIDERS_CONFIG`, `COPILOT_PROVIDER_BEARER_TOKEN`, `COPILOT_GITHUB_TOKEN`, and `COPILOT_ALLOW_ALL` among them. Every `GITHUB_COPILOT_` variable, so neither `GITHUB_COPILOT_PROMPT_MODE_REPO_HOOKS`, `GITHUB_COPILOT_PROMPT_MODE_WORKSPACE_MCP`, nor `GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS` loads the hooks, MCP servers, or extensions of the working directory. A new `COPILOT_HOME` for each attempt, a private folder where the CLI keeps its state, so no login, config, MCP server, instruction, agent, or skill of the user loads. `COPILOT_OFFLINE=true`, so the CLI uses no GitHub login and sends no telemetry of its own, and `COPILOT_AUTO_UPDATE=false`. The cache of the CLI, which holds its unpacked program and other data that it can fetch again, and no login or config, is `COPILOT_CACHE_HOME` or the CLI's default cache folder of the user, shared by every attempt, since a new cache unpacks the program again | `--model` | `--reasoning-effort`: `low` to `max` |
| `deepseek` | A `dagu` route of the pi-ai package of dsh, with the `api` of the protocol, the relay `baseURL`, with `/v1beta` for the Gemini API, the secret in the variable that `apiKeyEnv` names, and no retry of the CLI. It is in the patch layer `cordis.patch.yml` of a new `DSH_HOME` for each attempt, a private folder where the CLI keeps its state and its sessions | `DSH_HOME` and every `DEEPSEEK_` variable, so no login, user settings, or patch layer of the user loads. `DSH_PERMISSION_MODE`, so the permission preset is the `workspace-write` of the profile, and the tools `write` and `edit` stay in the workspace. `DEEPSEEK_API_KEY` set and empty, so neither a `.env` file of the working directory nor the web search of the CLI sends a DeepSeek key. `--patch` is an `option_conflict` | `agent-default-model` of the patch layer | `reasoningEffort` of `agent-default-model`: `low` to `max`, and `low` to `xhigh` on `gemini-generate-content`, since the Gemini API has no level above `xhigh` |
| `droid` | A custom model `custom:<model>` in the `settings.json` of the folder `.factory` of a new `FACTORY_HOME_OVERRIDE` for each attempt, with the provider type of the protocol, `anthropic`, `openai`, or `generic-chat-completion-api`, the relay `baseUrl`, and the secret as `${<variable>}`. The folder is private, and the CLI keeps its state and its sessions there. `FACTORY_DISABLE_KEYRING=1`, so the CLI keeps no login in the keyring of the system | Every `FACTORY_` and `DROID_` variable, `FACTORY_API_KEY` among them, so no login, user settings, or other route loads; `--settings`, `--trust-folder`, `--spec-model`, `--worker-model`, and `--validator-model` are an `option_conflict`. Project files, with `--require-folder-trust`, so no project settings, hooks, MCP servers, skills, droids, or instruction files such as `AGENTS.md` load. Factory's network, with `--no-telemetry`, `--no-cloud-sync`, and `FACTORY_API_BASE_URL`, which droid does not document, set to an address that no connection reaches | `--model custom:<model>` | `--reasoning-effort`: `low` to `xhigh`, also the `reasoningEffort` of the custom model, since droid applies only a level of the model. A model ID equal to the ID of a built-in model of Factory gets the levels of that model instead: droid replaces a level that the built-in model lacks with the default level of that model and reports no error, such as `off`, no thinking, for `xhigh` on `claude-sonnet-4-5-20250929` |
| `gemini` | `GOOGLE_GEMINI_BASE_URL`, `GEMINI_API_KEY`, and `GOOGLE_GENAI_API_VERSION=v1beta`, with `security.auth.selectedType="gemini-api-key"` in the settings file of a new `GEMINI_CLI_HOME` for each attempt, a private folder where the CLI keeps its state. The settings also turn off the retries of the CLI and its usage statistics | Every `GEMINI_` and `GOOGLE_` variable, `GOOGLE_API_KEY`, `GOOGLE_GENAI_USE_VERTEXAI`, and `GOOGLE_APPLICATION_CREDENTIALS` among them. The new `GEMINI_CLI_HOME`, so no login and no user settings, extension, or policy load. `GEMINI_CLI_SYSTEM_SETTINGS_PATH` and `GEMINI_CLI_SYSTEM_DEFAULTS_PATH` name no file, so no system settings load. `--skip-trust`, so no project settings load. An empty `GEMINI_CLI_CUSTOM_HEADERS`, so no `.env` file adds a header to the model requests | `--model`, with the settings `experimental.dynamicModelConfiguration`, `modelConfigs.modelIdResolutions`, and a `modelConfigs.customOverrides` entry of the scope `core`, so every model request, the CLI's own included, names the model as written | `modelConfigs.customOverrides`, which gives the requests of the model the `thinkingLevel` `LOW`, `MEDIUM`, or `HIGH`: `low` to `high` |
| `goose` | `GOOSE_PROVIDER=anthropic` with `ANTHROPIC_HOST`, or `GOOSE_PROVIDER=openai` with `OPENAI_HOST` and `OPENAI_BASE_PATH` `responses` or `chat/completions`, which keeps the protocol whatever the model ID. The secret is `ANTHROPIC_API_KEY` and `OPENAI_API_KEY`. The openai provider also reads `GET /models` of the relay when it starts | Every `GOOSE_`, `OPENAI_`, and `ANTHROPIC_` variable, since goose reads each key of its config from a variable of the same name, and `CLAUDE_THINKING_TYPE`, `CLAUDE_THINKING_ENABLED`, and `GEMINI3_THINKING_LEVEL`, which goose reads as the thinking effort of the model. A new, empty `GOOSE_PATH_ROOT` for each attempt, so no login and no user config loads, and `GOOSE_DISABLE_KEYRING=1`, so no key of the keyring of the system loads | `--model` | None: goose sends an effort only for a model of its own catalog, so a step on a connection with `effort` fails validation with `effort_unsupported` |
| `kilo` | A `dagu` provider in `KILO_CONFIG_CONTENT`, the only one of `enabled_providers`, with the AI SDK package of the protocol, the relay `baseURL`, and the secret as `{env:<variable>}` | Every `KILO_` variable but `KILO_PERMISSION`, `KILO_CONFIG`, `KILO_CONFIG_DIR`, and `KILO_CONFIG_CONTENT` among them; `attach` and `cloud-fork` are an `option_conflict`. `KILO_DISABLE_PROJECT_CONFIG=1`, so no project config loads. A new, empty folder for each attempt as `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, and `XDG_CACHE_HOME`, so no login, no global config, and no session of the user loads. `KILO_TELEMETRY_LEVEL=off`, `KILO_DISABLE_MODELS_FETCH=1`, and `KILO_DISABLE_AUTOUPDATE=1`, so the CLI sends no telemetry and fetches no model catalog and no update. `KILO_NO_DAEMON=1`, so the CLI runs the prompt itself and never hands it to a running daemon of the user, which has its own config and login | `--model dagu/<model>` | `--variant`: `low` to `max`, a variant of the model that the config defines with the effort option of the package: `effort` of `@ai-sdk/anthropic`, `reasoningEffort` of `@ai-sdk/openai` and `@ai-sdk/openai-compatible`, and `thinkingConfig.thinkingLevel` of `@ai-sdk/google`, since kilo ignores a variant that it does not define. `@ai-sdk/google` takes no level above `high`, so on `gemini-generate-content` the CLI accepts `low` to `high` |
| `opencode` | A `dagu` provider in `OPENCODE_CONFIG_CONTENT`, the only one that its `policies` allow, with the provider `package` of the protocol, `@opencode/ai/providers/anthropic` or `@opencode/ai/providers/openai-compatible`, the relay `settings.baseURL`, and the secret as `settings.apiKey` `{env:<variable>}`. `--standalone`, so the CLI runs the prompt itself and never hands it to a background service of the user, which has its own config and login | Every `OPENCODE_` variable, `OPENCODE_AUTH_CONTENT`, `OPENCODE_API_KEY`, `OPENCODE_CONFIG`, and `OPENCODE_CONFIG_DIR` among them; `server` is an `option_conflict`. `OPENCODE_DISABLE_PROJECT_CONFIG=1`, so no project config or project `.opencode` folder loads. New, empty folders of the attempt as `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, and `XDG_CACHE_HOME`, so no login, no global config, and no background service of the user loads. `OPENCODE_DISABLE_CLAUDE_CODE=1`, so no `CLAUDE.md` or skill of Claude Code loads, and a permission that denies every skill, since the CLI loads the skills of `~/.agents/skills` with no switch. No web search, whose providers are outside the connection. `OPENCODE_DISABLE_MODELS_FETCH=1`, so the CLI fetches no model catalog, and `--title dagu`, so no model request names the session | `-m dagu/<model>` | `#<effort>` after the model, with the model listing that effort in `capabilities.reasoning.effort`, since opencode applies only an effort that the model lists |
| `pi` | A `dagu` provider in a generated `models.json`, with the relay `baseUrl`, the `api` of the protocol, and the secret as `$<variable>`, and a `settings.json` that turns off the retries of the CLI. Both are in a new `PI_CODING_AGENT_DIR` for each attempt, a private folder where the CLI keeps its state and its sessions | `PI_CODING_AGENT_DIR`, `PI_CODING_AGENT_SESSION_DIR`, and `PI_PACKAGE_DIR`, so no login and no user settings load; `--agent-dir` is an `option_conflict`, and so is `--provider`, which would replace the provider `dagu`. Project-local files, with `--no-approve`, so no project settings, extensions, packages, or project skills load. Instruction files such as `AGENTS.md`, with `--no-context-files`, and the skills of the user, with `--no-skills` | `--provider dagu --model <model>` | `--thinking`: `low` to `max`, with the model marked as one that reasons and that maps `xhigh` and `max`, since pi applies a level only to such a model, and those two only when it maps them |
| `qwen` | `--auth-type openai`, with the relay as `OPENAI_BASE_URL` and the secret as `OPENAI_API_KEY`, or `--auth-type anthropic`, with the relay as `ANTHROPIC_BASE_URL` and the secret as `ANTHROPIC_API_KEY` | Every `QWEN_`, `OPENAI_`, and `ANTHROPIC_` variable. A new, empty `QWEN_HOME` for each attempt, with `--bare`, so no settings file of the system, the user or the project, no stored login, and no `modelProviders` entry that changes the route loads; `--auth-type`, `--openai-api-key` and `--openai-base-url` are an `option_conflict` | `--model` | None: a bare run takes no effort level, so `effort` fails with `effort_unsupported` |

- The effort select offers the levels that both the CLI, on the protocol
  of the connection, and the model accept. A level that the CLI accepts on
  none of its protocols fails validation with `effort_unsupported`, and
  one that it does not accept on the protocol of the connection fails
  admission with it. A level that the model's catalog lacks gets an
  editor warning, since validation reads no catalog. When the catalog
  gives no levels for a model, as an OpenAI catalog does, the select
  offers the CLI's levels on the protocol and warns about none.
- An adapter lists the aliases of its CLI, such as `sonnet` and `opus` for
  `claude`. The editor offers them, and they pass the editor's model
  warning. Dagu passes an alias to the CLI unchanged.
- An adapter controls the CLI's environment, arguments, and config
  directory, and uses each switch that the CLI documents to keep its
  settings from changing the route or the credential. A policy of the
  host that the CLI applies beyond those switches, such as managed
  settings of a CLI version without them, ranks above the adapter, and
  the CLI then uses the route and credential it sets. The operator
  controls the host; Dagu detects only the files of the next item.
- The adapters of `codex`, `copilot`, `droid`, `gemini`, `goose`, `kilo`,
  and `opencode` name the configuration files of the host that the CLI reads
  beside its switches and that can change its route, its tools, or the
  commands that it runs, as the section of the provider in [Spec
  091](091-agent-node.md) lists them. An attempt of such a CLI on a model
  connection, by `agent.run` or `harness.run`, fails before the CLI starts
  while the host has one, and the error names the file. An attempt on the
  CLI's own sign-in makes no such check.
- A harness step that runs in a container, by its own `container` or
  the DAG's (Spec 067), cannot use a model connection yet, as RFC 026
  refuses `mcp_servers` there. Such a step fails validation with
  `option_conflict`.
- The `opencode` adapter covers the CLI only. An `opencode` step that
  uses a model connection runs the CLI, never the managed server.
- The `kilo` adapter names no output limit of the model, so kilo asks for
  up to 32000 output tokens in each request, and a model with a lower
  limit can refuse it. The model ID and the variant reach the CLI as
  written: their braces are JSON escapes, so kilo reads no variable or
  file into them. kilo reads the `.kilo` and `.kilocode` folders of the
  user's home beside its global config, so they still load on
  `harness.run`; on `agent.run` the config folder of the attempt is the
  home of the CLI ([Spec 091](091-agent-node.md#command-of-kilo)). A
  managed config of the host ranks above the adapter, so an attempt of
  kilo on a model connection does not run while the host has one ([Spec
  091](091-agent-node.md#managed-config-of-kilo)).
- Another built-in harness provider, such as `cursor` or `amp`, has no
  adapter. A step that gives it `connection` fails validation with
  `adapter_missing`.

## Model Traffic

- The gateway of Spec 094 adds the key to each request of a step. The step
  holds only the relay secret of its attempt.
- It forwards only the API operations of the step's protocol. No other
  method or path carries the key, so no upstream can echo it back.
- The gateway removes the client headers `x-api-key`, `x-goog-api-key`,
  `authorization`, and `proxy-authorization`, and the query parameter
  `key`, and sets the header of the protocol's `auth`.
- It sends a request only to a bound host, and only for the step's
  connection.
- It refuses a request whose model is not in a non-empty
  `allowed_models`, with `model_not_allowed`. A request's model is the
  one its path names, as in the Gemini API, or else the one its body
  names. The list holds the IDs that
  reach the provider, so a CLI alias such as `sonnet` passes only when
  the ID it resolves to is listed. A CLI that sends some requests with a
  second model, such as a small model for titles, needs that ID too. The
  error names the model. With a list set, the gateway also refuses a
  request that can select a model it cannot check, such as through the
  `models` or `fallbacks` fields of OpenRouter.
- It maps the provider's answer to an unknown model to `model_unknown`,
  and a rejection of the key, as
  [Connection Status](#connection-status) states, to `key_rejected`.
- For a step on a worker, it runs in the coordinator, as Specs
  [091](091-agent-node.md#agentrun-on-a-worker) and
  [094](094-ai-gateway.md#where-the-gateway-runs) state.
- Every worker that serves the gateway reports the connection consumer
  `model` of Spec 094, and the consumer of each CLI
  adapter that it runs. A run with a model connection goes only to a
  worker that reports each consumer the run uses.

## Runs

- The status of a step records its connection, model, effort, and CLI
  version, and its input and output token counts when the CLI or the
  provider reports them. That adds a few fields to each step, and no
  file.
- The token counts of a CLI on a model connection are those that the
  relay reads from the provider's answers ([Spec
  094](094-ai-gateway.md#the-relay)), one call each, under the preset of
  the connection, or `custom`, and the model that the answer names, else
  the model of the step. The counts that the CLI reports of an attempt
  count only when the relay read none. A `harness.run` attempt whose
  relay read none names its CLI as not reported.
- A `harness.run` attempt of `claude` or `codex` on the CLI's own
  sign-in, on the host or in a sandbox, sends the CLI's OpenTelemetry
  log events, as uncompressed OTLP over HTTP in JSON, to a loopback
  receiver of the attempt: claude through its telemetry variables, codex
  through `--config otel.exporter`, in place of a log exporter that the
  environment or codex's config names. The receiver counts each event of
  a model request, `api_request` of claude and `codex.sse_event` of the
  kind `response.completed` with token counts of codex, as one call
  under the CLI's name and the model that the event names, for up to 64
  models of an attempt. Such an attempt whose receiver read none, one of
  another CLI, and one in a container name the CLI as not reported.
- The run page shows them beside the step. A step that failed with
  `key_rejected` shows Rotate for its connection.

## Configuration

| Key | Type | Default | Range |
| --- | --- | --- | --- |
| `ai.models_refresh_hours` | integer | 24 | 0 to 720. 0 reads a catalog only on a create, a change, or a Reload |
| `ai.models_timeout_sec` | integer | 20 | 1 to 300 |
| `ai.require_connections` | boolean | false | |

- A wrong type or a value out of range stops the process at start. The
  error names the key, the expected type or range, and the value.
- An unknown key of the block `ai` is logged as a warning and ignored, so
  a newer configuration file does not stop an older binary.
- `dagu config --values` prints each key of the block with the value that
  applies and its source, `file` or `default`.
- No key of the block holds a secret. Spec 094 adds the keys of the
  gateway under `ai.relay`. See
  [Configuration](094-ai-gateway.md#configuration).

## User Interface

### Connections Page

- Add offers the kind Model API beside the providers of Spec 107. The
  preset fills the protocols, base URLs, and auth forms. The choices are
  Own key, and No key for a local-model preset. An admin also sees Shared
  key, with Share.
- The key field is a password field. Dagu clears it after each request,
  and keeps its value in no state, URL, storage, or error text.
- A row shows when the key was set, or the shared key's name, never the
  key. It also shows the status, the
  catalog's count, date, and last error, the DAGs that name the
  connection, and Works with: `chat.completion` and each CLI whose
  adapter accepts one of the connection's protocols.
- Rotate key, Reload, Test, and Remove are actions of a row. Test reads
  the models, so a connection with no models URL has neither Reload nor
  Test. Remove shows where the connection is used, as Spec 107 states.

### Step Forms

The Model section of `chat.completion`, `agent.run`, and `harness.run`:

```text
Agent CLI   [codex           v]   agent.run and harness.run only
Connection  [openai-team     v]   connections the step can use
Model       [<display name>  v]   free text and ${...} accepted
Effort      [high            v]   levels both the CLI and the model accept
```

- The Connection select reads `GET /model-choices`. A connection that the
  step cannot use is listed disabled, with the reason. Its first item
  names what the step takes with no `connection`, by
  [Keys](#keys): "Namespace default (`<name>`)" or "The CLI's own
  sign-in". On an `agent.run` step, it names the inherited
  `llm.connection` when the step can use it, and the step needs a
  selection otherwise.
- The Model field suggests the catalog's models by display name, and the
  adapter's aliases. A pick writes the model ID.
- A pick of a connection on a `chat.completion` step on the old keys
  removes `provider`, `base_url`, and `api_key_name`, and keeps `model`
  and `thinking`. The form never removes a model by itself.
- The editor shows each error of [Errors](#errors) that validation or
  admission finds. It also warns, and blocks neither a save nor a run, on
  a literal model that the catalog lacks, with the closest catalog ID; on
  an effort level that the model lacks; on a model that `allowed_models`
  lacks; and on a connection that is `needs_reconnect`. A reference, an
  adapter's alias, and a catalog with `truncated` true get no model
  warning.

## REST API

This spec adds to the routes of Spec 107:

| Method and path | Purpose |
| --- | --- |
| `GET /connection-providers` | Also lists the provider `model`, its presets, and their protocols |
| `POST /connections`, `PATCH /connections/{name}` | Create or change a model connection. A `key` field sets or rotates the key. A blank `key` keeps it. A request that names a `model` app is refused |
| `POST /oauth-apps`, `PATCH /oauth-apps/{id}` | Create or change a shared key, with the provider `model`. `PATCH` rotates its key while connections use it |
| `POST /oauth-apps/{id}/shares` | Share a shared key with namespaces, or with all namespaces |
| `GET /connections/{name}/models` | The catalog. It waits for no provider call, yet a catalog older than `ai.models_refresh_hours` starts a read in the background, as [When Dagu Reads](#when-dagu-reads) states |
| `POST /connections/{name}/models/reload` | Read the models now, and answer with the catalog |
| `GET /model-choices?namespace=<name>&dag=<name>&consumer=<name>` | The connections that a step of the DAG can use, with models, display names, effort levels, aliases, and the reason a connection is disabled. The models come from the stored catalogs: it starts no read. `consumer` is `chat.completion` or a CLI with an adapter, as in [Choosing the Protocol](#choosing-the-protocol), and another value gives the status 400. It resolves and authorizes the DAG in `namespace`, as Spec 102 states |

- No response holds a key or a value derived from it. A response holds
  `keySet` and `keyUpdatedAt`.
- A request body has a closed schema. An unknown field gives the status
  400. A body over 1 MiB gives the status 413.
- A failed read is not an error of the reload route. The catalog in the
  answer holds the error.
- `GET /model-choices` gives no key data and no base URL.

## Permissions

| Action | Role |
| --- | --- |
| Create, change, rotate, share, or delete a shared key | `admin` |
| Create, change, rotate, or remove a model connection, or set its `allowed_models` | `manager` or above in its namespace |
| Reload or test a model connection | `developer` or above in its namespace |
| Read the model choices of a DAG | Whoever may edit the DAG and read the connections of its namespace |

## Audit

The audit log records the changes of Spec 107 for model connections and
shared keys, and also:

- the old and the new origin at a change of a base URL or of
  `models_url`, since the key goes there from then on
- each Reload, and whether its read was good

No entry holds a key or a value derived from it.

## Errors

`dagu validate` rejects:

- a `connection` that is not a literal
- `connection` with `provider`, `base_url`, or `api_key_name` on a
  `chat.completion` step or model entry
- `connection` beside a model list on a `chat.completion` step, its own
  or one that it takes from the DAG's `llm`
- `connection` with no model, when `llm` gives none for that connection
- `connection` on a built-in CLI with no adapter: `adapter_missing`. A
  custom harness keeps `connection` as a flag in an attempt without
  `args`, and only [Policy](#policy) applies to it; in one with `args`
  it fails, as Spec 067 [Arguments](067-harness.md#arguments) states
- `connection` on a `harness.run` step or `fallback` entry whose
  `provider` is a reference
- an effort level that the CLI accepts on none of its protocols:
  `effort_unsupported`
- `option_conflict`: a step that uses a model connection has a CLI option
  that changes the CLI's provider, base URL, credential, or server, or
  runs in a container
- `connection_required`: an `agent.run` step of a CLI with an adapter
  that has no `connection` and takes none from `llm`, also with
  `ai.require_connections` off, and with it on, an `agent.run` step of a
  provider with no adapter, as Spec 091 states

Admission, at the start of a run and in the editor, fails with:

- a connection that the run's namespace lacks, as Spec 107 states
- `protocol_mismatch`: the connection serves none of the consumer's
  protocols
- `connection_required`: the policy needs a connection and the step has
  none
- `effort_unsupported`: the CLI does not accept the effort level of a
  step on the protocol that it uses on the connection, as [CLIs](#clis)
  states for `deepseek` and `kilo`
- a `secrets` entry that names a model connection

A step fails at run time with:

- `model_not_allowed`: a request's model is not in `allowed_models`
- `model_unknown`: the provider does not know the model
- `key_rejected`: the provider rejected the stored key

```text
codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses
connection "anthropic-main": the provider rejected the key; a manager can rotate it on the Connections page
model "claude-sonet-4-6" is not a model of connection "anthropic-main"; did you mean "claude-sonnet-4-6"? (models read at 2026-11-05T09:14:02Z)
```

## Examples

### A Model Connection

A create request. The key is only in the request.

```json
{
  "name": "anthropic-main",
  "provider": "model",
  "preset": "anthropic",
  "grant": "api_key",
  "key": "<the API key>"
}
```

A read of it:

```json
{
  "name": "anthropic-main",
  "provider": "model",
  "preset": "anthropic",
  "protocols": {
    "anthropic-messages": { "origin": "https://api.anthropic.com", "auth": "x-api-key" }
  },
  "grant": "api_key",
  "keySet": true,
  "keyUpdatedAt": "2026-11-04T10:00:00Z",
  "status": "connected",
  "models": { "count": 14, "truncated": false, "refreshedAt": "2026-11-04T10:00:05Z" }
}
```

### Steps

The namespace's base config sets the default model:

```yaml
llm:
  connection: anthropic-main
  model: claude-sonnet-4-6
```

A chat step and a Claude Code step use it. A Codex step names its own
connection:

```yaml
steps:
  - id: summarize
    action: chat.completion
    with:
      prompt: Summarize the release notes.

  - id: fix
    action: agent.run
    with:
      provider: claude
      effort: high
      prompt: Fix the failing test.

  - id: review
    action: harness.run
    with:
      provider: codex
      connection: openai-team
      model: ${REVIEW_MODEL}
      prompt: Review the change.
```

A chat step falls back to a second connection:

```yaml
steps:
  - action: chat.completion
    with:
      model:
        - connection: anthropic-main
          name: claude-sonnet-4-6
        - connection: openrouter
          name: anthropic/claude-sonnet-4.6
      prompt: Classify the ticket.
```

## Conformance

`conformance/spec093_model_connections` runs the real binary. It asserts
that an `http.request` step and a `secrets` entry that name a model
connection fail admission before the first step, with an error that
names the connection and holds no key. It also asserts that `dagu
validate` takes a `chat.completion` step that names a model connection
and rejects one that also sets `provider`, that such a step fails
admission with `protocol_mismatch` on a connection that serves none of
its protocols, and that in a local run it sends its model request
through the gateway with the connection's key, and never with another
model entry, a provider beside the connection, or a key of the
environment. For a `harness.run` step with its own connection, one that
it takes from `llm`, and one whose provider is a
reference: `dagu validate` takes them and rejects a CLI with no adapter,
`codex` fails admission on an `anthropic-messages` connection, and in a
local run the fake CLI sends its requests through the relay, so the
provider gets the connection's key and never a provider key of the
environment (`conformance/spec094_ai_gateway`). With
`ai.require_connections`, `dagu validate` rejects a `chat.completion`
step on the old keys and a `harness.run` step on the CLI's own sign-in, and a run of them fails admission with
`connection_required` before the first step. A value of the block `ai` out
of range stops Dagu at start, an unknown key is a warning, and `dagu config
--values` prints each key with its value and source. Each change that implements a part of this spec adds its
tests here and updates [Status](#status).
