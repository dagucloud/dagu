# Spec 098: MCP Call Action

An MCP server is a program that offers tools to other programs through the Model Context Protocol, for example
a search in an issue tracker. A workflow step with `action: mcp.call` calls one of these tools. The workflow
file, called a DAG, names the tool and its arguments. No AI model takes part.

## Example

This DAG searches an issue tracker, and prints what it found:

```yaml
secrets:
  - name: TRACKER_TOKEN
    provider: env
    key: TRACKER_TOKEN

steps:
  - id: find
    action: mcp.call
    with:
      url: https://tracker.example.com/mcp
      tool: search_issues
      arguments:
        label: bug
        limit: 5
      headers:
        Authorization: Bearer ${TRACKER_TOKEN}
    timeout_sec: 60
    output: FOUND

  - id: report
    depends: [find]
    env:
      - COUNT: ${FOUND.structured_content.total}
      - TITLE: ${FOUND.structured_content.issues[0].title}
    run: echo "$COUNT open bugs. The newest is $TITLE."
```

The step `find` calls the tool `search_issues`, and stores this result in `FOUND`:

```json
{
  "content": [{ "type": "text", "text": "Found 2 issues." }],
  "structured_content": {
    "total": 2,
    "issues": [
      { "id": "T-7", "title": "Login fails" },
      { "id": "T-5", "title": "Slow search" }
    ]
  },
  "json": null,
  "is_error": false
}
```

The step `report` prints `2 open bugs. The newest is Login fails.` It gets the values through `env`, so the
shell never runs text from the server as a command.

[`examples/mcp-call.yaml`](../examples/mcp-call.yaml) reads a web page with a public MCP server.

## Scope

This spec defines:

- the keys of an `mcp.call` step
- how the step names its server and signs in
- the result, and what later steps can read from it
- the time limit
- the errors, and when the tool can run twice

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| MCP servers whose tools an AI model chooses | [Spec 095](095-mcp-servers.md), and [Spec 090](090-agent-tools.md#mcp-servers) for a server that a step names by its URL |
| Connections: their setup, their tokens and their hosts | [Spec 107](107-connections.md) |
| Secrets, and how Dagu masks them | [Spec 069](069-secrets-providers.md) |
| Which steps get a secret | [Spec 103](103-step-secrets.md) |
| References, such as `${FOUND.is_error}` | [Spec 003](003-value-resolution.md) |
| Other ways to give values to later steps | [Spec 012](012-step-outputs.md) |
| The status of a failed step and of its run | [Spec 013](013-step-run.md#when-a-step-fails) |
| Dagu as an MCP server | [Spec 020](020-mcp-server.md) |

The action works with every MCP server that uses the transport Streamable HTTP. It does not support:

- a server that runs as a local process (stdio), or that offers only the older transport HTTP+SSE
- the other features of MCP, such as resources, prompts and tasks
- questions that the server asks during a call, except that Dagu [declines a confirmation](#confirmations)

## Keys

The `with` of the step takes these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `tool` | text | Required. The name of the tool. |
| `arguments` | object | The inputs of the tool. See [Arguments](#arguments). |
| `url` | text | The address of the server. Required without `connection`. See [URL and headers](#url-and-headers). |
| `headers` | map of texts | HTTP headers for each request. |
| `connection` | text | The name of a connection that signs in to the server. See [Connections](#connections). |
| `server` | text | The service to call, such as `gmail`. Only for a Google connection. |
| `save_binary` | boolean | Whether Dagu saves images and other files as artifacts. Off by default. See [Images, audio and files](#images-audio-and-files). |
| `include_raw` | boolean | Whether the result also has the whole answer of the tool, as `raw`. Off by default. |

An unknown key or a value of the wrong type is a validation error. `connection` and `server` cannot hold a
reference ([Spec 107](107-connections.md#using-a-connection)). All other texts can.

## Server and sign-in

A step names its server in one of two ways:

- **By URL.** The step has the address, and sends its credential in a header.
- **By connection.** Dagu keeps the sign-in on the server and sends the token. The DAG holds no credential.

The host that runs the step sends the request. A step can run on a worker, which is a Dagu process on another
host. Then the worker must be able to reach the MCP server.

### URL and headers

`url` is a full address that starts with `http` or `https`. An address with a user name or a password in it is
an error.

Put the credential in a header, and take its value from a [secret](069-secrets-providers.md), as the first
example does. When another step of the DAG has the key `secrets`, this step needs it too
([Spec 103](103-step-secrets.md#step-scope)).

Dagu follows no redirect. The step fails instead, and the error says to set the final address.

### Connections

A connection is an account or a service that Dagu stores under a name, together with its sign-in
([Spec 107](107-connections.md)). This step searches a mailbox with one:

```yaml
steps:
  - id: unread
    action: mcp.call
    with:
      connection: work-google
      server: gmail
      tool: search_threads
      arguments: { query: "is:unread newer_than:1d" }
```

The provider of the connection decides which other keys the step needs:

| Provider | `server` | `url` | What the step calls |
| --- | --- | --- | --- |
| `mcp` | Not allowed | Optional | The server of the connection |
| `google` | Required without `url` | Optional | Google's MCP server for the service |
| `oauth2` | Not allowed | Required | The server at `url` |

- **`url`.** With `connection`, the step calls this address instead. It must start with `https`, and its host
  must be a [bound host](107-connections.md#binding) of the connection. Otherwise the step fails with the kind
  `auth`, and sends nothing.
- **`headers`.** The step can send more headers. `Authorization` and `Host` are validation errors.
- **Fixed tokens.** An MCP connection with a fixed token or fixed headers does not work in `mcp.call`
  ([Spec 095](095-mcp-servers.md#where-a-static-connection-works)).
- **Checks.** Dagu checks `connection` and `server` before the first step of the run
  ([Spec 107](107-connections.md#admission-checks)).

To find the name of a tool, open the page of the connection in the UI. It lists the tools, and copies one as an
`mcp.call` step.

### Confirmations

A server can ask a person to confirm an action before it acts. A step cannot wait for a person. So it declines at
once, and fails with the kind `confirmation_required`. [Spec 107](107-connections.md#confirmation-requests) lists
the ways to let the action through.

This applies to a step with a connection. Without one, Dagu tells the server at the start of the call that nobody
can confirm.

## Arguments

`arguments` is an object with the inputs of the tool. The server defines which inputs a tool has.

A reference inside the object always gives a text. With `limit: ${params.limit}`, the tool gets the text `"5"`
and not the number `5`. When the tool needs a number, write the whole object as one JSON text:

```yaml
params:
  - name: limit
    type: integer
    default: 5
steps:
  - id: find
    action: mcp.call
    with:
      url: https://tracker.example.com/mcp
      tool: search_issues
      arguments: '{"label": "bug", "limit": ${params.limit}}'
```

- Dagu first replaces the references. The text must then be a JSON object. Otherwise the step fails before it
  calls the server.
- A value with a quotation mark in it would break the JSON. So use this form only for values such as numbers.
- `arguments` can also be a single reference, such as `${params.filter}`, whose value is a JSON object.

## Result

The step writes its result to stdout, as one JSON object. With `output: FOUND`, later steps read a field as
`${FOUND.<field>}` ([Spec 003](003-value-resolution.md#fields-of-json-variables)).

| Field | Meaning |
| --- | --- |
| `content` | The list of items that the tool returned, such as texts and images. It can be empty. |
| `structured_content` | The data that the tool returned as JSON, or `null`. |
| `json` | The data that the tool returned as [JSON in a text](#json-in-a-text), or `null`. |
| `is_error` | Whether the tool [reported an error](#errors). |
| `raw` | The whole answer of the tool. Only with `include_raw: true`. |

An item of `content` has the format of MCP. For example, `${FOUND.content[0].text}` is the text of the first
item.

**Large numbers.** In `structured_content` and `raw`, a whole number over 9007199254740992 can change its last
digits. A tool should return such an ID as a text. `json` keeps every digit.

### JSON in a text

Some tools have no structured content, and return their data as a text that holds JSON. Dagu puts this data
into `json`, so that later steps can read a field such as `${FOUND.json.total}`. Both of these must be true:

- `structured_content` is `null`.
- `content` has exactly one text, and this text is a JSON object or a JSON list.

### Images, audio and files

A tool can return binary data, such as an image. By default, the result holds it as Base64 text. With
`save_binary: true`, Dagu saves each image, sound or file, and the item has its `path` instead:

```yaml
steps:
  - id: chart
    action: mcp.call
    with:
      url: https://reports.example.com/mcp
      tool: render_chart
      save_binary: true
    output: CHART

  - id: publish
    depends: [chart]
    run: cp "$DAG_RUN_ARTIFACTS_DIR/${CHART.content[0].path}" /srv/reports/chart.png
```

- The files are artifacts, which Dagu keeps with the run. They are in the folder `mcp/<step ID>/`. Each call gets a
  new folder there, so a retry overwrites nothing.
- `path` is relative to the folder in `DAG_RUN_ARTIFACTS_DIR`. The file has an extension that fits its type, such as
  `.png`, or `.bin` for an unknown type.
- `save_binary` turns on artifacts for the DAG. With `artifacts.enabled: false`, the step fails before it calls the
  server.
- Dagu [masks](#masking) nothing in the files. `raw` still holds the data.

### Size limit

With `output`, the result must fit into the [`max_output_size`](002-yaml-schema.md#root-fields) of the DAG,
1 MiB by default. With a larger result, the step fails, although the tool has run.

- Binary data can be large. `save_binary: true` keeps it out of the result.
- With `json`, the result holds the same data twice, since `content` has it too.
- Without `output`, the limit does not apply.

### Masking

A server can repeat a credential in its answer. The step writes `***` instead, in its result and in its error.
So later steps get `***` too. The step masks:

- the value of each header whose name contains `auth`, `cookie`, `key`, `token`, `secret` or `password`, in
  upper or lower case
- the part of such a value after the first space, such as the token in `Bearer <token>`
- the value of a parameter in the query of `url` whose name contains one of these words
- the token of a [connection](107-connections.md#masking)

It does not mask the values of other headers and parameters, or a credential that the server uses as the name
of a JSON field.

## Time limit

The key `timeout_sec` of the step limits the whole call. Without it, the step waits for as long as the server
takes. These events end the call early:

| Event | Kind of the error | Status of the step |
| --- | --- | --- |
| The step reaches its `timeout_sec`. | `timeout` | `failed` |
| The run reaches the `timeout_sec` of the DAG. | `timeout` | `aborted` |
| Someone stops the run. | `canceled` | `aborted` |

Dagu then tells the server that the call is canceled. The server can ignore this and finish the work. When the
server does not answer at all, the step can take up to 10 seconds longer to end.

## Errors

Each failed call has a kind:

| Kind | Cause |
| --- | --- |
| `tool` | The tool ran and reported an error. |
| `auth` | The server answered HTTP 401 or 403, or Dagu could not use the connection. |
| `confirmation_required` | The server asked for a [confirmation](#confirmations). |
| `rate_limited` | The server answered HTTP 429. |
| `protocol` | The server refused the call, for example because it has no such tool. Or it answered with a redirect, with another HTTP error such as 404, or not as an MCP server. |
| `transport` | The server could not be reached, the connection broke, or the server answered HTTP 500, 502, 503 or 504. |
| `timeout`, `canceled` | The call [ended early](#time-limit). |

The error of the step is `mcp.call: <kind> error: <message>`. A step that reaches its own `timeout_sec` has the
general timeout error of Dagu instead.

These failures have no kind: a wrong value that Dagu finds when the step starts, a result over the
[size limit](#size-limit), and a file that Dagu cannot save.

### What stdout holds after an error

With the kind `tool`, stdout holds the normal [result](#result), with `is_error: true`. The message of the tool
is in `content`. With any other kind, there is no result, and stdout holds the error:

```json
{ "error": { "kind": "rate_limited", "message": "server responded with HTTP 429 Too Many Requests; retry after 30", "retry_after": "30" } }
```

The error always has `kind` and `message`. It can have more fields:

| Field | Meaning |
| --- | --- |
| `retry_after` | For `rate_limited`: how long the server asks to wait, as the server wrote it. |
| `connection` | For `auth` and `confirmation_required`: the name of the connection, if the step has one. |
| `detail` | For `auth`: `reconnect_required` when the connection needs a new sign-in, or `insufficient_scope` when its token lacks a permission. |
| `scope` | For `insufficient_scope`: the missing permission. |

A later step can use the error when `continue_on` lets the run go on:

```yaml
steps:
  - id: find
    action: mcp.call
    with:
      url: https://tracker.example.com/mcp
      tool: search_issues
    output: FOUND
    continue_on:
      failure: true

  - id: explain
    depends: [find]
    preconditions:
      - condition: ${FOUND.error.kind}
        expected: rate_limited
    run: echo "The tracker is busy. Run this workflow again later."
```

### Calling the tool again

The step calls the tool once. When it fails, only a retry calls the tool again, for example by the
`retry_policy` of the step. `retry_policy` retries a step that reached its own `timeout_sec` only with
`on_timeout: true` ([Spec 013](013-step-run.md#retrying-a-step-that-timed-out)).

**A retry can make the tool act twice.** After `transport`, `timeout` or `canceled`, the tool may have run
although its answer got lost. After a result over the size limit, it did run. So use `retry_policy` only for a
tool that can safely run twice, such as a search.

In these cases, Dagu sends a request again without a second run of the tool:

- The server rejects the token of a connection. Dagu sends the request once more, with a new token
  ([Spec 107](107-connections.md#rejected-tokens)).
- The server ends the connection during a long call and keeps the answer. Dagu connects again and gets the
  answer.
