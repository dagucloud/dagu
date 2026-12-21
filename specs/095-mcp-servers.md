# Spec 095: MCP Servers

## Status

Partly implemented. The `experimental_connections` switch of Spec 107,
on by default, turns it off with connections.

Implemented so far:

- The grant `static` of an `mcp` connection
  ([Static Credentials](#static-credentials)): `resource`, `token`, and
  `headers`, no `app`, and `allow_token_export` always off, with the rules
  on the URL, the header names, and the values. A URL with an IPv6 zone,
  or with a malformed percent escape in its query, is refused. The values and the full
  `resource` are kept encrypted together in the connection's token
  state; the record keeps the URL's origin.
- `POST /connections` with `grant: static`, and `PATCH
  /connections/{name}` with `resource`, `token`, and `headers`: a
  rotation replaces the whole set, a token of spaces alone is blank and
  keeps the stored values, and a new `resource` on a connection that
  holds values needs the values in the same request. The [Errors](#errors) of the routes, with status 400.
  Responses and Spec 107 audit entries show `host`, `tokenSet`, and the
  header names, never a value or the URL past its host.
- The probe of [Connection Status](#connection-status): a create, a
  rotation, and `POST /connections/{name}/test` list the server's tools
  with the stored values, and the status follows the table there. A
  Test answers one result, for the service `""`, with the fixed text of
  the failure. Nothing the server returns is kept, shown, or logged.
- The tool catalog of a static connection, read by
  `GET /connections/{name}/tools` and by the editor's stored catalogs,
  under the rules of a checked listing in Spec 107
  [Tool Catalog](107-connections.md#tool-catalog) and the removal of
  [Credentials](#credentials) for tool listings, with the outcomes
  `connection_changed`, `catalog_unsafe`, `catalog_too_large`, and
  `upstream_unavailable`. A listing of a connection that is not
  `connected` sends no request and fails with `reconnect_required`, and
  a 401 changes the status as [Connection Status](#connection-status)
  states. A stored catalog of the credential's generation serves readers
  whatever the status, as for an OAuth connection.
- Try it of a static connection (`POST /connections/{name}/tools/{tool}/call`
  and `POST /connections/{name}/calls/{id}/confirmation`), with the
  confirmation flow and the limits of Spec 107
  [REST API](107-connections.md#rest-api), under
  [Credentials](#credentials): its requests go only to `resource`
  itself, and the values are removed from the result, the tool's errors,
  and each form's message and schema. A content item other than text
  becomes a line that names its type, and a result with a value in a
  number, or with keys that removal would merge, fails with a fixed
  error. When a stored value could be written as a number, so does any
  number in `structuredContent`. A form over 64 KiB as the server sent
  it, with each later form of the call, or a form whose schema cannot be
  cleaned, is cancelled without being shown; the latter fails the call
  with `confirmation_required`. A 429 shows a fixed text. A call of a connection that is not
  `connected` sends nothing and fails with `reconnect_required`, and a
  401 changes the status as [Connection Status](#connection-status)
  states. A connection whose create stopped before its credential was
  written shows as `broken`.
- Admission: every consumer of Spec 107 but `mcp_servers` refuses a
  static connection, and so do the token broker and the coordinator's
  token answers to workers. A run on a worker fails admission with a
  loopback `resource`.
- `mcp_servers` on `chat.completion` in a local run, steps 2 and 3 of the
  order below: `dagu validate` checks each entry as [One Key](#one-key)
  states, admission checks each connection, and the step makes the checks
  of [Tools](#tools) and [Tool Names](#tool-names) when it starts,
  reading the gateway's own catalog of an OAuth connection. The model then
  calls the offered tools through the gateway in the step's process, under
  [Calls](#calls), [Credentials](#credentials), and [Limits](#limits):
  the allow-list, `unattended`, the pinned tools and their recheck, the
  order of the outcomes before a call, the budget, the hold of a 429, and
  one retry of an OAuth call after a 401. The gateway opens a session with
  the server for each call, and closes it when the call ends. Each call
  within the budget has its line in the step log and in the process log,
  and the end of the attempt one line of each for the calls past it. A run
  in which the gateway is not available fails the step with
  `gateway_unavailable`, and a child DAG that runs in the process of its
  parent on a worker with `connection_forbidden`. The coordinator
  answers a connection that a DAG names only in `mcp_servers` to a
  check-only request alone, as Spec 107
  [Workers](107-connections.md#workers) states.
- The node status of such a step records each connection of its
  `mcp_servers`, with its account and the outcome of its last call, and
  the counts of calls and of refused calls of the final attempt, which
  the REST API returns, as [Records](#records) states. A step that fails
  when it starts on a connection in `needs_reconnect`, or on an `invalid`
  app, counts as failed on that connection for the failure cause of its
  run, as Spec 107 [Run Records](107-connections.md#run-records) states.
- `mcp_servers` on `agent.run` of every provider with an MCP gateway
  ([Spec 091](091-agent-node.md#status)) in a local run: the step makes
  the checks of `chat.completion` when each attempt starts, and the CLI
  reaches the gateway of the attempt through the
  [Loopback Listener](#loopback-listener), under the same policy, with
  the limits of a request of [Limits](#limits) and `tool_not_offered`.
  The check at start of the section of the provider in Spec 091 applies,
  and the node status has the same record.
- The [Step Forms](#step-forms) of `chat.completion`, `agent.run`, and
  `harness.run`. The MCP servers of a `chat.completion` step, and of an
  `agent.run` step whose provider has an MCP gateway, list the namespace's
  `mcp` connections, and each entry shows the tools of its catalog with
  check boxes and a toggle "Run without a person". Another `agent.run`
  step says that its CLI cannot use MCP servers, a `harness.run` step
  says that it cannot use them in this version, and neither offers a
  pick.
- `mcp_servers` on `harness.run` of `claude` in a local run, as Spec 067
  [MCP servers](067-harness.md#mcp-servers) states: each attempt, a
  `fallback` attempt included, makes the checks of `chat.completion` when
  it starts and reaches its own gateway through the
  [Loopback Listener](#loopback-listener), and the hold of a 429 lasts
  across the step's `fallback` attempts. An attempt that exits with 0
  before the gateway accepted a request with its secret fails the step
  with `gateway_unavailable`. The node status has the same record, of the
  final attempt.
- `mcp_servers` on `chat.completion` on a worker, as [On a
  Worker](#on-a-worker) states: the worker applies the policy of the
  step, and the coordinator lists the tools in pages of at most 4 MiB
  and sends each call, under its checks of the caller, the lease, the
  attempt, and the steps of the name. A listing offers the tools that
  every step of the name offers, unattended where every one lets them
  run so. A request waits up to 10 seconds for the worker's report that
  a step of the name runs, since that report follows the start. A call
  is checked again when its turn comes and every 10 seconds while it
  runs. Before each call the worker asks the coordinator whether the
  connection and its generation still hold. The coordinator dials only
  the addresses of a server's name that are not loopback or unspecified
  addresses, and refuses one that has no other with
  `connection_forbidden`. A worker reports the consumer `mcp_servers`,
  and a coordinator that serves the gateway states it with each task.
  Under another coordinator, admission asks nothing for a connection
  that the DAG names only in `mcp_servers`, and a step whose
  `mcp_servers` names a connection fails when it starts with
  `gateway_unavailable`. As in a local run, the gateway opens a session
  with the server for each call, and closes it when the call ends. The coordinator keeps the state of an
  attempt, which removes the tokens it sent from later answers, until the
  attempt reports its end or its lease is gone. It writes the
  process-log line of each call that it receives, and the worker writes
  one for each call as in a local run.
- The [Connections Page](#connections-page), but for the DAGs that name
  a connection on its row.
- `mcp_servers` on `agent.run` of every provider with an MCP gateway,
  and on `harness.run` of `claude`, on a worker, as
  [On a Worker](#on-a-worker) states: the worker serves the
  [Loopback Listener](#loopback-listener) of each attempt and applies the
  policy of the step, and the coordinator lists the tools and sends each
  call as for `chat.completion`. The checks at start and at the end of an
  attempt, the masking of the secret, and the records are those of a
  local run. A worker reports the consumer `mcp_servers.<cli>` of each
  CLI whose steps reach the gateway, and a DAG with such a step goes only
  to a worker that reports the consumer of its CLI. Under a
  coordinator that does not serve the gateway, the step fails before its
  CLI starts with `gateway_unavailable`, and a `harness.run` step starts
  no `fallback` attempt.
- The inline entry of [Spec 090](090-agent-tools.md#mcp-servers) on every
  step above, as [Inline Entries](#inline-entries) states, in a local run
  and on a worker.

An `agent.run` step reaches the gateway as the section of its provider
in [Spec 091](091-agent-node.md) states. `mcp_servers` on `harness.run`
of the built-in CLIs other than `claude`, and the DAGs
on a row of the Connections Page, come later. Until then `dagu validate`
refuses `mcp_servers` on an `agent.run` step whose provider has no MCP
gateway ([Spec 091](091-agent-node.md#capabilities)), and on
`harness.run` steps with an attempt of a provider other than `claude` or a
local ACP agent.

The gateway comes in this order, each step working on its own:

1. The tool catalog of a static connection, with
   `GET /connections/{name}/tools`, under the rules of Spec 107
   [Tool Catalog](107-connections.md#tool-catalog) and
   [Credentials](#credentials), and then Try it, as Credentials states.
   Both are implemented.
2. `mcp_servers` on `chat.completion`. `dagu validate` accepts it, and
   rejects a Google preset, naming the entry. A run
   makes the checks of [Tools](#tools) and [Tool Names](#tool-names)
   when the step starts. Implemented.
3. The calls of `chat.completion` in a local run. Implemented.
4. The [Records](#records), `agent.run` of `claude` in a local run, and
   `chat.completion` on a worker. All three are implemented.
5. `harness.run` of `claude` in a local run, and the user interface. The
   step forms, and `harness.run` of `claude` in a local run, are
   implemented.
6. `agent.run` and `harness.run` of `claude` on a worker, and the other
   CLIs. `claude` on a worker and `agent.run` of every provider with an
   MCP gateway are implemented.

`harness.run` and `agent.run` of a local ACP agent in a local run are
implemented; on a worker they fail with `gateway_unavailable`. Permission
attribution is agent-reported and grants only `allow_once` for the server
`dagu_gateway`; an agent that makes no request to the gateway fails with
`gateway_unavailable`, as the CLIs do. A Google preset, and ACP agents on a worker, come after these.

**Open items.** These points are not decided:

- An adapter for `harness.run` of each built-in CLI whose row of
  [CLIs](#clis) has none, such as `opencode` outside ACP.
- Whether `mcp.call` takes a static connection, which needs Spec 098 to
  state the static rules beside its OAuth ones.

This spec extends the provider `mcp` of
[Spec 107: Connections](107-connections.md). Steps use an MCP server
through `mcp_servers` and the [MCP Gateway](#mcp-gateway) of
[RFC 026](../rfcs/026-mcp-tools-for-ai-steps.md).
[Spec 093](093-model-connections.md) gives the same steps their model.

## Scope

This spec defines:

- the grant `static` of an `mcp` connection: a bearer token or headers
- the one key that names an MCP server in a step
- the MCP gateway of a step: where it runs, the tools it offers, its
  calls, its credentials, its limits, its records, and its errors
- which CLIs can use MCP servers, and the error for one that cannot
- the UI that adds an MCP server with a static credential

This spec does not define:

- approvals and confirmation tasks in agent DAGs, and the read-only
  tools of a Google preset. See RFC 026.
- tool catalogs. See Spec 107.
- the connect flow of an `mcp` connection with OAuth. See Spec 107.
- the keys of the inline entry of `mcp_servers`, which names a server in
  the DAG file. See Spec 090.
- the model of a step. See Spec 093.

## Goal

- A workflow author names an MCP server the same way in every AI step and
  for every CLI that supports MCP.
- A manager adds a server that takes a static token once. No DAG holds
  the token. Dagu stores it encrypted, and the gateway of the step adds it
  to each request that it sends. A step on the host that stores it can
  read it, as [Static Credentials](#static-credentials) states.
- The gateway offers and calls only the tools that the step allows.

## Overview

This section is informative. The sections after it state the rules.

A manager adds an MCP server with its token or headers once, as a
connection. A step names the connection in `mcp_servers`. Dagu gives the
agent the MCP gateway of its step, not the server. The gateway adds the
credential to each request that it sends, and offers only the tools that
the step allows.

```mermaid
sequenceDiagram
  participant A as Agent of the step
  participant G as MCP gateway of the step
  participant S as MCP server
  A->>G: tools/list, gateway token
  Note over G,S: On a worker the coordinator sends these. See On a Worker
  G->>S: tools/list, stored token or headers
  S-->>G: every tool
  G-->>A: only the tools that the step lists
  A->>G: tools/call
  alt listed, and in unattended or approved in an agent DAG
    G->>S: tools/call, stored token or headers
    S-->>G: result
    G-->>A: result, stored values removed
  else any other call
    G-->>A: refused
  end
```

## Static Credentials

Spec 107 gives the provider `mcp` the grant `authorization_code`. This
spec adds the grant `static`, for a server that takes a fixed token or
fixed headers.

| Field | Values and rules |
| --- | --- |
| `resource` | The server's URL, as in Spec 107. `https` only. A query is valid. No user information, no fragment, and no IPv6 zone, since a zone names an interface of one machine |
| `token` | Optional. Sent as `authorization: Bearer <token>` |
| `headers` | Optional. A map from a header name to a write-only value. At most 16 entries |

- A static connection has no `app`. Spec 107 lists the grant `static`.
- Only `mcp_servers` uses a static connection, at its `resource`. Any
  other consumer, such as `mcp.call` of [Spec 098](098-mcp-call.md) or
  `http.request`, fails admission.
- A connection has `token`, `headers`, or neither. It does not have both
  `token` and a header `authorization`.
- A header name matches `^[A-Za-z][A-Za-z0-9-]{0,63}$`, and Dagu keeps it
  in lower case. Two names that differ by case are an error. A name is not
  `host`, `content-length`, `content-type`, `accept`, `accept-encoding`,
  `content-encoding`, `mcp-session-id`, `mcp-protocol-version`, or a
  hop-by-hop header.
- A value is not empty, has no control character, and has at most 8192
  bytes.
- The values are write-only. Pages show whether a token is set, and each
  header name. They show no prefix or fingerprint, since a short value
  could be guessed from one.
- The values are stored as Spec 107 token state: encrypted, and never in
  the secret store. `allow_token_export` is always off.
- A rotation replaces the whole set, since no route returns a value. A
  header that the new set lacks is deleted.
- The bound host is the host of `resource`. The gateway sends the values
  only there. The gateway, Test, Try it, and catalog reads send them only to
  `resource` itself, and follow no redirect.
- A step that runs as the Dagu user on the host that stores the values
  can read them, as Spec 093 [Policy](093-model-connections.md#policy)
  states for keys. Creating a connection on a server that runs DAGs
  locally says so.
- `resource` is a credential past its host, since its path or query can
  hold a secret. Dagu stores it encrypted, as the values. Responses,
  errors, audit entries, and the check-only reply of a worker's admission
  show only the host. A worker never gets the rest.
- Dagu removes the values, and `resource` past its host or any part of it
  that can hold a secret, from everything the server returns before Dagu
  stores it, shows it, or passes it on: tool listings, tool results,
  errors, and confirmation requests.
- On a connection with stored values, any change of `resource` needs the
  credential again in the same request, so no one can send a stored value
  to a URL of their choosing. The values and `resource` change together:
  each request uses the `resource` saved with the values it sends.
- Wherever a step runs, a server that trusts its network instead of a
  credential is reachable from the agent only through the gateway. The
  deployment arranges this. [On a Worker](#on-a-worker) states the
  worker case.
- A loopback `resource` names the Dagu host. A run on a worker fails
  admission with such a connection, since the worker cannot reach it.

### Connection Status

| From | To | When |
| --- | --- | --- |
| none | `connected` | The connection is created, and its first `tools/list` succeeds |
| none | `pending` | The connection is created, and its first `tools/list` fails. `status_reason` holds the error |
| `pending` | `connected` | A rotation, or a Test, lists the tools |
| `pending` | `pending` | A rotation's or a Test's `tools/list` fails. `status_reason` holds the error |
| `connected` | `needs_reconnect` | The server answers 401 to a request that carried the stored values |
| `connected`, `needs_reconnect` | `pending` | A rotation's `tools/list` fails. `status_reason` holds the error |
| `needs_reconnect` | `connected` | A rotation lists the tools |

- A create, a rotation, and a Test list the tools by one probe: the
  requests `initialize`, `notifications/initialized`, and `tools/list`,
  each to `resource` alone, directly and not through a proxy. The probe
  advertises no client capability, answers no server request, and sends
  no request after a 401.
- A create or a rotation stores the new values with the status `pending`
  until its probe ends, and then sets the status of the table. A step
  that uses the connection meanwhile fails as with any status other than
  `connected`.
- `status_reason` and a Test's answer hold a fixed text of the failure,
  such as the HTTP status, never text that the server returned.
- A Test that fails otherwise than with a 401 leaves a `connected`
  connection `connected`.
- A Test of a `needs_reconnect` connection sends nothing and fails. Only
  a rotation clears that status.
- A probe's result changes the status only while its values are still
  the stored ones. A probe that overlaps a rotation may still send the
  replaced values, but only to the `resource` stored with them.
- A connect that follows `needs_reconnect`, through the `pending` of a
  rotation, records the event `connection.restored` of Spec 107, once.
  Every change of the status is audited, in the order it was written.
- A 401 causes no refresh and no retry. It changes the status only when
  the rejected values, with their `resource`, are still the stored ones.
- The change to `needs_reconnect` records the event
  `connection.needs_attention` of Spec 107, once. The UI calls this
  status "Credential rejected". The event points to Rotate credentials on
  the Connections page, not to a reconnect.
- A step that uses a connection that is not `connected` fails with
  `reconnect_required`, as Spec 107 states.

## Steps

### One Key

`mcp_servers` of RFC 026 is the one key that names an MCP server, in
`chat.completion`, `agent.run`, `harness.run`, and agent DAGs. A static
connection is named as an OAuth one is:

```yaml
mcp_servers:
  - docs
  - connection: tracker
    tools: [search_issues, get_issue, add_comment]
    unattended: [add_comment]
```

Here `docs` and `tracker` are `mcp` connections of the step's namespace.

- An entry is a connection name, or an object with `connection` and the
  optional `tools` and `unattended`, each a list of tool names. The
  string `<connection>/<service>`, and an object with `server`, name a
  Google preset. Each name is a literal: a name from a parameter, a
  variable, or another reference fails validation.
- `dagu validate` checks each entry without reading a connection or a
  catalog: an unknown key, a value of the wrong type, a name that is not a
  literal, a connection name that breaks the rules of Spec 107
  [Names](107-connections.md#names), and two entries that name one
  connection. The checks that need a connection record run at
  admission, as Spec 107
  [Admission Checks](107-connections.md#admission-checks) states: the
  connection exists in the run's namespace and is an `mcp` connection. The
  checks that need the connection's status or a catalog run when the step
  starts, as [MCP Gateway](#mcp-gateway) states.
- The [MCP gateway](#mcp-gateway) offers the agent only the tools in
  `tools`, or every listed tool when `tools` is left out. It refuses a call of another
  tool. Its tool list never names a tool that `tools` leaves out.
- A server of a static connection is not a preset, so RFC 026 counts each
  of its tools as a write tool. Only an agent DAG waits for a person before
  a write tool. `chat.completion` and `harness.run` refuse a write tool
  that `unattended` does not name, as RFC 026 states. When `agent.run`
  supports `mcp_servers`, it applies the same rule as `harness.run`. The
  editor warns about such a tool.
- An entry with `url` in place of `connection` is the inline entry of
  [Spec 090](090-agent-tools.md#mcp-servers). The DAG file names the
  server, so the step needs no connection. The gateway sends its header
  values only to its `url`, and Dagu does not give them to the agent.

### CLIs

| CLI | MCP servers |
| --- | --- |
| `claude` | A temporary `--mcp-config` file, as RFC 026 states |
| `cline` | For `agent.run`, the server `dagu_gateway` of the MCP settings of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-cline)). For `harness.run`, no adapter yet. See [Status](#status) |
| `codex` | For `agent.run`, the server `dagu_gateway` of the config profile of the attempt, with `bearer_token_env_var` ([Spec 091](091-agent-node.md#tool-bridge-of-codex)). For `harness.run`, no adapter yet. See [Status](#status) |
| `copilot` | For `agent.run`, the server `dagu_gateway` of the MCP config file of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-copilot)). For `harness.run`, no adapter yet. See [Status](#status) |
| `deepseek` | For `agent.run`, the server `dagu_gateway` of the patch layer of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-deepseek)). `harness.run` refuses `mcp_servers`, as [Spec 091](091-agent-node.md#the-provider-deepseek) states |
| `droid` | For `agent.run`, the server `dagu_gateway` of the `mcp.json` of the home of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-droid)). For `harness.run`, no adapter yet. See [Status](#status) |
| `gemini` | For `agent.run`, the server `dagu-gateway` of the setting `mcpServers` of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-gemini)). For `harness.run`, no adapter yet. See [Status](#status) |
| `goose` | In `agent.run`, the extension `dagu_gateway` of the recipe of the attempt, with the secret in its header ([Spec 091](091-agent-node.md#tool-bridge-of-goose)). `harness.run` refuses `mcp_servers`: the flag of goose that adds an HTTP server takes no header |
| `kilo` | For `agent.run`, the server `dagu-gateway` of the config file of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-kilo)). For `harness.run`, no adapter yet. See [Status](#status) |
| A local ACP agent, such as `opencode acp` | In `harness.run` and `agent.run`, an HTTP MCP entry `dagu_gateway` in `session/new` and `session/load`, if the agent advertises `mcpCapabilities.http`, as [Spec 067](067-harness.md#mcp-servers-for-a-local-acp-agent) states. Dagu accepts a permission request for a gateway tool only when `toolCall._meta.claudeCode.mcpServer` names the server `dagu_gateway` with the source `dynamic` of a session server, as `claude-agent-acp` sends it |
| A remote ACP agent | None. It cannot reach the gateway, and RFC 026 refuses it |
| `opencode`, outside ACP | For `agent.run`, the server `dagu-gateway` of the config of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-opencode)). For `harness.run`, no adapter yet. See [Status](#status) |
| `pi` | For `agent.run`, the server `dagu_gateway` of the `mcp.json` of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-pi)). For `harness.run`, no adapter yet. See [Status](#status) |
| `qwen` | For `agent.run`, the server `dagu_gateway` of the `--mcp-config` file of the attempt ([Spec 091](091-agent-node.md#tool-bridge-of-qwen)). For `harness.run`, no adapter yet. See [Status](#status) |
| Another provider | None until it gains an adapter, as RFC 026 states |

`dagu validate` rejects `mcp_servers` on a step whose CLI has no MCP
adapter:

```text
field 'steps.triage.with.provider': harness provider "amp" cannot use mcp_servers: Dagu has no MCP adapter for amp; remove mcp_servers, or use claude
```

## MCP Gateway

Each attempt of a step with `mcp_servers` has its own MCP gateway. The
gateway holds the credential of each server, offers the agent only the
tools that the step allows, and calls the server for the agent. Dagu gives
the agent the address and the secret of the gateway, not a credential of
a server.

An attempt is one run of the step's model loop or CLI: an attempt of
[Spec 091](091-agent-node.md#terms) for `agent.run`, each provider that
`harness.run` tries, and each execution of a `chat.completion` step,
with its model fallbacks.

This section covers the entries that name an `mcp` connection, and
[Inline Entries](#inline-entries) the inline entry of Spec 090. A Google
preset comes later, as [Status](#status) states. [Errors](#errors) gives
each error of the gateway once, with its phase and the form of its result.

### Where It Runs

| Run | Policy of the step | Credential, and requests to the server |
| --- | --- | --- |
| A local run | The process of the run | The process of the run |
| A step on a worker | The worker process | The coordinator. See [On a Worker](#on-a-worker) |
| An inline entry, in a local run or on a worker | The process of the step | The process of the step. See [Inline Entries](#inline-entries) |

The policy is the allow-list, `unattended`, the pinned tools, the budget,
and the limits of this section. A `chat.completion` step calls the
gateway in its process. A CLI reaches it through the
[Loopback Listener](#loopback-listener).

### Tools

- When an attempt starts, the gateway reads the tool catalog of each
  connection, as Spec 107 [Tool Catalog](107-connections.md#tool-catalog)
  states: the catalog that a static connection's readers share, or the
  gateway's own catalog of an OAuth connection. A listing that fails then
  fails the step with its outcome.
- The gateway pins each tool that it offers for the whole attempt: the
  name, and the hash of the description, the input schema, and the
  annotations.
- The gateway offers the tools in `tools` that the catalog has, every tool
  of the catalog when `tools` is left out, and none when `tools` is
  empty.
- A name in `tools` or `unattended` that the catalog lacks, or a name in
  `unattended` that the gateway does not offer, fails the step when it
  starts, naming the tool.
- Each tool of an `mcp` connection is a write tool. Outside an agent DAG,
  a call of a tool that `unattended` does not name gets
  `approval_required`, in the order of [Credentials](#credentials), and
  counts as refused.
- Before a call, the gateway reads the catalog again, at most once a
  minute. Once a newer catalog lacks a pinned tool, or lists it with
  another hash, `tool_changed` holds for that tool for the rest of the
  attempt, also when a later catalog lists it as pinned again. A call
  gets it unless an outcome before it in the order of
  [Credentials](#credentials) holds. A
  tool that the server adds is not offered before the next attempt.
- A refresh that fails, whatever its outcome, keeps the catalog. While
  the catalog is older than 10 minutes, each call to that server gets
  `catalog_unavailable`. A new listing may start 30 seconds after the
  failed one, at the next read that the once-a-minute rule allows. So a
  change of a tool on the server blocks its calls at most 13 minutes
  later: 10 minutes of catalog age, 1 minute between reads, and 2 minutes
  of a listing.

### Tool Names

- The gateway names a tool `<connection>__<tool>`, and replaces each
  character outside `[A-Za-z0-9_-]` with `_`. A connection name has no
  `_` ([Spec 107](107-connections.md#names)), so the first `__` ends it.
- The gateway does not cut a name. The step fails when it starts, naming
  both sources, when two tools get one name, or a tool gets the name of a
  DAG tool, a tool step, or a skill tool of the step.
- The step also fails when it starts when a name, as the CLI writes it,
  is longer than the CLI takes, as the section of the CLI in
  [Spec 091](091-agent-node.md) states. On `chat.completion` the limit is
  64 characters.

### Calls

- The gateway opens a session with the server for each call, and closes
  it when the call ends. This holds in a local run and on a worker.
- The agent sees only tools. The gateway answers `initialize`, `ping`,
  and `tools/list` itself, from the pinned tools, and says that the list
  does not change. It passes `tools/call` on to the server. It refuses
  any other request, such as one for resources, prompts, completion, or
  logging.
- An agent that closes its request cancels the call.
- The listener drops from each call an input that the CLI adds to each
  tool for its own use, as the section of the provider in Spec 091
  states, so the server gets only the inputs of its tool.
- A `chat.completion` step that calls a name outside its catalog gets the
  result `tool "<name>" not found` of
  [Spec 090](090-agent-tools.md#the-effective-catalog), and the gateway
  gets no call. A CLI that calls a name that the gateway does not offer
  gets `tool_not_offered`.
- The gateway declines a confirmation request of the server at once, and
  the call gets `confirmation_required`. It offers the server no sampling
  and no roots, and drops the server's notifications.
- A result holds the text content and the `structuredContent` of the
  server's answer. Each other content item becomes one line that names
  its type. Every other field of the answer, `_meta` included, is
  dropped.
- A result with `isError` true from the server, or an MCP error answer of
  the server to `tools/call`, reaches the agent as a tool error with the
  server's text after removal. Its outcome is `tool_error`, and it counts
  as a call that the server answered, not as refused. An HTTP status or a
  failure of the transport keeps its own outcome, such as
  `auth_rejected`, `rate_limited`, `upstream_unavailable`, or
  `upstream_error`.
- A refused or failed call gets a result with `isError` true, and the step
  goes on. The model or the agent decides what follows.

### Credentials

- Each request of the gateway, a listing or a call, goes only to the
  connection's `resource` itself, over HTTPS with a verified certificate.
  It follows no redirect and uses no proxy of the environment. The other
  readers of an OAuth connection keep the rules of Spec 107
  [Binding](107-connections.md#binding).
- Each OAuth token that the gateway sends stays valid for at least 5 more
  minutes, or for half the provider's token lifetime when that is
  shorter. The gateway takes it from the broker of Spec 107
  [Contract](107-connections.md#contract), as a step that uses a token in
  its process does.
- Before a catalog is saved, and before anything that the server returns
  reaches a worker, a model, a CLI, or a log, the gateway removes from it
  the static values, `resource` past its host, and each OAuth token that
  it holds or mints. A token stays removed until every attempt that used
  the connection while the token was sent has ended. Of `resource`, the whole path past the host and the
  whole query count where they end at a token boundary: the end of the
  text, or a byte other than a letter, a digit, or one of `-._~:`. Each
  segment of the path and each value of the query, as written and
  decoded, counts on its own anywhere when it has at least 8 bytes, so a
  path such as `/mcp` leaves the word `mcp` alone. It removes each value
  as written and as JSON escapes it. This covers tool names, descriptions, input schemas, annotations,
  result text, `structuredContent`, and the content of tool errors.
- Removal never changes what a tool does. A listing fails with
  `catalog_unsafe` when such a value is in a tool name, in a key of a
  schema, or in a schema's `enum`, `const`, `pattern`, `$ref`, `$id`,
  `default`, or `examples`. Only free text, such as `description` and
  `title`, is masked.
- Try it of a static connection keeps the confirmation flow and the limits
  of Spec 107 [REST API](107-connections.md#rest-api). Dagu removes the
  values from a form's message and schema before it shows them, and
  cancels, with a fixed error, a form whose schema it cannot clean by the
  rule above.
- An error of the gateway is a fixed text, and names no endpoint.
- A step with a connection that is not `connected`, or whose app is
  `invalid`, fails with `reconnect_required` before its first model
  request, and before its CLI starts.
- Each tool call has one retry of its own after a rejected credential. On
  a 401, an OAuth call reports the token and retries once, as Spec 107
  [Rejected Tokens](107-connections.md#rejected-tokens) states: the broker
  refreshes only when the rejected token is the stored one and was
  obtained at least a minute earlier. Otherwise the retry sends the
  stored token, which the broker refreshes only when it has less than the
  time above left. A static call neither refreshes nor
  retries, and its 401 changes the status as
  [Connection Status](#connection-status) states. The requests that open
  and close a session with the server have an allowance of their own, and
  never use the retry of a call.
- Before the gateway sends a call, the call gets the first of these that
  holds: `budget_exhausted`, `tool_not_offered`, `approval_required`,
  `connection_changed`, `reconnect_required`, `tool_changed`,
  `rate_limited`, `catalog_unavailable`. So a failed refresh never hides
  an outcome that lasts for the attempt.
  - `connection_changed`: since the attempt started, the connection was
    rotated, reconnected, removed, or replaced by another of its name.
  - `reconnect_required`: the connection is `needs_reconnect`, or its app
    is `invalid`.
  Each holds for that server for the rest of the attempt, and the step
  goes on. This order decides the outcome of every call before it is
  sent: a call gets an outcome that holds only when no outcome before it
  in the order holds too.
- A call whose request the server rejects because the connection needs a
  reconnect gets the tool error `reconnect_required`. A call that the
  server answered keeps its result, also when the connection turned
  `needs_reconnect` while it was in flight, because the call already had
  its effect. Every later call to that server gets its outcome by the
  order above. Returning a tool error for an answered call would tell the agent that
  an action failed which the server already performed.
- A sent call whose credential fails gets `connection_changed` or
  `reconnect_required` when either now holds, else
  `upstream_unavailable` when a refresh failed for a reason that may
  pass, else `auth_rejected`: the server rejected the retried credential,
  and the connection stays `connected`.
- A 403 with `insufficient_scope` gives `insufficient_scope`, naming the
  scope. A network failure, a timeout, or a 5xx gives
  `upstream_unavailable`. Any other HTTP status that has no outcome of its
  own, such as 400 or 404, gives `upstream_error`.

The removal has limits:

- A server can encode a value, such as in base64, so that the removal
  misses it.
- A step that runs as the Dagu user on the host that stores the
  credentials can read them, as Spec 093
  [Policy](093-model-connections.md#policy) states.
- A server that trusts its network is safe only while the deployment lets
  the agent reach it neither directly nor through a proxy, as
  [Static Credentials](#static-credentials) states.

### Limits

| Limit | Value |
| --- | --- |
| Calls of the gateway in one attempt, refused calls included | 100 |
| A request to the gateway | 1 MiB of body, 32 KiB of headers |
| A call, from the agent's request to its result, the wait behind another call and the coordinator's part included | 35 seconds |
| One request to the server: connect, TLS, answer, and stream | 30 seconds |
| An answer of the server to a call, decoded | 8 MiB |
| Calls in flight to one server | 1. Later calls wait, in order |
| The close of a server's session at the end of a call | 5 seconds, best effort |

- `max_tool_calls` of Spec 091 does not limit the gateway, and the
  gateway's budget does not count the calls of the tool bridge.
- Past the budget, each call gets `budget_exhausted`, with no line in the
  step log or the process log. At the end of the attempt, one line of
  each gives the number of such calls.
- A CLI request with headers or a body over a limit gets the HTTP status
  413 with no MCP result, and is not a call. On `chat.completion`,
  arguments over 1 MiB get `request_too_large`, and arguments that are
  not a JSON object get `invalid_arguments`.
- A `chat.completion` step cuts a result at its `tool_result_max_bytes`,
  and a CLI step at `agent_tools.tool_result_max_bytes`, as Spec 090
  [Limits](090-agent-tools.md#limits) states. 0 means no limit within
  8 MiB. Text is cut on a UTF-8 boundary. A `structuredContent` over the
  limit gives `result_too_large`.
- The tools that the gateway offers a `chat.completion` step count
  against its `max_tools`.
- A 429 gives `rate_limited`, with the `Retry-After` of the answer when
  it is a valid number of seconds or HTTP date. Until that time passes,
  `rate_limited` holds for the step's calls to that connection, in this
  attempt and in each later `fallback` attempt of the step, in the order
  of [Credentials](#credentials). An absent or malformed `Retry-After`
  holds nothing. The hold never runs past the step's remaining time. A
  `Retry-After` past that time, or past 15 minutes, stops the server for
  the rest of the step: `rate_limited` holds for it, also after the
  advertised time passes.
- The result of the 429 itself carries the server's `Retry-After` when it
  is valid, also when its time has already passed, and none otherwise. A
  later call that the hold refuses carries the advertised `Retry-After`
  while that time has not passed, and none once it has.

### Loopback Listener

A CLI step reaches the gateway of its attempt through one listener.

- The listener serves the MCP streamable HTTP transport at `/mcp`, on
  `127.0.0.1` and a random free port. Another path gets 404. It takes at
  most 8 connections at a time.
- Dagu makes a new secret for each attempt: 32 random bytes. The listener
  takes `Authorization: Bearer <secret>`, compares in constant time, and
  answers any other value with 401. It refuses a request whose `Host` is
  not a loopback name or address, and a request with an `Origin` header.
- Dagu masks the secret in the output of the step from before the CLI
  starts. The secret stops working when the listener closes, at the end
  of the attempt.
- The CLI reads the secret as the section of its provider in Spec 091
  states, never from a process argument.
- `NO_PROXY` and `no_proxy` of the CLI name `127.0.0.1` and `localhost`.

### On a Worker

- The worker process applies the policy of the step and serves the
  listener. The coordinator holds the credential of each connection, for
  each grant: it lists the tools, calls the server, and removes the
  stored values from the answer before the worker gets it. The worker
  gets no static value, no `resource` past its host, and no token from a
  request of the gateway. A connection that another consumer of the DAG
  also names keeps that consumer's token answers, as Spec 107
  [Workers](107-connections.md#workers) states.
- The coordinator calls the server directly, never through the egress
  proxy. It may reach a private address, since a manager entered
  `resource`. It refuses a request that dials a loopback or unspecified
  address, with `connection_forbidden`.
- The coordinator answers a listing or a call of a worker only when all
  of these hold, and refuses it with `connection_forbidden` otherwise:
  - the worker proves the dispatch of the attempt and holds its fresh
    lease, as Spec 094 [Identity Checks](094-ai-gateway.md#identity-checks)
    1 and 2 state;
  - connections are on;
  - the attempt has not ended, and the step is a step of the DAG of the
    attempt's dispatched snapshot that has started and has not ended, by
    the status that the worker reports. A worker reports a handler as
    running before the handler runs. The status of a foreach item stays
    on the worker, so a step of a foreach body counts as running while
    its foreach step runs;
  - the connection resolves in the run's namespace, and the step names it
    in `mcp_servers`. When several steps of that DAG have the step's name,
    each of them names it, and the step gets only the tools and the
    `unattended` names that all of them allow.
- A call or a check whose connection was removed, or replaced by another
  of its name, since the attempt started gets `connection_changed`, before
  any check of the connection that now has the name.
- A check-only request reads the stored state alone: the connection, its
  credential generation, and its status. It never refreshes a token.
- The coordinator refuses a call of a tool that the step does not offer,
  with `tool_not_offered`, and of a write tool that the step's
  `unattended` does not name, with `approval_required`. While a call
  runs, it checks the lease, the attempt, and the step again every 10
  seconds, and ends the call when a check fails.
- The coordinator keeps the state of an attempt from its first listing
  or call: the tokens it sent, which stay removed from its answers, and
  the order of the calls to each server. It frees the state when the
  attempt reports its end or its lease is gone, so it holds one per
  running attempt that uses the gateway. A failed read of the storage
  ends a call but frees no state.
- A call that the worker sends to the coordinator holds the attempt with
  the proof of its dispatch, the step, the connection, the tool's name on
  the server, and the arguments, at most 1 MiB in all. Its answer holds
  the result after removal, or an error of [Errors](#errors), at most
  8 MiB in all. A catalog comes in pages of at most
  4 MiB, all fields included, and no listing mixes pages of two catalogs
  or of two credential generations. A listing whose account or one tool
  cannot fit in a page gets `result_too_large`. The answer to a listing
  names the account of the connection's credential of that generation,
  with every stored value removed.
- A call whose answer the worker does not get within the 35 seconds of
  [Limits](#limits) gets `upstream_unavailable`. The worker cannot tell
  whether the server got the call, so the call counts as a call and not
  as refused. A failure that the coordinator answers states whether the
  server may have received the call, and counts as in a local run.
- A step reaches a connection on a worker only in the DAG of its own
  dispatched attempt. A step of a child DAG that runs in the process of
  its parent and names a connection in `mcp_servers` fails when it starts
  with `connection_forbidden`, and the error says to dispatch the child
  DAG to a worker of its own, such as with `worker_selector`.
- A worker reports the connection consumer `mcp_servers` with its polls
  and heartbeats when it serves the gateway, and `mcp_servers.<cli>` for
  each CLI adapter it runs. The coordinator dispatches a DAG with
  `mcp_servers` only as Spec 107 [Workers](107-connections.md#workers)
  states.
- A worker uses the gateway only under a coordinator that states that it
  serves it. Under another coordinator, admission makes no check-only
  request for a connection that the DAG names only in `mcp_servers`, and
  each step whose `mcp_servers` names a connection fails when it starts
  with `gateway_unavailable`, saying that the coordinator must be
  upgraded. The run's other steps run.
- These rules hold for an entry that names a connection. A step whose
  entries are all inline needs neither the coordinator nor admission, as
  [Inline Entries](#inline-entries) states.
- The deployment makes a server that trusts its network reachable from
  the coordinator, and not from the worker, directly or through any proxy
  route that the agent can use.

### Inline Entries

The gateway serves an inline entry of
[Spec 090](090-agent-tools.md#mcp-servers) under the rules of this section,
with these differences:

- The process of the step resolves `url` and the header values, and
  lists and calls the server itself, in a local run and on a worker. The
  coordinator takes no part, and admission makes no connection check. A
  step whose entries are all inline runs on a worker under a coordinator
  that does not serve the gateway, and in a child DAG that runs in the
  process of its parent.
- An older binary does not read an inline entry. A DAG with one runs on a
  worker only when the coordinator and the worker both read it.
- `experimental_connections` of the host that runs the step turns inline
  entries off with every other entry: while it is off there, a step with
  `mcp_servers` fails when it starts with `gateway_unavailable`, before it
  dials any server.
- `url` may be `http`. Each request goes only to `url` itself, with no
  redirect and no proxy of the environment, and an `https` one with a
  verified certificate.
- The gateway removes the header values, each secret value of the step
  that `url` or a header value holds, on its own anywhere whatever its
  length, and `url` past its host from what the server returns, as for a
  static connection, so `catalog_unsafe` applies the same way.
- The gateway lists the tools itself when the attempt starts, and again
  as [Tools](#tools) states. No catalog is stored.
- An inline entry has no status, no account, and no credential
  generation, so `reconnect_required` and `connection_changed` never hold
  for it. A 401 fails a listing, and gives a call `auth_rejected`, with no
  retry.
- The deployment of the host that runs the step arranges which servers its
  agent can reach, as in a local run.

### Records

- The step log has one line for each call within the budget
  ([Limits](#limits)): the connection, the tool, the outcome, the time in
  milliseconds, and the bytes of the request and of the result. The bytes are those of the arguments as the agent sent
  them, and of the result as the agent received it. The line never holds
  the arguments or the result. A call of a name that the gateway does not
  offer names no connection.
- The process log has at least one line for each call within the budget,
  with the attribute `action=mcp_gateway_call`: the run, the DAG, the
  step, the worker, the connection, the tool, the outcome, the time, and
  the bytes. It never holds a credential, an argument, or a result. The
  process that decides the outcome writes the line: on a worker, the
  worker for a call that its policy refuses or whose answer it never gets,
  and the coordinator for each request that it receives, refused or not.
  A request that the coordinator received
  but whose answer the worker lost has two, one from each process; a
  request lost before the coordinator has only the worker's line.
- These rules cover the gateway's own lines. A CLI's stdout and raw
  stream hold what the CLI prints, which can include the arguments and
  results of its calls, and a `chat.completion` step's session keeps each
  tool call and result, as for any tool. Both are masked as any output of
  the step is ([Spec 107](107-connections.md#masking)).
- The node status of the step records each connection of `mcp_servers`
  and the counts of the final attempt, as Spec 107
  [Run Records](107-connections.md#run-records) states.
- A `chat.completion` step records each tool of the gateway with the
  source `mcp:<connection>` ([Spec 090](090-agent-tools.md#record)). The
  `tool_calls` of a CLI step stay as Spec 091 states.

## User Interface

### Connections Page

- Add offers MCP server. After the URL, the credential choice is Sign in
  (Spec 107), Token, Headers, or None. A token is one password field.
  Headers are rows of a name and a password field, at most 16.
- The password fields are not controlled. Dagu clears them after each
  request, and keeps no value in a state, a URL, a storage, or an error
  text.
- A create lists the tools at once, and the row shows their count or the
  error.
- A row shows the name, the host of the URL, whether a token is set or
  each header name, the status, the tool count, and the DAGs that name
  the connection.
- Rotate credentials asks for every value again, with the names of the
  current headers.

### Step Forms

- The Tools section lists the namespace's MCP connections. A pick adds an
  `mcp_servers` entry.
- The entry shows the catalog's tools with check boxes. Each write tool
  has a toggle "Run without a person", which writes `unattended`.
- On a step whose CLI has no MCP adapter, the section says why, and offers
  no pick.

## Errors

`dagu validate` rejects:

- `mcp_servers` on a step whose CLI has no MCP adapter
- an entry that breaks a rule of [One Key](#one-key)

The routes refuse, with the status 400:

- `token` with a header `authorization`
- a header name or value that breaks a rule of
  [Static Credentials](#static-credentials)

A step also fails when it starts, before its first model request or its
CLI, with a name in `tools` or `unattended` that the gateway cannot
offer, or with a tool name that two sources give or that is too long for
the CLI, as [Tools](#tools) and [Tool Names](#tool-names) state. The
error names the tool, or both sources.

Each error of the gateway has one phase or more. At the start, the step
fails before its first model request or its CLI. A listing outcome at the
start fails the step, and during a refresh gives later calls
`catalog_unavailable`. A tool error is a result with `isError` true, and
the step goes on.

| Error | Phase | When |
| --- | --- | --- |
| `reconnect_required` | Start, call | At the start: a connection is not `connected`, or its app is `invalid`. In a call: as [Credentials](#credentials) orders it, the connection is `needs_reconnect`, or its app `invalid`, before the call is sent, or the server rejected the call because the connection needs a reconnect. A rejected retry while the connection stays `connected` gets `auth_rejected`, and a call that the server answered keeps its result |
| `gateway_unavailable` | Start, end of the attempt | The listener cannot start, or the coordinator does not serve the gateway ([On a Worker](#on-a-worker)). At the end, the CLI did not reach the gateway, as Spec 091 and Spec 067 state |
| `connection_forbidden` | Start, listing, call | On a worker: a check of the coordinator in [On a Worker](#on-a-worker) fails, the step is in a child DAG that runs in the process of its parent, or a request dials a loopback or unspecified address |
| `connection_changed` | Listing, call | The connection was rotated, reconnected, removed, or replaced during a listing of Spec 107 [Tool Catalog](107-connections.md#tool-catalog) that checks it, or since the attempt started |
| `catalog_unsafe` | Listing | A stored value is in a tool name, a key of a schema, or a part of a schema that removal would change ([Credentials](#credentials)) |
| `catalog_too_large` | Listing | A listing is over a size or count limit of Spec 107 [Tool Catalog](107-connections.md#tool-catalog). A listing that runs out of time gets `upstream_unavailable` |
| `catalog_unavailable` | Call | A refresh failed, whatever its outcome, and the catalog is older than 10 minutes |
| `approval_required` | Call | Outside an agent DAG, the tool is a write tool that `unattended` does not name |
| `tool_not_offered` | Call | A CLI called a name that the gateway does not offer, or the coordinator finds the tool outside what the step offers |
| `tool_changed` | Call | A newer catalog lacked the pinned tool, or listed it with another hash. It holds for the rest of the attempt, in the order of [Credentials](#credentials) |
| `budget_exhausted` | Call | The attempt has made 100 calls |
| `rate_limited` | Call | The server answered 429, its `Retry-After` has not passed, or a long `Retry-After` stopped the server for the step. The error carries the `Retry-After` as [Limits](#limits) states |
| `auth_rejected` | Listing, call | The server rejected the retried credential, and the connection stays `connected`. For an inline entry, the server answered 401 |
| `insufficient_scope` | Call | The server answered 403 with `insufficient_scope`. The error names the scope |
| `upstream_unavailable` | Listing, call | A network failure, a timeout, a 5xx, or a refresh that failed for a reason that may pass. On a worker, also a call whose answer the worker never got from the coordinator |
| `request_too_large` | Call | On `chat.completion`, the arguments are over 1 MiB. On a worker, the request to the coordinator would be over 1 MiB, and the worker does not send it. A CLI's request over a limit of the listener gets the status 413 instead, with no MCP result |
| `invalid_arguments` | Call | On `chat.completion`, the arguments are not a JSON object. The gateway does not send them |
| `upstream_error` | Call | The server answered with an HTTP status that has no outcome of its own, such as 400 or 404, or did not answer as an MCP server, or its answer holds a stored value where removal would change the result ([Credentials](#credentials)) |
| `tool_error` | Call | The server answered the call with an MCP error, which the agent gets after removal ([Calls](#calls)). An HTTP or transport failure keeps its own outcome |
| `result_too_large` | Listing, call | The answer is over 8 MiB, or its `structuredContent` is over the result limit. On a worker, also a listing whose account or one tool does not fit in a page of 4 MiB |
| `confirmation_required` | Call | The server sent a confirmation request, which the gateway declined. The error names the rule and the ways to let the action through that Spec 107 [Confirmation Requests](107-connections.md#confirmation-requests) lists for `mcp.call` |

## Examples

### A Static MCP Connection

A create request. The values are only in the request.

```json
{
  "name": "docs",
  "provider": "mcp",
  "grant": "static",
  "resource": "https://docs.example.com/mcp",
  "headers": { "x-api-key": "<the value>" }
}
```

A read of it:

```json
{
  "name": "docs",
  "provider": "mcp",
  "grant": "static",
  "host": "docs.example.com",
  "headers": [
    { "name": "x-api-key", "updatedAt": "2026-11-04T10:00:00Z" }
  ],
  "status": "connected",
  "tools": 12
}
```

### A Step

The step needs the connection `docs` above in its namespace. The tools of a
static server count as write tools, so a harness step lists the ones it
calls in `unattended`:

```yaml
steps:
  - id: answer
    action: harness.run
    with:
      provider: claude
      prompt: Answer the question from the docs.
      mcp_servers:
        - connection: docs
          tools: [search, read_page]
          unattended: [search, read_page]
```

## Conformance

- `conformance/spec094_ai_gateway/mcp_servers_test.go`: a
  `chat.completion` step of a local run calls a tool of a static
  connection through the gateway, a write tool outside `unattended` gets
  `approval_required` and is never sent, each call has its line in the
  step log, and no file of the run holds the stored value. In
  `TestWorkerChatMCPServers` the step runs on a worker: the coordinator
  lists the tools and sends the call, and no file of the worker, of the
  coordinator, or of the run holds the stored value. In
  `TestWorkerClaudeMCPServers` an `agent.run` step and a `harness.run`
  step of `claude` run on a worker: each CLI calls a tool through the
  listener of its attempt, the coordinator sends the call, and no file of
  the worker, of the coordinator, or of the run holds the stored value.
- `conformance/spec094_ai_gateway/mcp_servers_test.go`,
  `TestChatInlineMCPServers`: a `chat.completion` step of a local run calls
  a tool of an inline entry over plain HTTP, with a bearer header and a
  query from secrets, a write tool outside `unattended` gets
  `approval_required` and is never sent, and the node status records the
  entry by its name with no account. No model request holds the key, the
  path, or the query that the server echoes in a tool description and a
  result, and neither the output of the process nor a file of the run
  holds the key or the query. The key is four bytes long. A server that
  answers the call with 401 gives `auth_rejected` after one call that
  reaches it.
- `conformance/spec091_agent_node/gateway_test.go`: an `agent.run` step
  of `claude` in a local run gets the server `dagu_gateway` with a new
  secret for each attempt and the allow rule of each offered tool, an
  attempt that sends the gateway no request fails with
  `gateway_unavailable`, the calls of the retry follow the policy of
  `chat.completion` and `tool_not_offered`, and no argument, variable, or
  file of the run holds a secret. A `harness.run` step of `claude` gets
  the same flags and policy, and its first attempt, which exits with 0
  without a request to the gateway, fails with `gateway_unavailable` and
  starts no `fallback` attempt.

Each change that implements a part of this spec adds its tests here and
updates [Status](#status).
