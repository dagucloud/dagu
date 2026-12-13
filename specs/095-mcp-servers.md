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
- `GET /connections/{name}/tools` and Try it
  (`POST /connections/{name}/tools/{tool}/call`) refuse a static
  connection before any request, and no tool catalog is kept for it. A
  connection whose create stopped before its credential was written
  shows as `broken`.
- Admission: every consumer of Spec 107 but `mcp_servers` refuses a
  static connection, and so do the token broker and the coordinator's
  token answers to workers. A run on a worker fails admission with a
  loopback `resource`.

The tool catalog of a static connection, its tools listing and Try it,
the removal of the values from what the server returns, `mcp_servers`,
the MCP gateway of RFC 026, the CLI, and the
[User Interface](#user-interface) come later. Until then `dagu validate`
refuses `mcp_servers` on `agent.run`, `harness.run`, and `chat.completion`
steps.

**Open items.** These points are not decided:

- The route by which the MCP gateway of a step on a worker reaches a
  server: through the egress proxy with the proxy credential, as
  [On a Worker](#on-a-worker) states, or through the coordinator.
- An adapter for the `opencode` CLI outside ACP, and one for pi.
- Whether `mcp.call` takes a static connection, which needs Spec 098 to
  state the static rules beside its OAuth ones.

This spec extends the provider `mcp` of
[Spec 107: Connections](107-connections.md). Steps use an MCP server
through `mcp_servers` and the MCP gateway of
[RFC 026](../rfcs/026-mcp-tools-for-ai-steps.md).
[Spec 093](093-model-connections.md) gives the same steps their model.

## Scope

This spec defines:

- the grant `static` of an `mcp` connection: a bearer token or headers
- the one key that names an MCP server in a step
- which CLIs can use MCP servers, and the error for one that cannot
- the UI that adds an MCP server with a static credential

This spec does not define:

- the MCP gateway, the tool allow-list, approvals, confirmations, and
  tool catalogs. See RFC 026 and Spec 107.
- the connect flow of an `mcp` connection with OAuth. See Spec 107.
- the inline entry of `mcp_servers`, which names a server in the DAG
  file. See Spec 090.
- the model of a step. See Spec 093.

## Goal

- A workflow author names an MCP server the same way in every AI step and
  for every CLI that supports MCP.
- A manager adds a server that takes a static token once. No DAG or file
  holds the token, and an isolated agent never sees it.
- The agent sees only the tools that the step allows.

## Overview

This section is informative. The sections after it state the rules.

A manager adds an MCP server with its token or headers once, as a
connection. A step names the connection in `mcp_servers`. The agent
reaches the server only through the MCP gateway of its step, which adds
the credential and offers only the tools that the step allows.

```mermaid
sequenceDiagram
  participant A as Agent of the step
  participant G as MCP gateway of the step
  participant S as MCP server
  A->>G: tools/list, gateway token
  Note over G,S: On a worker the route is open. See On a Worker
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
- A step that runs as the Dagu user can read the values, as Spec 093
  [Policy](093-model-connections.md#policy) states for keys. Creating a
  connection on such a server says so.
- `resource` is a credential past its host, since its path or query can
  hold a secret. Dagu stores it encrypted, as the values. Responses,
  errors, audit entries, and the check-only reply of a worker's admission
  show only the host. A worker gets the rest only with the values.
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

- The gateway of RFC 026 offers the agent only the tools in `tools`, or
  every listed tool when `tools` is left out. It refuses a call of another
  tool. The agent never sees a tool that `tools` leaves out.
- A server of a static connection is not a preset, so RFC 026 counts each
  of its tools as a write tool. Only an agent DAG waits for a person before
  a write tool. `chat.completion` and `harness.run` refuse a write tool
  that `unattended` does not name, as RFC 026 states. When `agent.run`
  supports `mcp_servers`, it applies the same rule as `harness.run`. The
  editor warns about such a tool.
- An entry with `url` in place of `connection` is the inline entry of
  [Spec 090](090-agent-tools.md#mcp-servers). The DAG file names the
  server, so the step needs no connection. The gateway sends its header
  values only to its `url`, and the agent never sees them.

### CLIs

| CLI | MCP servers |
| --- | --- |
| `claude` | A temporary `--mcp-config` file, as RFC 026 states |
| `codex` | `-c mcp_servers` overrides, with `bearer_token_env_var`, as RFC 026 states |
| A local ACP agent, such as `opencode acp` | HTTP MCP entries in `session/new`, as RFC 026 states |
| A remote ACP agent | None. It cannot reach the gateway, and RFC 026 refuses it |
| `opencode`, outside ACP | No adapter yet. See [Status](#status). An `opencode` step with a model connection runs the CLI (Spec 093), so it cannot use `mcp_servers` yet |
| `pi` | No adapter yet. See [Status](#status) |
| Another provider | None until it gains an adapter, as RFC 026 states |

`dagu validate` rejects `mcp_servers` on a step whose CLI has no MCP
adapter:

```text
step "triage": harness provider "pi" cannot use mcp_servers: Dagu has no MCP adapter for pi; remove mcp_servers, or use claude, codex, or an ACP agent
```

### On a Worker

This section is the current design option for the route that
[Status](#status) lists as open.

- The gateway runs in the Dagu worker process, which Spec 092 trusts, and
  serves the agent on `127.0.0.1` only. The agent holds only the gateway
  token of its step.
- The gateway takes the values from the coordinator, as RFC 026 takes a
  token on a worker. It reaches the server through the egress proxy, with
  the proxy credential, so the proxy MUST allow the server's host only
  with that credential (`--allow-with-credential` of Spec 105). The agent
  cannot use the proxy credential, so it cannot reach the server past
  the gateway. The deployment makes the server reachable from the agent
  only through the gateway: not through any proxy route the agent can
  use, such as `--allow` hosts and `--upstream`, and not directly.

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

- The Tools section lists the project's MCP connections. A pick adds an
  `mcp_servers` entry.
- The entry shows the catalog's tools with check boxes. Each write tool
  has a toggle "Run without a person", which writes `unattended`.
- On a step whose CLI has no MCP adapter, the section says why, and offers
  no pick.

## Errors

`dagu validate` rejects:

- `mcp_servers` on a step whose CLI has no MCP adapter

The routes refuse, with the status 400:

- `token` with a header `authorization`
- a header name or value that breaks a rule of
  [Static Credentials](#static-credentials)

A step fails at run time with:

- `reconnect_required`: the connection is not `connected`
- the failures of the MCP gateway of RFC 026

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

The tools of a static server count as write tools, so a harness step lists
the ones it calls in `unattended`:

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

No test exists yet. Each change that implements a part of this spec adds
its tests here and updates [Status](#status).
