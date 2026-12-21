# Spec 094: Model Gateway

## Status

Partly implemented. The `experimental_connections` switch of
[Spec 107](107-connections.md#status), on by default, turns it off with
connections.

Implemented so far:

- [Local Mode](#local-mode) for `chat.completion`. The process of a local
  run is the gateway, and a chat step sends its requests to it in the
  process, with no relay. The gateway serves the
  [Allowed Requests](#allowed-requests) of `anthropic-messages`,
  `openai-chat`, `openai-responses`, and `gemini-generate-content`, with
  the `background` rule of `POST /responses`, applies
  [Answers](#answers), the
  [Failure Reasons](#failure-reasons) with their kinds, the defaults of
  [Configuration](#configuration) as fixed limits: the stream limits
  count every run of the process together, and each run, a child DAG run
  in the process included, alone. The gateway's timeouts bound a chat
  request, with no shorter timeout of the chat client,
  [Stream, Cancel, and Backpressure](#stream-cancel-and-backpressure),
  and writes the [Audit](#audit) line. A refusal, and an answer that
  gives a reason, write one line to the step's stderr, and the step's
  error names the connection and the reason.
- [The RPC](#the-rpc) for `chat.completion` and for an attempt of a CLI
  with an adapter of Spec 093 [CLIs](093-model-connections.md#clis) in a
  `harness.run` step on a worker. A step on a worker sends each model
  request over its own `RelayModelRequest` stream to the gateway in the coordinator, which runs the
  [Identity Checks](#identity-checks), the checks 1 to 3 again every 10
  seconds while the stream is open, and the same allowed requests,
  answers, limits, masking, and audit line as the local mode. The stream
  limits count the streams of each attempt and of the coordinator. A
  refusal of an identity check writes an audit line too. The check-only
  binding of a model connection names the protocols it serves, so the
  step chooses one with no key and no base URL. The checks 5 and 7 take
  the connection of each attempt of a `harness.run` step, its own, a
  `fallback` entry's, or the `llm.connection` that it takes, in the
  protocol that the CLI of that attempt chooses. When several steps have
  the name, each one must choose that protocol. A run of a namespace
  other than the default namespace is refused, as [Open Items](#open-items)
  states.
- [The Relay](#the-relay) for an attempt of a CLI with an adapter in a
  `harness.run` step: the relay of the attempt, its secret, its checks
  and refusals, and its end with the attempt, in front of the gateway of
  the local mode in a local run, and of the RPC on a worker. An
  `agent.run` step of a CLI with an adapter uses the same relay in a
  local run and on a worker, and the relay of a step whose provider counts
  its turns there enforces its `max_tool_iterations`.
- [Version Check](#version-check): a worker reports the consumer `model`,
  so a DAG that uses a model connection goes only to a worker of this
  release. A worker under a coordinator without the RPC fails such a run
  at admission with `relay_unavailable`, before any request. A child DAG that a worker
  runs in its own process sends its requests with the attempt of the task
  it runs in, and passes the check 4 when that DAG names it as written. A
  worker reports the consumer `model.<cli>` of each CLI with an adapter
  too, so a DAG with an attempt of such a CLI on a model connection goes
  only to a worker that runs that adapter.

Not implemented yet: the `ai.relay` keys of
[Configuration](#configuration). The points that are not
decided are in [Open Items](#open-items).

This spec is the companion of [Spec 093: Model
Connections](093-model-connections.md), which defines the connections, the
step keys, the adapters, and the short rules of
[Model Traffic](093-model-connections.md#model-traffic). It uses
[Spec 107: Connections](107-connections.md) for the broker, binding, and
token delivery to workers, and [Spec 108](108-peer-transport.md) for the
link between a worker and the coordinator.
[Spec 091](091-agent-node.md) defines the steps and the workers that use
the gateway.

## Scope

This spec defines:

- the threat model of the gateway
- where the gateway runs, and the path of a model request
- the relay, the requests the gateway allows, and what it changes in a
  request and in an answer
- the RPC between a worker and the coordinator, and its identity checks
- limits, timeouts, streaming, and cancel
- the failure reasons of the gateway
- the version check of workers, the local mode, and the audit line
- the configuration keys `ai.relay.*`

This spec does not define:

- model connections, their keys, presets, and `allowed_models`, the step
  keys, the adapters, the policy, and the errors of validation and
  admission. See Spec 093.
- connection records, the broker, binding, and token delivery to workers,
  beyond what this spec adds. See Spec 107.
- MCP servers and the MCP gateway of a step. See
  [Spec 095](095-mcp-servers.md) and
  [RFC 026](../rfcs/026-mcp-tools-for-ai-steps.md).
- the kinds and reasons of an `agent.run` attempt. See Spec 091.
- what `agent.run` needs on a worker. See
  [Spec 091](091-agent-node.md#agentrun-on-a-worker).
- the egress proxy and its key injection. See
  [Spec 105](105-egress-proxy.md).

## Goal

- A step uses a model connection, and neither the step nor its worker
  ever holds the key.
- The key reaches only the bound hosts of its connection, and only for the
  API operations of the step's protocol.
- No answer of a provider carries the key back to a step.
- The requests of a step stop when its attempt or its lease ends.

## Terms

A model connection, a protocol, a shared key, an adapter, and a CLI are as
in Spec 093. A worker, a claim token, and a worker certificate are as in
Spec 107 [Workers](107-connections.md#workers) and Spec 108.

The gateway is the part of Dagu that adds the key of a model connection to
a model request, sends the request to the provider, and returns the
answer.

The relay is a small HTTP server in the Dagu process that runs a step. It
listens on `127.0.0.1` for one attempt of one step, and passes each request
to the gateway.

The relay secret is a random value that the relay needs in each request.
The CLI sends it in place of the key.

The provider is the HTTP server at a base URL of the connection.

A local run is a run that one process does without a coordinator.

## Where the Gateway Runs

| Run | Gateway |
| --- | --- |
| A local run | The process of the run |
| A step on a worker | The coordinator. The worker carries each request over [The RPC](#the-rpc) |

A CLI reaches the gateway only through the relay. A `chat.completion` step
runs in the Dagu process and sends its requests to the gateway with no
relay: over the RPC on a worker, and in the process in a local run. Both
get the same checks, limits, masking, and audit line.

For a step on a worker, the gateway runs in the coordinator, not in the
worker or in the egress proxy:

- The worker never holds the key (Spec 091), and a model connection never
  exports it (Spec 093). The MCP gateway of
  [Spec 095](095-mcp-servers.md#on-a-worker) keeps its credentials in the
  coordinator too.
- The coordinator already checks the attempt, the lease, and the claim
  token of a worker for connection tokens (Spec 107). An egress proxy sees
  no run, step, or lease, and not every worker has a proxy.

The cost: the coordinator needs outbound access to each provider, carries
the streams of every worker step ([Limits](#limits-and-timeouts)), and is a
single point of failure for their model requests.

## Threat Model

### Assets

- the key of a model connection or of a shared key, and the parts of its
  URLs past their origin
- the money and the quota of the owner of the key
- the data in the requests and in the answers
- the claim token and the certificate of a worker

### Trust

| Party | Trust |
| --- | --- |
| An admin, and a manager of the namespace | Trusted. They add and rotate keys, as Spec 093 [Credentials](093-model-connections.md#credentials) states |
| The coordinator and the server | Trusted. They hold the keys and use them |
| The Dagu worker process | Trusted for the attempts dispatched to it. It never holds a key |
| The CLI agent and its processes | Not trusted. A prompt, a repository file, or a tool result can control it |
| A worker with a stolen claim token or certificate | Trusted for the attempts that the token or certificate proves, while their leases last |
| The provider | Trusted with the key and with the data of each request |

### Threats and Controls

| Threat | Control | What remains |
| --- | --- | --- |
| The agent reads the key. | The key stays in the gateway. The agent holds only the relay secret. | None. |
| The agent sends the key or data to another host. | The gateway sends a request only to a bound host of the step's connection, with an operation of its protocol. | Data goes to the provider. Tools that the provider runs, such as its MCP connector or web fetch, let a request make the provider call other hosts, outside the network limits of a deployment ([Spec 105](105-egress-proxy.md#deployment)). See [Open Items](#open-items). |
| The agent uses the relay of another step or run. | Each relay has its own secret. The gateway checks the run, the step, and the connection. | None. |
| The agent spends the quota of the key. | A run has a limit of open streams. A request has limits of bytes and time. | The agent can call each allowed operation while the attempt lasts, at the cost of the owner. |
| The agent uses a model outside `allowed_models`. | The gateway reads the model of each request, and refuses a body that can select a model it cannot check: a body that is not a JSON object, repeats a key, or has a key that differs from `model`, `models`, or `fallbacks` only in letter case. | None. |
| A process of the same host calls the relay. | The relay needs the secret in each request, and compares it in constant time. | A process that reads the secret. See Spec 093 [Adapters](093-model-connections.md#contract). |
| A provider echoes the key in an answer of any status. | The gateway masks the key, every JSON-escaped form of it, and the parts of its URLs that can hold a secret, in every answer. An answer with a content encoding other than `identity` fails. | None. |
| A compromised worker asks for a key. | No message of the gateway carries a key. | The worker can send requests on the connections of the attempts dispatched to it. |
| A worker uses a connection that its step does not name. | The coordinator reads the step's connection from the DAG of the attempt. | None. |
| A worker with an ended lease sends requests. | The coordinator checks the lease for each stream, and cancels the streams when it ends. | None. |
| The provider redirects. | A redirect fails the request. | None. |
| The agent changes the protocol with a header or a path. | The gateway builds the request from its own list of paths, methods, queries, and headers. | None. |
| The coordinator is compromised. | Out of scope. It holds the keys. | The keys. |

## The Gateway

### Path of a Request

```text
CLI --HTTP--> relay (127.0.0.1) --stream--> coordinator --HTTPS--> provider
```

1. The CLI sends an HTTP request to the relay, with the relay secret where
   it would send the key.
2. The relay checks the secret, the path, and the method, and opens a
   stream to the coordinator.
3. The coordinator runs the [Identity Checks](#identity-checks), adds the
   key, and calls the provider.
4. The coordinator streams the answer back, and the relay writes it to the
   CLI.

The stream uses the link that the worker already has to the coordinator,
so the gateway adds no port.

In a local run, the relay passes the request to the gateway in its own
process.

### The Relay

- A relay starts for each attempt of a step whose CLI uses a model
  connection, and ends with the attempt. A request that is open then fails.
- It listens on `127.0.0.1` and a random free port.
- It serves the one protocol that the step chose, by Spec 093
  [Choosing the Protocol](093-model-connections.md#choosing-the-protocol).
- The relay secret is 32 random bytes from the system random generator.
  The adapter gives it to the CLI, as Spec 093 Adapters states.
- The relay takes the secret in the header `x-api-key` or
  `x-goog-api-key`, in the header `authorization` with the scheme
  `Bearer`, or in the query parameter `key`. It compares the secret in
  constant time. A wrong or missing secret, and a secret in more than one
  place, get `relay_unauthorized`. It passes none of these on.
- It serves the origin form only. It refuses a request in absolute form, a
  `CONNECT` request, and a `Host` header other than `127.0.0.1:<port>` or
  `localhost:<port>`, with `host_not_allowed`.
- It answers a refusal without reading the rest of the request body, and
  closes the connection after it.
- It gives each answer with a status of 400 or more, an answer of the
  provider included, the header `x-should-retry: false` in place of the
  answer's own, so the CLI does not repeat the request and the step's
  `retry_policy` decides ([Spec 091](091-agent-node.md#failure-kinds)). A
  refusal that [Failure Reasons](#failure-reasons) lets a later request
  pass gets none. A CLI can still send the request again, as Spec 091
  states for that CLI, and under a limit of model turns each repeat counts
  as a turn.
- It copies the body, and caches nothing.
- It reads the token counts that each answer of status 2xx to an
  operation that asks for an answer reports: the `usage` of a Messages,
  chat, or Responses answer or of its stream events, or the
  `usageMetadata` of a Gemini answer or of the last chunk of its stream,
  with the model that the answer names. It keeps at most 4 MiB of an
  answer, or of one line of a stream, to read them; counts past that are
  not read. The step records the counts of each answer as one call to the
  model under the preset of the connection, as Spec 093
  [Runs](093-model-connections.md#runs) states. An answer cut short
  counts what it reported.
- The relay of an `agent.run` attempt with a limit of model turns
  ([Spec 091](091-agent-node.md#the-action), for a CLI whose section
  says that the relay counts its turns) counts each request with the
  secret that asks the model for a turn, by an operation that asks for
  an answer: `messages`, `chat_completions`, `responses`,
  `generate_content`, or
  `stream_generate_content` of [Audit](#audit). It counts it once the
  gateway has accepted its whole body under the limits and timeouts of
  [Limits and Timeouts](#limits-and-timeouts) and before the call to the
  provider. A request that the gateway refuses
  before then counts no turn. The relay refuses each turn after the limit
  with `max_tool_iterations`, so no provider gets it. That refusal stays
  the reason of the attempt.
- Dagu adds `127.0.0.1` and `localhost` to `NO_PROXY` and `no_proxy` of a
  CLI that uses the relay.

### Allowed Requests

The relay and the gateway refuse each request that is not in this list.
The path is the path that the client sends to the relay. It is the path of
the operation in Spec 093 [Terms](093-model-connections.md#terms), since an
adapter gives the CLI the relay address as its base URL.

| Protocol | Method and path | Query |
| --- | --- | --- |
| `anthropic-messages` | `POST /v1/messages` | `beta` only |
| `anthropic-messages` | `POST /v1/messages/count_tokens` | `beta` only |
| `anthropic-messages` | `GET /v1/models`, `GET /v1/models/{id}` | `limit`, `after_id`, `before_id` |
| `openai-chat` | `POST /chat/completions` | None |
| `openai-chat` | `GET /models`, `GET /models/{id}` | None |
| `openai-responses` | `POST /responses` | None |
| `openai-responses` | `GET /models`, `GET /models/{id}` | None |
| `gemini-generate-content` | `POST /v1beta/models/{model}:generateContent` | None |
| `gemini-generate-content` | `POST /v1beta/models/{model}:streamGenerateContent` | `alt` only |
| `gemini-generate-content` | `POST /v1beta/models/{model}:countTokens` | None |

- An `{id}` has at most 200 characters from `A-Za-z0-9._:/-`, and no
  `..`. A `{model}` follows the same rule, with no `/`. The query has at
  most 2048 bytes.
- The gateway appends the path to the protocol's `base_url`. The path
  `/chat/completions` and the base URL `https://api.groq.com/openai/v1`
  give `https://api.groq.com/openai/v1/chat/completions`.
- The gateway sends these request headers, and no other: `content-type`,
  `accept`, `user-agent`, `anthropic-version`, `anthropic-beta`, and
  `openai-beta`. It adds the header of the protocol's `auth` with the key,
  or no such header for a connection with no key, and
  `accept-encoding: identity`. A request with `content-encoding` gets
  `request_not_allowed`.
- A rule below that reads a top-level key of a request body refuses, with
  its own reason, a body that is not a JSON object, whose top-level object
  repeats a key, or that has a key equal to a key the rule reads only when
  letter case is ignored.
- A `POST /responses` body with a top-level `background` other than
  `false` or `null` gets `request_not_allowed`. The provider would keep
  running and billing the response after its stream ends, and a provider
  may read a value that is not a boolean as `true`.
- With a non-empty `allowed_models`, a `POST` body whose top-level `model`
  is not a string in the list, or that has a top-level `models` or
  `fallbacks` field, gets `model_not_allowed`. For a path that names a
  `{model}`, that model is checked in place of the body's, and a body
  with a top-level `model` gets `model_not_allowed` too. A `GET` of the
  models list passes.

### Answers

- The gateway returns the status and the headers of the provider, except
  the hop-by-hop headers, `set-cookie`, and the headers that start with
  `proxy-`. So `retry-after` and the rate limit headers reach the client.
- An answer with a `content-encoding` other than `identity` fails the
  request with `upstream_error`, so the gateway masks the bytes that the
  client reads.
- In every answer, of any status, each copy of the key and of each part of
  the connection's URLs that Spec 093
  [Binding](093-model-connections.md#binding) treats as secret becomes as
  many `*` as it has bytes, in the names and values of the headers and in
  the body. This covers each value as sent, in any letter case, with any
  of its characters percent-encoded once, and in every JSON-escaped form
  of it, such as one with `\/` or `\uXXXX` escapes. The path of a base URL
  or of the models URL past its origin is masked as stored and decoded,
  bare and inside a URL, and also without its leading slash when it has
  more than one segment, except a path that a preset of Spec 093
  [Presets](093-model-connections.md#presets) publishes as the path of
  its default base URL, such as `/v1`: such a path is public for every
  connection, whichever preset it uses. Paths compare without a trailing
  slash. Masking holds back a streamed answer by at most the length of the
  longest masked form less one byte, and an answer that breaks drops the
  bytes it holds back.
- The gateway follows no redirect. An answer with a status 3xx fails the
  request with `upstream_error`.
- The gateway passes the status of every other answer unchanged. It
  records a reason for the attempt that sent the request:
  - 401, and a `gemini-generate-content` error whose `ErrorInfo` reason
    is `API_KEY_INVALID`, which Gemini sends with 400: `key_rejected`.
    The gateway reports the rejected key to the
    broker, and the connection changes status as Spec 093
    [Connection Status](093-model-connections.md#connection-status)
    states. There is no refresh and no retry.
  - 404 to a request that names a model: `model_unknown`.
  - 429: the kind `rate_limited` of Spec 091.
  - Any other status of 400 or more: `provider_error`.
- A connection that is `needs_reconnect`, or whose shared key is
  `invalid`, fails each request at once with `reconnect_required`, as
  Spec 107 states, and the provider gets no request.

### The RPC

The coordinator service has one RPC for the gateway. This sketch shows its
shape. Field numbers are not part of this spec.

```proto
// RelayModelRequest carries one HTTP request of a step and its answer.
rpc RelayModelRequest (stream RelayClientMessage) returns (stream RelayServerMessage);

message RelayClientMessage {
  oneof kind {
    RelayOpen open = 1;     // The first message
    RelayBody body = 2;     // Chunks of the request body
    RelayCancel cancel = 3; // The client went away
  }
}

message RelayOpen {
  string worker_id = 1;
  string attempt_key = 2;    // The attempt whose lease check 2 reads
  string attempt_id = 3;
  string claim_token = 4;    // Empty when the worker certificate proves the dispatch
  string dag_name = 5;
  string step_name = 6;
  string connection = 7;     // The name of the model connection
  string protocol = 8;       // The protocol that the step chose
  string method = 9;
  string path = 10;
  string query = 11;
  repeated RelayHeader headers = 12;
  int64 content_length = 13; // -1 when unknown
}

message RelayHeader {
  string name = 1;
  string value = 2;
}

message RelayBody {
  bytes data = 1; // At most 65536 bytes
  bool end = 2;   // The last chunk of the request body. The coordinator never sets it
}

message RelayCancel {}

message RelayServerMessage {
  oneof kind {
    RelayAccepted accepted = 1; // The checks 1 to 7 passed. It holds the limits
    RelayResponseHead head = 2;
    RelayBody body = 3;
    RelayError error = 4;       // A refusal, or a failed call
    RelayEnd end = 5;           // The last message of a whole answer
  }
}

message RelayAccepted {
  int64 max_request_bytes = 1;
  int64 max_response_bytes = 2;
  int32 idle_timeout_sec = 3;
}

message RelayResponseHead {
  int32 status = 1;
  repeated RelayHeader headers = 2;
}

message RelayError {
  string reason = 1;  // A reason of Failure Reasons
  string message = 2; // No key, no header value
}

message RelayEnd {
  string reason = 1; // The reason that the provider's answer gives the attempt, or empty
}
```

The coordinator reports a refusal of the identity checks 1 to 3 as a gRPC
error with the code `PermissionDenied`, which the relay reports as
`connection_forbidden`. It reports every other refusal as a `RelayError`.
Its message starts with the reason and a colon, as in
`connection_forbidden: the step "fix" does not name the connection`.

An answer that the stream ends without `RelayEnd` was cut short. A failure
after the head of an answer is sent cannot change its status: the relay
closes the client's connection without ending the answer, and the step log
and the audit entry record the reason.

### Identity Checks

The coordinator runs these checks on `RelayOpen`, in this order. The first
failure ends the call.

1. The caller proves the dispatch of the attempt, with the attempt's claim
   token or the worker certificate that accepted it, as Spec 107
   [Workers](107-connections.md#workers) states. A worker on the peer token
   sends the claim token.
2. The lease of the attempt that `attempt_key` names exists, matches
   `worker_id` and `attempt_id`, and is fresh.
3. The attempt has not ended, and the step has not ended by the status
   that the worker reports.
4. `dag_name` names the DAG of the attempt, or a child DAG of it, and
   `step_name` names a step of that DAG that Spec 107
   [Workers](107-connections.md#workers) lets use a connection. Otherwise:
   `connection_forbidden`.
5. The step names the connection, by Spec 093
   [Keys](093-model-connections.md#keys): its `connection`, a `fallback`
   entry's, a model entry's, or the `llm.connection` that it takes. When
   several steps of that DAG have the name, each one names the connection.
   Otherwise: `connection_forbidden`.
6. The connection resolves in the run's namespace, and has the provider
   `model`. Otherwise: `connection_unknown`.
   No base URL of it is local to the coordinator's host, by Spec 093
   [Binding](093-model-connections.md#binding), whatever the worker
   checked before. Otherwise: `connection_forbidden`.
7. The protocol is the one that the step chose for the connection, by
   Spec 093
   [Choosing the Protocol](093-model-connections.md#choosing-the-protocol).
   Otherwise: `protocol_mismatch`.
8. The connection has a key, or the grant `none`. Otherwise:
   `key_missing`.

While a stream is open, the coordinator runs the checks 1 to 3 again every
10 seconds. A refusal of the lease or of the attempt cancels each stream
of the attempt at once; a step with a final status ends its own stream. A
storage error cancels them after 3 failed checks in a row. A request on an ended
lease gets `connection_forbidden`. A stream whose answer has started ends
early instead.

### Limits and Timeouts

The coordinator sets the limits from [Configuration](#configuration), and
sends them to the relay in `RelayAccepted`. The worker has no key for them.
A local run uses the same keys.

- The relay sends the body in chunks of at most 65536 bytes. A receiver
  accepts a message of at most 1 MiB. A larger first message gets the code
  `ResourceExhausted`, which the relay reports as `request_too_large`. A
  larger later message ends the stream. A response message over the limit
  gives `response_too_large`.
- The coordinator reads the whole request body before it calls the
  provider, so that it can send a `content-length`. A `content_length`
  over `max_request_bytes` gives `request_too_large` before the body is
  read, and so does a body that grows past it or past the
  `content_length` that it declared. A body that arrives too slowly gives
  `upstream_timeout`.
- A stream that sends no open message within 10 seconds ends.
- The request headers that the relay forwards have at most
  `max_header_bytes` bytes together. A larger set gives
  `request_too_large`.
- An answer over `max_response_bytes` ends the stream with
  `response_too_large`.
- The coordinator connects to the provider within `connect_timeout_sec`,
  and waits for the answer's head at most `response_header_timeout_sec`. A
  stream that moves no byte for `idle_timeout_sec` ends. A request lives at
  most `total_timeout_sec`. A timeout gives `upstream_timeout`.
- One run has at most `max_streams_per_run` open streams, and the
  coordinator at most `max_streams`. A request over a limit gets
  `too_many_streams`.

### Stream, Cancel, and Backpressure

- An answer can be a stream of server-sent events. The coordinator sends
  each chunk of the provider's body as it arrives, and the relay writes and
  flushes each chunk.
- The gateway has no unbounded buffer. A client that reads slowly makes the
  coordinator read slowly from the provider. The idle timeout ends a
  stream that no one reads.
- A client that closes its connection makes the relay send `RelayCancel`,
  and the coordinator cancels the call to the provider. The end of the
  attempt, the stop of the step, and a lost lease do the same. No call to
  a provider outlives its stream.

### Failure Reasons

A refusal of the relay or of the gateway gets an HTTP status, and a body in
the error format of the protocol. The step log gets one line with the
method, the path, and the reason.

| Protocol | Body of a refusal |
| --- | --- |
| `anthropic-messages` | `{"type":"error","error":{"type":"dagu_relay_error","message":"<reason>: <text>"}}` |
| `openai-chat`, `openai-responses` | `{"error":{"message":"<reason>: <text>","type":"dagu_relay_error","code":"<reason>"}}` |
| `gemini-generate-content` | `{"error":{"code":<status>,"message":"<reason>: <text>","status":"<google.rpc.Code of the status>"}}` |

A refusal has the header `cache-control: no-store`. A refusal with the
status 401 also has `www-authenticate: Bearer realm="dagu"`.

The kind is the kind of an `agent.run` attempt that fails with the reason
([Spec 091](091-agent-node.md)). [Failure
kinds](091-agent-node.md#failure-kinds) of Spec 091 states when the kind and
the reason of these tables replace those that Spec 091 reads from the CLI's
output.

| Reason | Status | Kind | Case |
| --- | --- | --- | --- |
| `relay_unauthorized` | 401 | `error` | The relay secret is missing or wrong, or is in more than one place |
| `host_not_allowed` | 403 | `error` | The `Host` header is not allowed, or the request is in absolute form or is a `CONNECT` |
| `request_not_allowed` | 400 | `error` | The request has a `content-encoding`, asks for a response that outlives its stream, or is a `POST /responses` body that the key rule refuses |
| `path_not_allowed` | 404 | `error` | The path or the query is not in the list of the protocol |
| `method_not_allowed` | 405 | `error` | The method is not in the list of the path |
| `connection_forbidden` | 403 | `error` | The step does not name the connection, or the caller does not hold the attempt or its lease |
| `connection_unknown` | 404 | `error` | The connection does not resolve in the run's namespace, or is not a model connection |
| `protocol_mismatch` | 400 | `error` | The protocol is not the one that the step chose for the connection |
| `key_missing` | 503 | `error` | The connection has no key and the grant `api_key` |
| `reconnect_required` | 401 | `auth_required` | The connection is `needs_reconnect`, or its shared key is `invalid` |
| `model_not_allowed` | 400 | `error` | The request's model is not in `allowed_models`, or the request can select a model the gateway cannot check |
| `request_too_large` | 413 | `error` | The body or the headers are over the limit |
| `response_too_large` | 502 | `error` | The answer is over the limit |
| `too_many_streams` | 503 | `error` | A limit of open streams is reached |
| `connection_unavailable` | 503 | `error` | The process cannot read the connection or decrypt its key |
| `relay_unavailable` | 503 | `error` | The relay cannot reach the gateway |
| `upstream_error` | 502 | `error` | The connection, the TLS, or the protocol to the provider failed, the provider redirected, or its answer has a content encoding other than `identity` |
| `upstream_timeout` | 504 | `error` | A timeout of the gateway ended the call |
| `max_tool_iterations` | 400 | `error` | The relay refused a model turn of an attempt over its limit of model turns |

An answer of the provider passes with its own status and body. It gives
the attempt these reasons, as [Answers](#answers) states:

| Answer | Reason | Kind |
| --- | --- | --- |
| 401, or a Gemini error of `API_KEY_INVALID` | `key_rejected` | `auth_required` |
| 404 to a request that names a model | `model_unknown` | `error` |
| 429 | `rate_limited` | `rate_limited` |
| Any other status of 400 or more | `provider_error` | `error` |

A refusal with a status of 400 or more has the header
`x-should-retry: false`, except `too_many_streams`, `relay_unavailable`,
`connection_unavailable`, `upstream_error`, and `upstream_timeout`. Claude
Code repeats a 401 that lacks this header. See
[Measured with Claude Code](#measured-with-claude-code).

### Version Check

- A worker that serves the gateway reports the
  connection consumer `model` with its polls and heartbeats, beside the
  consumers of Spec 107 [Workers](107-connections.md#workers).
- A DAG uses the consumer `model` when a step of it, or of a local DAG,
  uses a model connection by Spec 093 [Keys](093-model-connections.md#keys).
- Each CLI adapter of Spec 093 has a consumer of its own, `model.<cli>`,
  such as `model.claude`. A worker reports it when it runs that adapter. A
  DAG uses it when an attempt of that CLI uses a model connection.
- The coordinator dispatches such a DAG only to a worker that reports
  each consumer the DAG uses. A run that only other workers match waits
  or fails, saying the matching workers must be upgraded, as Spec 107
  states. A worker of an older release never reports a newer consumer, so
  it never gets such a run.

### Local Mode

- A local run has no coordinator: a run of `dagu start`, `dagu retry`, or
  `dagu restart`, a run that the scheduler starts with no worker, and a run
  of a process with `coordinator.enabled: false`. Its process is the
  gateway, and the audit line has the worker ID `local`.
- The process reads the connection and its key as any consumer of a local
  run does (Spec 107). It runs the checks 4 to 8 of
  [Identity Checks](#identity-checks) against the run it holds. The checks
  1 to 3 do not apply.
- The allowed requests, the answers, the limits, and the audit line are
  the same as on the coordinator. `max_streams` bounds the open streams of
  every run of the process together.
- The gateway reads `allowed_models` from the connection record that the
  run read at its start, so a change applies from the next run.
- A process that cannot read the connection or decrypt its key fails the
  request with `connection_unavailable`.
- The key is in the memory of the process of the run. Spec 093
  [Policy](093-model-connections.md#policy) states what a step that runs as
  the Dagu user can read.

### Audit

The gateway writes one line for each request, also for a request that a
check refuses. A refusal of the checks 1 to 3 gives a line with no run ID.
The line has:

- the run ID, the DAG name, the step name, and the worker ID
- the connection name and its namespace
- the method and the name of the route (`messages`, `count_tokens`,
  `chat_completions`, `responses`, `generate_content`,
  `stream_generate_content`, or `models`), not the raw path
- the HTTP status, or the reason of a refusal
- the bytes of the request and of the answer
- the time to the first byte of the answer (`first_byte_ms`) and the total
  time (`duration_ms`), in milliseconds

The line never has the key, a header value, a body, a URL past its origin,
or a model name. A text field with no value is absent. The numbers are
always present, with 0 when there is no value.

The line is a line of the process log, with the message
"model relay request" and the attribute `action=model_relay_request`. It
does not go to the audit store, which a coordinator often lacks.

A request that the relay refuses itself, with `relay_unauthorized` or
`host_not_allowed`, never reaches the gateway, so it gets no audit line,
only the line of the step log.

### The Egress Proxy

- A CLI with no adapter gets its key from the key injection of the egress
  proxy (Spec 105), not from the gateway. A step with a model connection
  needs no model route in the proxy.
- The proxy keeps serving other traffic, such as the git clone and push of
  a step of the author.
- The gateway calls each provider directly. It reads no proxy variable of
  the environment.

## Configuration

The block `ai` of Spec 093 [Configuration](093-model-connections.md#configuration)
takes these keys. The coordinator and a local process read them. The worker
reads none.

| Key | Type | Default | Range |
| --- | --- | --- | --- |
| `ai.relay.max_request_bytes` | integer | 16777216 | 1024 to 268435456 |
| `ai.relay.max_response_bytes` | integer | 268435456 | 1024 to 1073741824 |
| `ai.relay.max_header_bytes` | integer | 32768 | 1024 to 262144 |
| `ai.relay.max_streams_per_run` | integer | 8 | 1 to 256 |
| `ai.relay.max_streams` | integer | 128 | 1 to 65536 |
| `ai.relay.connect_timeout_sec` | integer | 10 | 1 to 120 |
| `ai.relay.response_header_timeout_sec` | integer | 600 | 1 to 3600 |
| `ai.relay.idle_timeout_sec` | integer | 300 | 1 to 3600 |
| `ai.relay.total_timeout_sec` | integer | 3600 | 1 to 86400 |

- The rules of Spec 093 Configuration for a wrong type, a value out of
  range, and an unknown key apply.
- Each of these pairs stops the process at start, and the error names both
  keys:
  - `max_streams_per_run` above `max_streams`
  - `response_header_timeout_sec` above `total_timeout_sec`
  - `idle_timeout_sec` above `total_timeout_sec`
- With the defaults, the coordinator holds at most 2 GiB of request
  bodies: `max_streams` times `max_request_bytes`.

## Errors

The errors of validation and admission are in Spec 093
[Errors](093-model-connections.md#errors).

A step fails at run time with a reason of
[Failure Reasons](#failure-reasons). The error names the connection and
the reason. An `agent.run` attempt takes the kind that the tables of
Failure Reasons give.

```text
connection "anthropic-main": connection_unavailable: the process cannot decrypt the key
connection "openai-team": model_not_allowed: model "gpt-5" is not in allowed_models
connection "anthropic-main": key_rejected: the provider rejected the key; a manager can rotate it on the Connections page
```

## Examples

### A Relayed Request

A step on a worker names a connection:

```yaml
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Fix the failing test.
```

The CLI sends to its relay:

```http
POST /v1/messages HTTP/1.1
Host: 127.0.0.1:41237
x-api-key: <relay secret>
anthropic-version: 2023-06-01
content-type: application/json

{"model":"claude-sonnet-4-6","max_tokens":1024,"messages":[...]}
```

The coordinator sends the same body to
`https://api.anthropic.com/v1/messages`, with `x-api-key: <the key>`. It
writes this line:

```text
msg="model relay request" action=model_relay_request run_id=0193... dag=fix-bug step=fix worker_id=worker-1 connection=anthropic-main project=default method=POST route=messages status=200 request_bytes=1834 response_bytes=40211 first_byte_ms=512 duration_ms=1873
```

### A Refusal

The CLI calls a path that the protocol does not list:

```http
HTTP/1.1 404 Not Found
content-type: application/json
cache-control: no-store
x-should-retry: false

{"type":"error","error":{"type":"dagu_relay_error","message":"path_not_allowed: POST /v1/files is not an operation of anthropic-messages"}}
```

### A Model Outside `allowed_models`

The connection `openai-team` has `allowed_models: [gpt-5-mini]`. A `codex`
step asks for `gpt-5`:

```http
HTTP/1.1 400 Bad Request
content-type: application/json
cache-control: no-store
x-should-retry: false

{"error":{"message":"model_not_allowed: model \"gpt-5\" is not in allowed_models of connection \"openai-team\"","type":"dagu_relay_error","code":"model_not_allowed"}}
```

The provider gets no request.

## Conformance

`conformance/spec094_ai_gateway` runs a `chat.completion` step that names
a model connection in a local run against a fake provider. It asserts that
the provider gets the key and that no answer, output, log, or file of the
run holds it, that a model outside `allowed_models` fails the step with
`model_not_allowed` and sends no request, and that a 401 fails the step
with `key_rejected` and makes the connection `needs_reconnect`. With
`allowed_models`, a body that repeats `model` or has a key that differs
from it only in letter case fails with `model_not_allowed`. A key echoed
JSON-escaped is masked, an encoded answer and a redirect fail with
`upstream_error`, and one large event and many small ones reach a CLI
step as they arrive, whole and in order. It runs the chat step on a worker with a Dagu
home of its own, and asserts that the provider gets the key through the
coordinator, that the run keeps the masked answer, and that no file of the worker or of the coordinator holds
the key, and that a connection with a loopback base URL fails a run on a
worker before any request. Each change
that implements a part of this spec adds its tests here and updates
[Status](#status).

The tests run the Dagu binary against a fake provider, a local HTTP server
that records each request and serves server-sent events, and a fake CLI
that calls its relay. No test needs an external service. Each test that
holds a key checks that the key is in no answer, output, log, or file of
the worker.

| Section | Planned tests |
| --- | --- |
| Local mode, allowed requests, answers | A `chat.completion` step and a CLI step in a local run. `allowed_models` with a repeated and a case-variant key, a 401 that makes the connection `needs_reconnect`, a 2xx answer that echoes the key as sent and JSON-escaped, an encoded answer, and a redirect |
| The RPC, identity checks | A step on a worker, with a claim token and with a worker certificate. A lost lease cancels the open stream. A stop of the step cancels the provider call |
| Version check | A worker that does not report `model` gets no run that uses a model connection |
| Limits, stream, cancel | Large and many chunks, and each limit of [Configuration](#configuration) |

## Open Items

Each item has a default. The default applies until the owner decides.

| Item | Default |
| --- | --- |
| A step on a worker in a namespace other than the default namespace | Refused. Spec 102 lets v3.0 workers serve every namespace, and neither Spec 102 nor Spec 107 limits connections to the default namespace, so this item closes when the gateway serves every namespace |
| An OpenAI Responses request with `background: true`, which keeps a billed response running after its stream ends | Refused with `request_not_allowed` |
| Whether the gateway refuses a request that asks the provider to run a tool that calls other hosts, such as the MCP connector, web fetch, or web search | Not refused in v1 |
| The path `GET /responses/{id}`, which some OpenAI clients use | Not served |
| One audit line for each request. The volume can be high | One line for each request. No sampling and no count |
| Whether Claude Code needs `count_tokens` and `GET /v1/models` through the gateway | Both served |
| The connection-warming probe `HEAD /api/hello` that the Claude Code documentation says it sends to its base URL | Refused with `path_not_allowed`, as any request outside the list, with its line in the step log |
| A test of the real Claude Code with an API key, before its adapter lands. The measure below used a subscription token, which Spec 093 now forbids | The measure below |
| A proxy between a worker and the coordinator that buffers or cuts a stream | The idle timeout and the cancel. A deployment with such a proxy tests it |
| Which JSON-escaped forms of a secret [Answers](#answers) masks | The forms of a value in a JSON string, and in a JSON string inside another one |
| Which part of a base URL or of the models URL past its origin masking treats as secret | The whole path, unless some preset publishes it as the path of its default base URL, compared without a trailing slash |

### Measured with Claude Code

This section is informative. The author of #3733 ran Claude Code 2.1.311 on
2026-11-04, through an earlier draft of this gateway, with the model
`claude-haiku-4-5` and a subscription OAuth token as the key. The worker
held no key.

| Subject | Fact |
| --- | --- |
| Streaming | The first byte of an answer reached the relay at 435 to 569 ms, and the answer ended at 1.4 to 2.0 s. The CLI got the events as they came |
| The key | A scan of the worker's environment, files, processes, arguments, and logs found no copy in 25 samples. The CLI's environment held only the relay secret |
| A 401 of the provider | The relay passed the status and headers. The CLI sent one request and stopped with "Failed to authenticate. API Error: 401" |
| A 401 of the relay | Without `x-should-retry`, the CLI sent at least 8 requests in 100 s and gave no result. With `x-should-retry: false`, it sent one and stopped |
| A 403 of the relay | The CLI reported an authentication failure with the relay's reason |
| A 404 of the relay | The CLI reported a model error that does not name the cause. The relay's step log line gave the reason |
| A 5xx of the relay | The CLI repeated the request with a wait, and gave no result in 120 s |
