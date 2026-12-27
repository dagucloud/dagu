# Spec 020: MCP Server

Every Dagu server has a built-in MCP server. Through it, an AI agent such as Claude Code can read, change and run
the workflows of this Dagu. MCP, the Model Context Protocol, is the standard way in which AI agents use other
programs.

## Scope

This spec defines what all MCP tools of Dagu have in common:

- the address, and how a client signs in
- which tools an agent gets, and what no tool can do
- the protocol versions, sessions and event streams
- the resources, the prompts and the skill that a client can load
- the rules for calls and errors
- what can change from one Dagu version to the next

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The fields, results and errors of each tool | The specs in the [table of tools](#the-tools) |
| API keys and service accounts | [Spec 112](112-api-keys-and-service-accounts.md) |
| Namespaces, and roles in them | [Spec 102](102-namespaces.md) |
| `dagu mcp`, which connects a client to the Dagu on the same computer | [Spec 110](110-desktop-mode.md#how-to-connect-an-mcp-client) |
| The stricter rules for calls that come through Dagu Cloud | [Spec 036](036-mcp-execute-tool.md#calls-from-dagu-cloud) |
| The other direction: a workflow that uses another MCP server | [Spec 098](098-mcp-call.md), and [Spec 107](107-connections.md) for its sign-in |

## Goal

An agent needs one address and one sign-in to work with everything in Dagu. It does not need to know the REST API or
the files of the server.

### Example: connect an agent and make a first call

**1. Create an API key.** On the page **API Keys** of the web UI, an admin creates a key with the role **Viewer** and
the surface **MCP**. With this key, the agent can look at the workflows, but change nothing. API keys need the built-in
sign-in of Dagu. [Signing in](#signing-in) shows the other ways.

**2. Add Dagu to the client.** Many clients take a configuration like this one:

```json
{
  "mcpServers": {
    "dagu": {
      "type": "http",
      "url": "http://localhost:8080/mcp",
      "headers": { "Authorization": "Bearer dagu_..." }
    }
  }
}
```

**3. Ask the agent**, for example: "Which workflows failed today?" The agent calls the tool `dagu_read`. The status 2
means `failed`:

```json
{
  "target": "runs",
  "query": "status=2"
}
```

**4. Dagu answers** with the failed runs of today:

```json
{
  "target": "runs",
  "data": {
    "items": [
      {
        "name": "nightly-report",
        "dagRunId": "06hT3kQmXz7LpWvR9sNd2B",
        "uri": "dagu://runs/nightly-report/06hT3kQmXz7LpWvR9sNd2B",
        "status": 2,
        "statusLabel": "failed",
        "startedAt": "2026-10-27T01:00:00.120Z",
        "finishedAt": "2026-10-27T01:00:04.518Z"
      }
    ]
  },
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

The `uri` leads to the details of the run. The agent can read them next, to find out why the run failed.

## Terms

- **Client**: the program that connects to Dagu, such as Claude Code. The **agent** is the AI that works in it.
- **Caller**: the user or the service account that the client signs in as.
- **Tool**: an action that an agent can call by name, with input fields.
- **Resource**: something that a client can read by its URI, such as the log of a run.
- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG. A **child run** is a run that a step of another run starts.
- **Skill**: a folder with instructions that an agent can load. Its main file is `SKILL.md`.
- **Workspace**: a named group of DAGs and Wiki pages, for example those of one team.
- **Namespace**: a separate area with its own DAGs, runs and Wiki. While [namespaces](#namespaces) are on, they take
  the place of workspaces.

## What an agent can do

### The tools

| Tool | What it does | Changes something | Spec |
| --- | --- | --- | --- |
| `dagu_read` | Reads DAGs, runs, logs, Wiki pages, skills, connections and more | No | [021](021-mcp-read-tool.md) |
| `dagu_watch` | Waits until a run or a DAG changes | No | [113](113-mcp-watch-tool.md) |
| `dagu_change` | Creates, edits, renames and deletes DAGs, Wiki pages and skills | Yes | [022](022-mcp-change-tool.md) |
| `dagu_execute` | Starts, stops and retries runs, answers steps that wait for a person, holds steps, sets their status, and does a few tasks on the server, such as an upgrade | Yes | [036](036-mcp-execute-tool.md) |
| `dagu_sync` | Publishes, pulls and discards changes with Git | Yes | [115](115-mcp-sync-tool.md) |

Every client sees all five tools. The rights of the caller decide which calls succeed.

### What each role allows

An agent has exactly the rights of its caller, and Dagu checks them at each call. With an API key, they are the rights
of the [key](112-api-keys-and-service-accounts.md). Each role can also do everything that the roles above it in this
table can do:

| Role | What the agent can do |
| --- | --- |
| `viewer` | Read and watch |
| `operator` | Start, stop and retry runs of stored DAGs, run backfills, answer steps that wait for a person, and stop a sandbox |
| `developer` | Change DAGs, Wiki pages and skills, start a run from YAML that is not stored, and use `dagu_sync` |
| `manager` | Set the default profile of a DAG |
| `admin` | Change DAGs of the shared library, add a worker, upgrade Dagu, and delete a sandbox |

- **Where a role counts.** A role can hold for the whole server, for a workspace or for a
  [namespace](102-namespaces.md#roles).
- **Exceptions.** A few calls need more, such as reading a workbook. The specs of the tools list them.
- **Settings of the server.** While its permission `write_dags` is off, nobody can change DAGs, not even an admin. While
  `run_dags` is off, nobody can run them.
- **External authorization.** A server can ask an external service what a caller may do. This service must then allow
  the use of MCP, and also each operation.

**A role that can change DAGs can run any command.** With the role `developer` or higher, an agent can write a DAG and
start it. The commands of the DAG run with the rights of the Dagu process. Give such a key only to an agent that you
trust with that.

### What no tool can do

With any role, no tool can:

- show the value of a stored secret, an API key, or the token of a connection
- create or change users, roles, API keys or service accounts
- create, change or delete a connection, or what is in a runtime profile
- change the settings of the server, of a namespace or of Git sync
- create or delete a namespace
- delete runs or their logs

### How a person keeps control

- **Approval in the client.** `dagu_read` and `dagu_watch` are marked as tools that only read. The other three are
  marked as tools that can destroy data. A client can use these marks to ask a person before a call. Dagu does not ask.
- **Audit log.** When the server has an audit log, it records each tool call with a correct input, each read of a
  `dagu://` resource, each subscription to a run, and each refused sign-in. An entry names the caller and the client,
  when they are known. It does not have the text that a call writes.

## Endpoint

The MCP server has the same address as the web UI and the REST API, with the path `/mcp`. When Dagu runs under a base
path, `/mcp` follows it:

| Dagu | MCP endpoint |
| --- | --- |
| `http://localhost:8080` | `http://localhost:8080/mcp` |
| `https://dagu.example.com/dagu` | `https://dagu.example.com/dagu/mcp` |

## Signing in

The endpoint uses the sign-in that `auth.mode` sets for the whole server:

| `auth.mode` | What the client sends | Whose rights the agent has |
| --- | --- | --- |
| `builtin` | `Authorization: Bearer <token>`, where the token is an API key or the login token of a user | Those of the key or the user |
| `basic` | `Authorization: Basic <credentials>`, where the credentials are `username:password` in Base64 | Those of an admin |
| `none` | Nothing | Those of an admin. Everyone who reaches the address has them. |

- **A key for MCP.** An API key works here only when `mcp` is one of its surfaces. A key with only `rest_api` is
  refused. In the same way, the REST API refuses a key with only `mcp`.
- **Clients that cannot send headers.** With built-in sign-in, they can add the token to the address, as
  `/mcp?token=<token>`. Dagu ignores this token when the request has an `Authorization` header.

### Refused requests

Dagu checks the sign-in before it looks at the MCP message. A refused request gets an HTTP status and no MCP answer:

| Status | Cause | What to do |
| --- | --- | --- |
| `400` | Sign-in is off, and the server does not know the host name in the address. | Add the name to `allowed_hosts`, or set `public_url`. |
| `401` | The credential is missing or wrong, or the key has expired. | Check the key. |
| `403` | The API key does not have the surface `mcp`, or the external service refuses the use of MCP. | Add the surface to the key, or ask an admin. |
| `403` with `invalid Host header` | The request reaches Dagu at a loopback address, such as from a reverse proxy on the same host, but names another host. | Let the proxy send `Host: localhost`. The setting `allowed_hosts` does not help here. |
| `503` | The external service gives no decision. | Try again later. |

## Protocol versions and sessions

Dagu speaks MCP over Streamable HTTP. It supports the protocol versions from `2024-11-05` to `2026-07-28`. The version
decides whether the client needs a session:

| Version in the header `Mcp-Protocol-Version` | Session | Where [update notices](#updates-of-a-run) arrive |
| --- | --- | --- |
| `2026-07-28` or later | None. Each request stands alone, and no answer has an `Mcp-Session-Id`. | On a `subscriptions/listen` stream |
| Earlier | The client starts one with `initialize`, and sends its `Mcp-Session-Id` with every later request. | On the event stream that the client opens with `GET` |

- **Same features.** A client gets the same tools, resources, prompts and update notices with every version.
- **Discovery.** `server/discover` lists `2026-07-28` in `supportedVersions`.

### End of a session

A session ends when none of its requests has been open for one hour. An open event stream counts as an open request.

A session belongs to the caller that started it, with the API key and the access that the caller had then. A request
of another caller does not work in it. The same is true for the first caller after its access has changed. The session
itself goes on.

In all these cases, the request gets `404 Not Found`. The client then starts a new session.

### Open event streams

While an event stream is open, the server sends a comment at once, and then at least every 30 seconds. This keeps a
quiet connection open. A client ignores these comments, as the format of server-sent events requires.

## Calling a tool

These rules hold for every tool:

- The input is a JSON object. A field that the tool does not know is an error.
- A field that is `null` counts as absent.
- A result has the data as structured content, and a short text.
- A client must ignore fields of a result that it does not know.
- A failed call returns a tool result with `isError: true` and an [error object](#errors).

## Resource URI model

A resource URI names one thing in Dagu, such as a run or a Wiki page. The results of the tools have many such URIs. A
client reads one with `resources/read`, or passes it to `dagu_read` as `uri`.

- **Form.** A URI is `dagu://`, then the kind of thing, then its name: `dagu://runs/{name}/{dagRunId}`. It never has
  the path of a file on the server. Only the files of the [skill](#skill) and the [run inspector](#run-inspector) have
  another scheme.
- **Special characters.** Each part between two slashes is percent-encoded. This also covers the `/` in the path of a
  Wiki page: `dagu://wiki/operations/runbooks%2Frestart`.
- **Current state.** A read returns the thing as it is now, not as it was when the client got the URI.
- **Only reading.** Reading a URI never changes or starts anything.
- **Rights.** A list has only what the caller can see.

### Resources

JSON stands for the type `application/json`, YAML for `application/yaml`, and Markdown for `text/markdown`.

| URI | Content | Type | Parameters |
| --- | --- | --- | --- |
| `dagu://dags` | The list of DAGs | JSON | Yes |
| `dagu://dags/{name}/spec` | The YAML of a DAG | YAML | No |
| `dagu://runs` | The list of runs | JSON | Yes |
| `dagu://runs/{name}/{dagRunId}` | The details and the outputs of a run | JSON | No |
| `dagu://runs/{name}/{dagRunId}/logs` | The log of a run | JSON | Yes |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs` | The output of a step | JSON | Yes |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach` | The items of a `foreach` step, with their status | JSON | Yes |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}` | One item, with the status of each of its steps | JSON | No |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}/steps/{bodyStepName}/logs` | The output of one step of an item | JSON | Yes |
| `dagu://wiki` | The Wiki pages of all workspaces | JSON | Yes |
| `dagu://wiki/{workspace}` | The Wiki pages of a workspace | JSON | Yes |
| `dagu://wiki/{workspace}/{path}` | The text of a Wiki page | Markdown | No |
| `dagu://reference` | The list of built-in guides for agents | JSON | No |
| `dagu://reference/{topic}` | One [guide](021-mcp-read-tool.md#reference-topics) | Markdown | No |

**Child runs.** Every URI of a run also works for a child run, with `/sub/{subRunId}` after the ID of the root run.
The root run is the run at the top, which no step started. An example is
`dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs`.

### Parameters

Parameters follow a `?`, as in any URL. They filter a list, or choose a part of a log:

```text
dagu://dags?name=nightly&perPage=20
dagu://runs?name=nightly-report&limit=20
dagu://runs/nightly-report/20260701T010000Z/logs?tail=100
```

A URI takes the parameters that [Spec 021](021-mcp-read-tool.md#targets) lists for the same thing under `query`. An
unknown or wrong parameter fails with `invalid_resource_uri`. So does any parameter on a URI that takes none.
[Namespaces](#namespaces) add two parameters to all URIs of DAGs and runs.

### JSON of a resource

The JSON that `resources/read` returns is not always the same as `data` in a result of `dagu_read`:

| Resource | JSON |
| --- | --- |
| The lists of DAGs, runs, Wiki pages and guides | The same as `data` |
| A run or a child run | `dagRunDetails` with the details as the REST API returns them. Beside it are `outputs`, `outputsOmitted` and `outputsError`, by the [rules of Spec 021](021-mcp-read-tool.md#outputs-of-a-run). |
| Logs and `foreach` items | As the REST API returns them |

## Updates of a run

A client can subscribe to the URI of a run. The server then sends a notice that the resource was updated:

- when the run ends, with any result
- each time the run stops to wait for a person

The caller needs the same access as for reading the run. For a run that the caller cannot see, the subscription fails
with the same error as for a run that does not exist. One `subscriptions/listen` request can name several runs. It fails
as a whole when one of them fails, so the client asks again without that run.

After the end of the run, no more notices follow. When the run has already ended, the client gets one notice soon after
it subscribes. A notice does not say what happened, so the client reads the run again.

Only the URI of a run, `dagu://runs/{name}/{dagRunId}`, and that of its log bring these notices. A client can also
subscribe to another resource, such as a child run, but gets no notice for it. [`dagu_watch`](113-mcp-watch-tool.md)
can wait for a child run and for a DAG.

## Prompts

A prompt is a ready-made instruction that a person can pick in the client. All fields in this table are required:

| Prompt | Fields | What it asks the agent to do |
| --- | --- | --- |
| `dagu_create_dag` | `goal` | Write a new DAG |
| `dagu_edit_dag` | `name`, `change` | Make one change to a DAG |
| `dagu_create_wiki_page` | `workspace`, `path`, `goal` | Write a new Wiki page |
| `dagu_edit_wiki_page` | `workspace`, `path`, `change` | Make one change to a Wiki page |
| `dagu_debug_failed_run` | `name`, `dagRunId` | Find out why a run failed, and propose the next step |

The first four tell the agent to preview the change, and to apply it only when the person wants that.

## Run inspector

The run inspector is a small interactive view of runs, their steps and their logs. A client that supports the MCP
extension for apps, `io.modelcontextprotocol/ui`, can show it for results of `dagu_read` and `dagu_execute`. Other
clients show the plain result.

- The view can refresh, stop and retry a run. It uses the same tools as the agent, with the same rights.
- The definitions of the two tools name the URI of the view. A client takes it from there, since it changes between
  versions.

## Skill

Dagu serves one skill, `dagu`, which teaches an agent to write and run DAGs. It is a part of the Dagu program, so it is
the same for every caller and changes only with the Dagu version. The skills that people
[store in Dagu](096-skills.md) are not served here. An agent reads them with `dagu_read`.

A client loads the skill through the MCP extension for skills, which the server announces as
`"io.modelcontextprotocol/skills": {}`:

| Method | Result |
| --- | --- |
| `skills/list` | One entry, for `skill://dagu/SKILL.md`. There is never a second page. |
| `skills/get` with this `uri` | The same entry, in `skill` |
| `resources/read` with the `uri` of a file | The text of the file, as `text/markdown` |

- **Entry.** `frontmatter` has all fields from the head of `SKILL.md`, such as `name` and `description`. `resources`
  lists every file of the skill, `SKILL.md` included. Each has a digest in the form `sha256:{hex}`, and its size in
  bytes.
- **Files.** A file has the URI `skill://dagu/{path}`, such as `skill://dagu/references/cli.md`. It takes no
  parameters.
- **Caching.** A client can keep the answers of all three methods for one hour, and share them between callers. They
  have `cacheScope: "public"` and `ttlMs: 3600000`. The first two also have `resultType: "complete"`.
- **Errors.** `skills/get` with another `uri`, and `skills/list` with a `cursor`, fail with the JSON-RPC error
  `-32602`.
- **Folders.** The server does not list folders of a skill. It has no `directoryRead` and no
  `resources/directory/read`.

A client without this extension can use the guides under `dagu://reference` instead.

## Namespaces

[Namespaces](102-namespaces.md) divide the DAGs, the runs and the Wiki of a server. While `experimental_namespaces` is
on, these rules hold for all tools, resources and prompts:

- **Choosing a namespace.** Tools and prompts take the field `namespace`. The URIs of DAGs and runs take it as a
  parameter, such as `dagu://runs?namespace=intraday`. Upper and lower case make no difference. The default is the
  namespace `default`.
- **Library.** `library=true` in a URI selects the DAGs of the shared [library](102-namespaces.md#library), or their
  runs in the namespace. Some tools take `library` as a field.
- **Exceptions.** The specs of the tools list the calls that do not take `namespace` or `library`.
- **URIs in results.** Each URI of a DAG or a run has the parameters that lead back to the same thing. When a search
  covers all namespaces, each result names its own.
- **Wiki.** `dagu://wiki/{namespace}` lists the pages of a namespace, and `dagu://wiki/{namespace}/{path}` is one page.
  `dagu://wiki` lists those of the namespace `default`.
- **No workspaces.** A page that was in a workspace has the name of the workspace at the start of its path, such as
  `ops/runbook`. The two Wiki prompts take an optional `namespace` in place of `workspace`.
- **No access.** A namespace that the caller cannot see fails with `resource_not_found`, like one that does not exist.
- **Closed data.** When Dagu cannot open the data of a namespace, a read fails with `resource_unavailable`.
- **Outside of namespaces.** The guides and the skill belong to no namespace.

The descriptions of the tools, the guides and the prompts explain these rules to the agent.

While `experimental_namespaces` is off, `namespace` and `library` are unknown fields and parameters.

## Errors

A failed read of a resource returns an error object in place of the content:

```json
{
  "code": "invalid_resource_uri",
  "message": "Unsupported DAG resource path.",
  "resourceUri": "dagu://dags/nightly-report/yaml",
  "operation": "resources/read",
  "details": { "field": "uri" }
}
```

A failed call of a tool also has `code` and `message`. The spec of the tool defines its other fields.

| Field | Meaning |
| --- | --- |
| `code` | Always present. A client decides by this field. |
| `message` | Always present. A text for the reader, which a client must not parse. |
| `resourceUri` | When it applies: the URI that could not be read |
| `operation` | When it applies: the MCP method that failed |
| `details` | When it applies: more about the problem |

A read of a resource can fail with these codes. The tools use the same codes where they apply, and have more of their
own:

| Code | Cause |
| --- | --- |
| `invalid_resource_uri` | The URI is malformed, has another scheme or an unknown form, or has a wrong parameter. |
| `unsupported_resource` | The URI names a kind of thing that Dagu does not have as a resource. |
| `resource_not_found` | The thing does not exist, or the caller must not know that it exists. |
| `resource_unavailable` | The thing exists but cannot be read now. |
| `unauthenticated` | The server needs a sign-in, and the request has none. |
| `unauthorized` | The caller lacks the right to do this. |
| `internal_error` | The server failed unexpectedly. |

## What can change between versions

An agent sees the tools as the server describes them when it connects. A client that has its own code for Dagu must
expect these changes in a new version:

- **More fields.** A result can get new fields.
- **JSON of resources.** This spec does not fix the fields in the JSON of lists, runs and logs. For the results of
  `dagu_read`, [Spec 021](021-mcp-read-tool.md) defines them.
- **Texts.** The wording of messages, tool descriptions, guides, prompts and the skill can change.
- **Old names.** Until v3.1, Dagu accepts `project` as the [old
  name](102-namespaces.md#old-names-from-before-the-rename) of `namespace`.
