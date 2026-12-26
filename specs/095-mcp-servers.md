# Spec 095: MCP Servers

An MCP server is a program that offers tools to an AI agent through the Model Context Protocol, for
example a search in an issue tracker. A workflow step gives its agent these tools with the key
`mcp_servers`. Dagu stands between the agent and the servers: it holds the credentials, and lets through
only the calls that the step allows.

## Scope

This spec defines:

- the key `mcp_servers`, and which steps and agents can use it
- when a tool can run although no person approves the call
- MCP connections with a fixed token or fixed headers
- the MCP gateway: the tools that it offers, its calls, its limits, its records and its errors
- what changes when the step runs on a worker
- how the UI adds an MCP server, and how the editor shows the servers of a step

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The keys of an entry that names a server by its URL | [Spec 090](090-agent-tools.md#mcp-servers) |
| `chat.completion` | [Spec 059](059-chat-completion.md) |
| `agent.run`, and what each agent does in its own way | [Spec 091](091-agent-node.md) |
| `harness.run`, and its rules for an agent that uses MCP servers | [Spec 067](067-harness.md#mcp-servers) |
| Connections in general, and the sign-in to an MCP server with OAuth | [Spec 107](107-connections.md) |
| The model of a step | [Spec 093](093-model-connections.md) |
| `mcp.call`, a step that calls one MCP tool with no agent | [Spec 098](098-mcp-call.md) |
| Sandboxes | [Spec 117](117-sandbox.md#agents) |

## Goal

- An author names an MCP server in the same way in every AI step and for every agent.
- A manager stores the credential of a server once. No DAG holds it, and Dagu does not give it to the
  agent.
- The agent can use only the tools that the step allows.

In this example, an agent works with an issue tracker:

```yaml
steps:
  - id: triage
    action: agent.run
    with:
      provider: claude
      connection: team-anthropic
      model: sonnet
      prompt: Find earlier issues like issue 42, and link them in a comment on it.
      mcp_servers:
        - connection: tracker
          tools: [search_issues, get_issue, add_comment]
          unattended: [search_issues, get_issue, add_comment]
```

`tracker` is the name of a connection to the MCP server of the issue tracker. The server has more tools,
such as one that deletes an issue. The agent does not see them, because `tools` does not name them.

## Terms

- **AI step**: a step with the action `chat.completion`, `agent.run` or `harness.run`.
- **Agent**: what calls the tools. In a `chat.completion` step, it is the model.
- **Agent CLI**: an agent that runs as a command-line program, such as Claude Code.
- **Local ACP agent**: an agent on the host of the step that Dagu talks to through the Agent Client
  Protocol.
- **Connection**: a service that Dagu stores under a name, with its credential
  ([Spec 107](107-connections.md#terms)).
- **MCP connection**: a connection to one MCP server. Its provider is `mcp`.
- **Inline entry**: an entry of `mcp_servers` that names a server by its URL, with no connection.
- **MCP gateway**: the part of Dagu that stands between the agent and the MCP servers of a step.
- **Attempt**: one run of the agent for a step. Each provider that a step tries from `fallback` is a new
  attempt, and so is each retry of the step. A `chat.completion` step makes one attempt, also when it
  tries several models.
- **Error result**: the answer to a tool call that failed. The agent reads the error, and the step goes
  on.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.

## The key `mcp_servers`

`mcp_servers` is a list in the `with` of an AI step. An entry has one of these forms:

- the name of an MCP connection, such as `docs`
- an object with the key `connection`, as in the example above
- an inline entry, with the keys of [Spec 090](090-agent-tools.md#mcp-servers)

An object with `connection` has these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `connection` | string | Required. The name of an MCP connection in the namespace of the run. |
| `tools` | list | The tools that the agent sees. Without this key, it sees every tool of the server. With an empty list, it sees none. |
| `unattended` | list | The tools that can run although no person approves the call. |

The connection must be an MCP connection. An entry for a service of a Google connection, such as
`work-google/calendar`, is a validation error.

### Tools that change something

An MCP tool can change something, such as delete an issue. Dagu cannot know which tools do, and does not
rely on what the server says about them. So it treats each tool as one that changes something and needs
the approval of a person.

An AI step cannot wait for this approval. So a call runs only when `unattended` names the tool. Any other
call gets the error result `approval_required`.

An entry without `unattended`, such as the name of a connection alone, offers tools that the agent sees
but cannot use. The editor warns about each tool that `unattended` does not name.

### When Dagu checks an entry

| When | What Dagu checks |
| --- | --- |
| In `dagu validate`, which reads no connection | The keys and the types are right. Each name is written out, not a reference such as `${params.SERVER}`. No two entries have the same name. The agent of the step can use MCP servers. |
| Before the first step of the run | The connection exists in the namespace of the run, and is an MCP connection ([Spec 107](107-connections.md#admission-checks)). |
| When the step starts, before its agent | The connection works, and the server has the tools that the entry names. See [Errors at the start of a step](#errors-at-the-start-of-a-step). |

### CLIs

These steps can use `mcp_servers`:

| Action | Agents |
| --- | --- |
| `chat.completion` | Every model |
| `agent.run` | Every [driven provider](091-agent-node.md#driven-providers), such as `claude`, `codex` and `gemini`, and a local ACP agent |
| `harness.run` | `claude`, and a local ACP agent ([Spec 067](067-harness.md#mcp-servers)) |

With any other agent, the key is a validation error that names the provider.

The key is not valid in the `llm` block of a DAG. So the agent of a DAG with `type: agent` has no MCP
servers of its own.

## Static credentials

Many MCP servers let Dagu sign in with OAuth ([Spec 107](107-connections.md#any-mcp-server)). Others take
a fixed token, or a fixed header such as an API key. For these, an MCP connection has the grant `static`.
A grant is the way in which a connection gets its access.

A static connection has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `resource` | string | Required. The URL of the server. It starts with `https`, and has no user name, password or fragment. It can have a query. |
| `token` | string | A token. Dagu sends it in the header `authorization`, as `Bearer <token>`. |
| `headers` | map | Other headers and their values, 16 at most. |

A connection to a server that needs no credential has neither `token` nor `headers`.

These rules apply to the token and the headers:

- A header name has 1 to 64 letters, digits and hyphens, and starts with a letter. Upper and lower case
  are the same, so `X-Key` and `x-key` in one connection are an error.
- A value has 1 to 8192 bytes and no control character.
- A connection cannot have both `token` and a header `authorization`.
- Dagu or HTTP itself sets some headers, so a connection cannot: `host`, `content-length`,
  `content-type`, `accept`, `accept-encoding`, `content-encoding`, `mcp-session-id`,
  `mcp-protocol-version`, and headers for a single network hop, such as `connection`.

A request that breaks a rule fails with the status 400.

### Creating and reading a static connection

`POST /connections` creates the connection:

```json
{
  "name": "docs",
  "provider": "mcp",
  "grant": "static",
  "resource": "https://docs.example.com/mcp",
  "headers": { "x-api-key": "<the value>" }
}
```

A response has these fields, among others:

```json
{
  "name": "docs",
  "provider": "mcp",
  "grant": "static",
  "host": "docs.example.com",
  "tokenSet": false,
  "headers": [
    { "name": "x-api-key", "updatedAt": "2026-11-04T10:00:00Z" }
  ],
  "status": "connected"
}
```

Nobody can read a value back. Responses, errors and the audit log show only whether a token is set, the
names of the headers, and the host of the URL. The rest of the URL can hold a secret too.

The other routes of a connection work as in [Spec 107](107-connections.md#rest-api): the list of its
tools, and Try it, with which a person calls one tool. Dagu [removes the credential](#credentials) from
what they return.

### Changing a static connection

`PATCH /connections/{name}` takes `resource`, `token` and `headers`. A change of the token or the headers
is called a rotation:

- A rotation replaces the whole set. A token or a header that the request leaves out is deleted.
- An empty `headers` with no token removes every value.
- A blank `token` with no `headers` keeps the stored values.
- A new `resource` needs the token or the headers again in the same request, if the connection has any.
  So nobody can send a stored value to a server of their choice.

### Where a static connection works

Only `mcp_servers` uses a static connection. A run with another use of it, such as `mcp.call` or
`http.request`, fails before its first step. A static connection has no OAuth app, and never exports its
credential.

### Connection status

Dagu lists the tools of the server after a create, after a rotation, and in a Test
(`POST /connections/{name}/test`). The result decides the status:

| Status | Meaning | What changes it |
| --- | --- | --- |
| `connected` | The server listed its tools. | An answer 401 from the server, or a rotation to values that do not work |
| `pending` | Dagu has not listed the tools with the current values, or could not. `statusReason` tells why. | A Test or a rotation that lists the tools |
| `needs_reconnect` | The server answered 401 to values that worked before. The UI shows "Credential rejected". | Only a rotation |

- A step that uses a connection with another status than `connected` fails when it starts, with
  `reconnect_required`.
- When a Test of a `connected` connection fails for another reason than a 401, the connection stays
  `connected`.
- A Test of a connection with the status `needs_reconnect` sends nothing, and fails.
- A change to `needs_reconnect` records the event `connection.needs_attention`. A rotation that repairs the
  connection records `connection.restored` ([Spec 107](107-connections.md#events)).

## MCP gateway

Each attempt of a step with `mcp_servers` has its own MCP gateway. The agent talks only to the gateway:

1. The agent calls a tool of the gateway.
2. The gateway checks that the step allows the call.
3. The gateway sends the call to the MCP server, with the credential of the connection.
4. The gateway removes the credential from the answer, and gives the answer to the agent.

An agent CLI reaches the gateway at a local address, with a secret that Dagu makes for the attempt. The
secret does not work after the attempt, and Dagu masks it in the output of the step.

### Tools

When an attempt starts, the gateway reads the list of tools of each server. For a connection, this list
can be up to 10 minutes old ([Spec 107](107-connections.md#tool-catalog)). So a tool that was just added
to a server can be missing.

The agent sees the same tools during the whole attempt. A tool that the server adds later appears in the
next attempt.

**A tool that changes.** A server can change what a tool does during an attempt. The gateway therefore
reads the list again while the agent makes calls. When the server removed a tool, or changed its
definition, such as its description or its inputs, each later call of it gets `tool_changed`. Dagu notices
a change within 13 minutes.

**A list that cannot be read again.** Calls go on until the last list is 10 minutes old. After that, each
call to that server gets `catalog_unavailable`.

### Tool names

The gateway names a tool after its connection and itself, as `<connection>__<tool>`. The tool `search` of
the connection `docs` is `docs__search`. For an inline entry, the first part is its `name`. Each character
other than an ASCII letter, a digit, `_` or `-` becomes `_`.

`tools` and `unattended` take the name that the server gives a tool, such as `search`.

Each name must follow these rules. Otherwise the step fails when it starts:

- No other tool of the step can have the same name, for example a [DAG tool](090-agent-tools.md#tool-names).
- In a `chat.completion` step, a name has at most 64 characters. An agent CLI has a limit of its own, and
  can add a prefix that counts too.

### Calls

**What the agent gets.** The answer holds the text and the structured content that the server returned.
For anything else, such as an image, the agent gets a line that names the type. The agent can use the
tools of a server, but no other feature of MCP, such as resources and prompts.

**A failed call.** The agent gets an error result, and decides what to do. When the tool itself reports an
error, the agent gets the text of the server. [Errors in a call](#errors-in-a-call) lists the other
errors.

**Confirmations.** Some servers ask a person to confirm an action. The gateway declines such a request at
once, and the call gets `confirmation_required`. [Spec 107](107-connections.md#confirmation-requests)
lists the ways to let the action through.

**Repeated calls.** The gateway sends a call a second time in one case only: the server rejected the OAuth
token of the first try, and so did not run the tool. It does not try a rejected static credential again.

**Rate limits.** When a server answers 429 with a wait time (`Retry-After`), the agent gets
`rate_limited` with this time. Until the time has passed, the gateway refuses each call to that server,
also in a later `fallback` attempt. When the wait is longer than 15 minutes, or than the time that the
step has left, the step cannot call the server again. Without a wait time, the gateway holds no call back.

### Credentials

**Where the credential goes.** The gateway sends it only to the URL of the connection, over HTTPS with a
valid certificate. It follows no redirect and uses no proxy.

**What Dagu removes.** A server can repeat a credential in what it returns. Dagu removes the token, the
header values, and the URL after its host from the descriptions of tools, from results and from errors.
Sometimes this would change what a tool does or what a result says, for example when a value is part of a
tool name. Then the list of tools fails with `catalog_unsafe`, or the call with `upstream_error`.

**What this does not protect against:**

- A server can encode a credential, for example in base64. Dagu does not find it then.
- Steps run as the operating system user of Dagu. On the host that stores the connections, a step can
  read them. A worker does not store them.
- A server can trust its network instead of a credential. If the agent can reach such a server without
  the gateway, the limits of the step do not apply. The network must prevent that.

### Limits

| Limit | Value |
| --- | --- |
| Calls in one attempt, refused calls included | 100 |
| Calls to one server at the same time | 1. Later calls wait. |
| Time for a call, with its wait for earlier calls | 35 seconds |
| Time for the server to answer one request | 30 seconds |
| Arguments of a call | 1 MiB |
| Answer of the server | 8 MiB |

The limit [`tool_result_max_bytes`](090-agent-tools.md#limits) also applies. A longer text is cut there.
Structured content cannot be cut, so a call with more of it gets `result_too_large`.

The list of tools of a server has limits of its own ([Spec 107](107-connections.md#tool-catalog)).

### Records

**Step log.** Each call has a line in the stderr of the step, with the connection, the tool, the outcome,
the time and the sizes:

```text
mcp call tracker add_comment: ok in 412 ms, 96 bytes sent, 230 bytes received
```

The outcome is `ok`, `tool_error` when the tool itself reported an error, or an error of
[Errors in a call](#errors-in-a-call). After the limit of 100 calls, one line gives the number of the
calls over it.

**Log of the Dagu process.** It has a line for the same call, with `action=mcp_gateway_call`. For a step
on a worker, the coordinator logs the calls that reach it too.

**Run status.** For each server, the status of the step holds the outcome of the last call. It also holds
the number of calls, and how many of them Dagu refused. A step can succeed although Dagu refused calls.
[Spec 107](107-connections.md#run-records) defines the fields.

None of these records holds the arguments or the result of a call. The output of an agent CLI and the
messages of a `chat.completion` step can hold both.

## On a worker

For a step on a worker, the coordinator holds the credentials, lists the tools and sends the calls. The
worker gets no token, no header value, and no part of the URL after the host. These rules follow:

- The coordinator must be able to reach the MCP server. The worker need not.
- The coordinator does not call a server at a loopback address, such as `https://localhost:8443/mcp`. The
  run or the step fails. A server on the same host works at another address of that host.
- When another step of the DAG uses the same connection in another way, such as with `mcp.call`, the
  worker does get its OAuth token.

An [inline entry](#inline-entries) is different: the worker itself reaches the server.

**Child DAGs.** A child DAG can run in the same process as its parent. There, a step whose `mcp_servers`
names a connection fails when it starts, with `connection_forbidden`. Send the child DAG to a worker of
its own, for example with `worker_selector`.

**Steps with the same name.** The coordinator tells steps apart by their names. Steps of a DAG that share
a name, such as steps in two `foreach` bodies, need the same entry for a connection. With different
entries, the step fails when it starts, or a call that only one of them allows is refused.

**An older coordinator.** When the coordinator has no MCP gateway, a step whose `mcp_servers` names a
connection fails when it starts, with `gateway_unavailable`. The error says to upgrade the coordinator.
The other steps of the run are not affected.

## Inline entries

The gateway serves an inline entry by the rules above, with these differences:

- The process that runs the step sends the requests, also on a worker. So an inline entry works in a child
  DAG that runs in the process of its parent.
- The URL can start with `http`.
- The gateway asks the server for its tools at each start of an attempt.
- There is no connection, so there is no status, no sign-in and no check before the first step. When the
  server answers 401, the step fails at its start, or the call gets `auth_rejected`.

When the host that runs the step sets `experimental_connections: false`, inline entries are off with all
[connections](107-connections.md). A step with one fails when it starts, with `gateway_unavailable`.

## UI contract

### Connections page

**Add.** "MCP server" is one of the choices. The form asks for the URL, and then for the credential:

| Credential | What the form asks for |
| --- | --- |
| Sign in | A sign-in with OAuth ([Spec 107](107-connections.md#any-mcp-server)) |
| Token | One password field |
| Headers | Up to 16 rows, each with a name and a password field |
| None | Nothing |

The last three make a static connection. After the create, the row shows the number of tools, or why Dagu
could not list them.

**Row.** The row of a static connection shows its name, the host, whether a token is set or the names of
its headers, the status, the number of tools, and the DAGs that name the connection.

**Rotate credentials.** This action asks for every value again, and shows the names of the current
headers.

The password fields are empty after each request, also after one that failed.

### Step forms

The Tools section of an AI step lists the MCP connections of the namespace. The author picks one to add an
entry. The entry shows the tools of the server, each with a check box for `tools` and the switch "Run
without a person" for `unattended`.

When the agent of the step cannot use MCP servers, the section says so and offers no connection.

## Errors

An error of a call starts with a code, such as `approval_required`. At the start of a step, `mcp_servers:`
comes first. Except for the name of a missing permission and a wait time, its text comes from Dagu, not
from the server.

### Errors at the start of a step

The attempt fails before its first request to the model, and before its agent CLI starts. Whether an entry
of `fallback` runs next depends on the action ([`agent.run`](091-agent-node.md#fallback),
[`harness.run`](067-harness.md#fallback)).

These errors have no code. They name the tool, or both tools:

- `tools` or `unattended` names a tool that the server does not have.
- `unattended` names a tool that `tools` leaves out.
- The [name of a tool](#tool-names) is too long, or another tool of the step has it.
- A tool has an input with a name that the agent CLI uses itself.

These errors have a code:

| Error | Cause |
| --- | --- |
| `reconnect_required`, or `reconnect required` when the step does not run on a worker | A connection is not `connected`, or its OAuth app is `invalid`. |
| `auth_rejected` | The server rejected a new OAuth token too, or the headers of an inline entry. |
| `insufficient_scope` | The credential lacks a permission, which the error names. |
| `connection_changed` | The connection changed while Dagu read the list of tools. |
| `connection_forbidden` | A rule of [On a worker](#on-a-worker) forbids the use of the connection. |
| `upstream_unavailable` | The server did not answer in time, could not be reached or answered with a 5xx status. |
| `catalog_too_large` | The list of tools is over a [limit](107-connections.md#tool-catalog). |
| `catalog_unsafe` | The list holds a credential that Dagu [cannot remove](#credentials). |
| `gateway_unavailable` | The run has no MCP gateway, for example under an older coordinator, or the gateway could not start. |

`gateway_unavailable` can also come at the end of an attempt. It then means that the agent ended normally
but never connected to the gateway, so it worked without its tools.

### Errors in a call

The agent gets an error result. In the cases of this table, the gateway did not send the call to the
server. When several apply, the agent gets the first one:

| Error | Cause |
| --- | --- |
| `budget_exhausted` | The attempt already made 100 calls. |
| `tool_not_offered` | An agent CLI called a tool that the gateway does not offer. In a `chat.completion` step, the error is the one of [Spec 090](090-agent-tools.md#the-effective-catalog). |
| `request_too_large` | The arguments are over 1 MiB. |
| `invalid_arguments` | The arguments are not a JSON object. |
| `approval_required` | `unattended` does not name the tool. |
| `connection_changed` | Since the attempt started, the connection got a new credential or was removed. |
| `reconnect_required` | The connection needs a new sign-in or a rotation. |
| `tool_changed` | The server [changed or removed the tool](#tools). |
| `rate_limited` | The server asked to wait, and the time has not passed. |
| `catalog_unavailable` | Dagu [could not read the list of tools](#tools) for 10 minutes. |

`connection_changed`, `reconnect_required` and `tool_changed` last until the end of the attempt.

In these cases, the gateway tried to send the call:

| Error | Cause |
| --- | --- |
| `reconnect_required` | The server rejected the credential, and the connection now needs a new sign-in or a rotation. |
| `auth_rejected` | The server rejected a new OAuth token too, or the headers of an inline entry. |
| `insufficient_scope` | The credential lacks a permission, which the error names. |
| `rate_limited` | The server answered 429. |
| `confirmation_required` | The server asked a person to confirm the action. |
| `connection_forbidden` | On a worker, the server has a loopback address, or the step ended during the call. |
| `upstream_unavailable` | The server did not answer in time, could not be reached or answered with a 5xx status. |
| `upstream_error` | The server answered with a redirect, with another HTTP error, or not as an MCP server. Or its answer holds a credential that Dagu [cannot remove](#credentials). |
| `result_too_large` | The answer is over a [limit](#limits). |

After `upstream_unavailable`, the server may have run the tool all the same.
