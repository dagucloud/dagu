# Spec 094: Model Gateway

The model gateway is the part of Dagu that sends the model requests of a workflow step to the model
provider. It adds the API key to each request on the way, so neither the step nor its agent ever gets the
key.

## Scope

This spec defines:

- where the gateway runs, and what it needs from the network
- which requests it allows, and what it changes in a request and in an answer
- what the gateway protects, and what it does not
- what changes when the step runs on a worker
- the log line of each model request
- the limits and timeouts, and the configuration keys `ai.relay.*`
- the reasons for which a model request fails

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Model connections: their keys, base URLs and allowed models, and how a step chooses one | [Spec 093](093-model-connections.md) |
| The token counts that a run records | [Spec 093](093-model-connections.md#runs) |
| `agent.run`, and when a failed model request decides how its attempt ends | [Spec 091](091-agent-node.md#reasons) |
| The gateway for the MCP servers of a step | [Spec 095](095-mcp-servers.md) |
| Connections in general, and how a worker proves which runs it has | [Spec 107](107-connections.md) |
| How a step in a sandbox reaches the gateway | [Spec 117](117-sandbox.md) |

## Goal

- An agent can use a model without getting the key.
- The key works only for the requests that the step needs, and only while the step runs.
- When a request fails, the step tells why.

In this example, an agent CLI uses the model connection `anthropic-main`:

```yaml
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Explain why the test in the log fails.
```

Each model request of the CLI takes this path:

1. The CLI sends the request to an address on its own host, with a temporary secret in place of the key.
2. Dagu passes the request to the gateway.
3. The gateway checks the request, adds the key of `anthropic-main`, and sends it to Anthropic.
4. The gateway removes the key from the answer, if it is there, and the CLI gets the answer.

## Terms

- **Model connection**: a model API and its key, stored in Dagu under a name.
- **Model provider**: the service that runs the models, such as Anthropic, or a model server in your own
  network.
- **Protocol**: the form of a model API, such as `anthropic-messages`
  ([Spec 093](093-model-connections.md#terms)).
- **CLI**: a coding agent that runs as a command-line program, such as Claude Code.
- **Relay**: a small HTTP server that Dagu runs beside a CLI. It passes the requests of the CLI to the
  gateway.
- **Relay secret**: a random value that the CLI sends to the relay in place of the key.
- **Attempt**: one run of a CLI for an `agent.run` or `harness.run` step. A retry and an entry of
  `fallback` are new attempts.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.
- **Local run**: a run that one Dagu process does by itself, with no worker, such as a run of
  `dagu start`.

## Where the gateway runs

| Run | Where the gateway is |
| --- | --- |
| A local run | In the process of the run |
| A run on a worker | In the coordinator. The worker never gets the key. |

A worker sends its model requests over the connection that it already has to the coordinator, so the
gateway needs no port of its own.

The network must allow this:

- The host of the gateway must reach the model provider. For a run on a worker, that is the coordinator.
  The worker need not reach the model provider.
- The gateway connects to the model provider directly. It ignores proxy settings such as `HTTPS_PROXY`.

The model requests of all workers go through the coordinator. When a worker cannot reach it, they fail
with `relay_unavailable`.

## The relay

A CLI can reach the gateway only through a relay. Each attempt on a model connection has its own:

- The relay listens on `127.0.0.1`, at a random free port. Dagu gives the CLI this address in place of the
  address of the model provider.
- Each request must carry the relay secret. The secret is new for each attempt, and Dagu masks it in the
  output of the step.
- The relay ends with the attempt. Requests that are still open fail, and the secret no longer works.
- Dagu adds `127.0.0.1` and `localhost` to `NO_PROXY` for the CLI, so a proxy of the host does not get the
  requests.

A `chat.completion` step needs no relay, because Dagu itself sends its requests. The rest of this spec
applies to it in the same way.

## Allowed requests

The gateway allows only the requests that a step needs to use a model. They depend on the protocol of the
step:

| Protocol | Allowed requests |
| --- | --- |
| `anthropic-messages` | `POST /v1/messages`, `POST /v1/messages/count_tokens`, `GET /v1/models`, `GET /v1/models/{id}` |
| `openai-chat` | `POST /chat/completions`, `GET /models`, `GET /models/{id}` |
| `openai-responses` | `POST /responses`, `GET /models`, `GET /models/{id}` |
| `gemini-generate-content` | `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent` and `:countTokens` |

The gateway refuses any other request, such as an upload of a file. The model provider does not get it.

**Headers.** Only `content-type`, `accept`, `user-agent`, `anthropic-version`, `anthropic-beta` and
`openai-beta` reach the model provider, with the header that carries the key. The gateway drops every
other header that the CLI sends.

**Allowed models.** A connection can limit the models that a request can name
([Spec 093](093-model-connections.md#model-traffic)). When someone changes the list, a step on a worker
follows it from its next request. A local run keeps the list that it read at its start.

**Background responses.** The Responses API of OpenAI can go on with an answer after the request has
ended. The gateway refuses a request that asks for this, because the model provider would still charge for
the answer after the step is over.

## Answers

The CLI gets the status, the headers and the body that the model provider sent. A streamed answer arrives
piece by piece, as the model provider sends it. The gateway changes or refuses only this:

- **The key.** The gateway replaces each copy of the key in an answer with `*`. It does the same with the
  path of a URL of the connection, which can hold a secret ([Spec 093](093-model-connections.md#binding)).
  A path that a preset uses, such as `/v1`, stays.
- **Headers.** Cookies, and headers for a single network hop, do not reach the CLI. Others do, such as
  `retry-after`.
- **Redirects and compressed answers.** The request fails with `upstream_error`. The gateway cannot look
  for the key in a compressed answer.

**Repeated requests.** With each error, the relay tells the CLI not to send the request again, so the
`retry_policy` of the step decides about a retry. The errors that can pass by themselves are an exception
([Refused requests](#refused-requests)). Some CLIs repeat a request all the same.

**Canceled requests.** When the CLI gives up a request, or the step stops, the gateway cancels the request
at the model provider.

**An answer that breaks off.** The gateway can have to end an answer that has already started, for example
at a timeout. The CLI then sees a broken connection, not an error status. The step log gives the reason.

## What the gateway protects

**From the agent.** A prompt, a file or the result of a tool can mislead an agent, so the gateway does not
trust it. Until its attempt ends, an agent can send the allowed requests on the connection of its step. It
cannot:

- read the key
- send the key to a host that is not in the connection
- use the key for another part of the model provider's API
- use a connection of another step or another run, or a model that the connection does not allow

**From a worker.** Nothing that the coordinator sends to a worker holds the key. Someone who takes over a
worker can send model requests for the runs that this worker has, but only while they run.

**What it does not protect against:**

- **Cost.** An agent can send as many allowed requests as it likes, one after another. The
  [limits](#configuration) apply to each request, and to the number of open requests, but not to the
  total.
- **Data that goes to the model provider.** The model provider gets everything in a request. It can also
  run tools of its own, such as a web fetch, and so reach hosts that your network blocks for the agent.
  The gateway does not refuse a request that asks for such tools.
- **Other programs on the host.** A program that can read the relay secret can use the relay until the
  attempt ends.
- **The host of the gateway.** The process of the gateway holds the key in memory. In a local run, the
  step runs on the same host, and [can read the key from the files of
  Dagu](093-model-connections.md#policy).
- **A key in another form.** The gateway finds a key that is written with the usual escapes of JSON or of
  a URL. It does not find one that the model provider encodes, for example in base64.

## On a worker

### Identity checks

The coordinator does not rely on what a worker says about a step. It reads the step from the DAG of the
run, and sends a request to the model provider only when all of this is true:

- The run was sent to this worker, and is still running there ([Spec 107](107-connections.md#workers)).
- The step has not ended.
- The step uses the connection, in its own keys, in `fallback` or through `llm.connection`.
- The connection exists in the namespace of the run, and none of its base URLs is [local to the
  coordinator](093-model-connections.md#binding).
- The protocol is the one that [Dagu chose for the step](093-model-connections.md#choosing-the-protocol).

While a request is open, the coordinator checks every 10 seconds that the run and the step are still
active. It cancels the open requests of a run that has ended, or whose worker it no longer hears from.

These rules follow:

- **Namespaces.** A step on a worker uses the connections of its run's namespace, as a local run does. A
  run of a [library DAG](102-namespaces.md#runs-of-library-dags) uses those of the namespace that started
  it. The coordinator takes the namespace from the run that it sent to the worker, never from the request.
- **Child DAGs.** A child DAG that runs in the process of its parent can use a model connection only when
  the parent names it as written, not with a reference such as `dag: mail-${params.team}`
  ([Spec 107](107-connections.md#workers)).
- **Steps with the same name.** The coordinator tells steps apart by their names. Steps of a DAG can share
  a name, for example in two `foreach` bodies. A connection then works only when each of them uses it,
  with the same protocol.

### Version check

A run that uses a model connection goes only to a worker whose version of Dagu supports model connections,
and supports them for each CLI that the run uses. This includes the other DAGs in the same file. When the
matching workers are too old, the run waits or fails, and the message says to upgrade them.

The coordinator can be the older side. When it has no model gateway, the run fails before its first step:

```text
connection "anthropic-main": relay_unavailable: the coordinator does not relay the model requests of workers; upgrade the coordinator
```

## Records

**Step log.** Each model request that fails has a line in the stderr of the step, with the request and the
reason:

```text
model request POST /responses: model_not_allowed: model "gpt-5" is not in allowed_models of connection "openai-team" [kind: error]
```

**Log of the gateway.** The process of the gateway logs a line for each request, also for one that it
refuses. This is the log of the Dagu process, not the audit log:

```text
msg="model relay request" action=model_relay_request run_id=0193... dag=fix-bug step=fix worker_id=worker-1 connection=anthropic-main project=default method=POST route=messages status=200 request_bytes=1834 response_bytes=40211 first_byte_ms=512 duration_ms=1873
```

| Field | Content |
| --- | --- |
| `run_id`, `dag`, `step` | The run and the step that sent the request |
| `worker_id` | The worker, or `local` for a local run |
| `connection`, `project` | The connection and its namespace |
| `method`, `route` | The method, and a name for the kind of request, such as `messages`, `responses` or `models` |
| `status` | The HTTP status of the answer or of the refusal |
| `reason` | Why the gateway refused or ended the request |
| `request_bytes`, `response_bytes` | The size of the request and of the answer |
| `first_byte_ms`, `duration_ms` | The time until the answer started, and the whole time, in milliseconds |

A text field with no value is left out. For example, a request of a worker that does not have the run gets
a line without `run_id`.

The line never holds the key, a header, the text of a request or an answer, the URL or the model. A
request without the right relay secret does not reach the gateway, so only the step log tells of it.

## Configuration

These keys in the configuration file set the limits of the gateway. The coordinator reads them for the
runs on workers, and a local run reads them on its own host. A worker does not read them.

**Size and number.** A request over one of these limits fails with the reason in the last column:

| Key | What it limits | Default | Range | Reason |
| --- | --- | --- | --- | --- |
| `ai.relay.max_request_bytes` | The body of a request | 16777216 (16 MiB) | 1024 to 268435456 | `request_too_large` |
| `ai.relay.max_header_bytes` | The headers of a request that reach the model provider | 32768 (32 KiB) | 1024 to 262144 | `request_too_large` |
| `ai.relay.max_response_bytes` | The body of an answer | 268435456 (256 MiB) | 1024 to 1073741824 | `response_too_large` |
| `ai.relay.max_streams_per_run` | The requests that one run has open at the same time | 8 | 1 to 256 | `too_many_streams` |
| `ai.relay.max_streams` | The requests that the coordinator has open at the same time, or the process of a local run | 128 | 1 to 65536 | `too_many_streams` |

A run whose agents work in parallel can reach `max_streams_per_run`.

The gateway holds the body of each open request in memory. With the defaults, that is up to 2 GiB:
`max_streams` times `max_request_bytes`.

**Time.** A request over one of these limits fails with `upstream_timeout`:

| Key | What it limits, in seconds | Default | Range |
| --- | --- | --- | --- |
| `ai.relay.connect_timeout_sec` | The time to connect to the model provider | 10 | 1 to 120 |
| `ai.relay.idle_timeout_sec` | A pause in which the client sends no byte of its request, or takes no byte of the answer | 300 | 1 to 3600 |
| `ai.relay.total_timeout_sec` | The whole request, with its answer | 3600 | 1 to 86400 |

Silence of the model provider is no pause: a model can think for many minutes before its answer starts, and
within it. The gateway pings a silent HTTP/2 connection to the provider, and a lost connection fails the request
with `upstream_error` or `upstream_timeout`. A provider that keeps its connection alive but never answers holds the
request until `total_timeout_sec`.

[Spec 093](093-model-connections.md#configuration) defines what happens with a wrong value. Dagu also does
not start in these cases, and the error names both keys:

- `max_streams_per_run` is higher than `max_streams`.
- `idle_timeout_sec` is higher than `total_timeout_sec`.

## Failure reasons

Each model request that fails has a reason. The error of the step names the connection and the reason:

```text
connection "openai-team": model_not_allowed: model "gpt-5" is not in allowed_models of connection "openai-team"
```

An `agent.run` attempt also has a [failure kind](091-agent-node.md#failure-kinds), to which `retry_policy`
and `continue_on` can react. The reason decides the kind.

### Refused requests

The gateway or the relay refuses these requests, or ends them. The kind is `error`, except for
`reconnect_required`, whose kind is `auth_required`.

The request is not allowed:

| Reason | HTTP status | Cause |
| --- | --- | --- |
| `relay_unauthorized` | 401 | The relay secret is missing or wrong, or is in the request more than once. |
| `host_not_allowed` | 403 | The request is for another address than the one of the relay. |
| `path_not_allowed` | 404 | The path or a query parameter is not one of the [allowed requests](#allowed-requests). |
| `method_not_allowed` | 405 | The path is allowed, but not with this method. |
| `request_not_allowed` | 400 | The body is compressed, or asks for a [background response](#allowed-requests). |
| `model_not_allowed` | 400 | The model is not one of the allowed models, or the gateway cannot tell for certain which model the request selects. |
| `max_tool_iterations` | 400 | The attempt reached its [limit of turns](091-agent-node.md#limits-on-turns-and-tool-calls). |

The step cannot use the connection:

| Reason | HTTP status | Cause |
| --- | --- | --- |
| `connection_forbidden` | 403 | The step does not use the connection, the run or the step has ended, or a rule of [Identity checks](#identity-checks) forbids the use. |
| `connection_unknown` | 404 | The namespace of the run has no such connection, or it is not a model connection. |
| `protocol_mismatch` | 400 | The step uses the connection with another protocol. |
| `key_missing` | 503 | The connection needs a key and has none. |
| `reconnect_required` | 401 | The model provider rejected the key earlier. The gateway sends nothing until someone rotates the key. |
| `connection_unavailable` | 503 | The gateway cannot read the connection or decrypt its key. |

A limit was reached, or a connection failed:

| Reason | HTTP status | Cause |
| --- | --- | --- |
| `request_too_large` | 413 | The request is over a [limit](#configuration). |
| `response_too_large` | 502 | The answer is over a limit. |
| `too_many_streams` | 503 | Too many requests are open at the same time. |
| `relay_unavailable` | 503 | The worker cannot reach the gateway in the coordinator. |
| `upstream_error` | 502 | The connection to the model provider failed, or the model provider sent a redirect or a compressed answer. |
| `upstream_timeout` | 504 | The request ran into a timeout. |

A CLI can send a request again by itself after `connection_unavailable`, `too_many_streams`,
`relay_unavailable`, `upstream_error` and `upstream_timeout`, because these can pass.

The CLI gets the status and an error in the format of its protocol. The message starts with the reason.
This is the answer to a request with `openai-responses`:

```json
{
  "error": {
    "message": "model_not_allowed: model \"gpt-5\" is not in allowed_models of connection \"openai-team\"",
    "type": "dagu_relay_error",
    "code": "model_not_allowed"
  }
}
```

### Errors of the model provider

The CLI gets an error of the model provider with its own status and text. The attempt gets one of these
reasons:

| Answer of the model provider | Reason | Kind |
| --- | --- | --- |
| 401, or the Gemini error for a key that is not valid | `key_rejected` | `auth_required` |
| 404 to a request that names a model | `model_unknown` | `error` |
| 429 | `rate_limited` | `rate_limited` |
| Any other status of 400 or more | `provider_error` | `error` |

After `key_rejected`, the connection needs a new key
([Spec 093](093-model-connections.md#connection-status)).
