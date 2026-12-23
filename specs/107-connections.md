# Spec 107: Connections

## Status

Partly implemented.

This spec's behavior is on by default. `experimental_connections: false` in
the Dagu configuration turns it off. With the switch
off, no connection endpoint, SSE topic, UI page, `dagu_read`
connection target, starter DAG in `dagu example`, or getting started item
exists; stored
records stay untouched; DAGs that declare connections still load, and a run
of one fails before its first step, saying connections are not enabled.
`dagu connection` stays in the CLI help, and its subcommands fail, saying
the server does not serve connections.

Behavior lands in parts. Each part that implements a
section of this spec updates this status, adds conformance tests for what
the binary shows, and updates the spec that owns the step or setting it
changes (Specs 044, 045, 069, 073, and 098).

Implemented so far:

- [Declared Connections](#declared-connections) for `mcp.call`'s
  `connection` and `server`, `http.request`'s `connection` with the
  origins of its literal URLs, `secrets` entries with
  `provider: connection`, and the model connections of `chat.completion`
  and `harness.run`, as the Status of
  [Spec 093](093-model-connections.md#status) states.
- The `connection` secret provider
  ([Rules per Consumer](#rules-per-consumer)), on a local run and on a run
  on a worker. Its `options.service` must name one of the connection's
  services.
- [Admission Checks](#admission-checks) on a local run from the CLI or
  the embedded engine, and on a run on a worker, including the embedded
  engine's worker, through the check-only request.
- [Workers](#workers): the coordinator answers token, check-only, and
  rejected-token requests only from the worker an attempt was dispatched
  to, and dispatches a DAG that declares connections only to workers that
  run each connection consumer it uses.
- [Using a Connection](#using-a-connection),
  [Confirmation Requests](#confirmation-requests), and [Masking](#masking)
  for `mcp.call`, in a local run and on a worker, with its
  [Run Records](#run-records), shown on the run page, also on the parent
  `call` or `parallel` step of a sub-DAG run that they failed. The
  `confirmation_required` error names Try it on the connection's page,
  `dagu connection call`, asking the provider's admin to change the
  confirmation rules, and `http.request` with a token from a
  `provider: connection` secret.
- Try it in the [REST API](#rest-api) and the [CLI](#cli):
  `POST .../tools/{tool}/call` and `POST .../calls/{id}/confirmation`,
  with their [Permissions](#permissions) and [Audit](#audit), and
  `dagu connection call`, with the bounds that REST API states. The
  connection page's Tools panel builds a form from each tool's input
  schema, offers Try it to a developer of the workspace, asks before a
  tool that is not read-only, shows the server's confirmation form, offers
  to call again after `call_not_found`, and copies the tool as an
  `mcp.call` step.
- `http.request` with `connection`
  ([Rules per Consumer](#rules-per-consumer), [Binding](#binding)), in a
  local run and on a worker, with its [Run Records](#run-records) and
  [Masking](#masking). An `mcp` connection fails the step before any
  request, without getting a token.
- `mail_accounts.<address>.connection`
  ([Declared Connections](#declared-connections),
  [Checks at Use](#checks-at-use), [Binding](#binding),
  [Rejected Tokens](#rejected-tokens)), in a local run and on a worker.
  It takes a connection of any provider but `mcp`, keeps the account's
  `imap` and `smtp` blocks, whose hosts must be bound hosts, and checks no
  address against the account. With the switch off, a step that uses the
  account fails, not the run. A step
  whose `with.mailbox` is a reference records no connection in its node
  status, and its logs mask the token and the Google token patterns only
  when the run has a secret. No mail step prints the token, and its errors
  show none.
- A DAG's or base config's `smtp.connection`, for `mail.send` without
  `with.mailbox` and for the DAG's `mail_on` notifications, with the same
  rules. `smtp` keeps its `host`, which must be a bound host, and needs
  `username`; `port` defaults to 587, signing in over TLS on 465 and
  STARTTLS on any other. A notification resolves the
  connection when it is sent and records nothing in node status.
- [The Notification Connection](#the-notification-connection) in the
  [REST API](#rest-api): `/notification-settings/connection` creates on an
  `oauth2` app, reads, and removes it, its `authorization` paths connect
  and reconnect it, and its `token` path fetches a `client_credentials`
  token again, for whoever may change the notification settings (`admin`
  for `client_credentials`). The settings' SMTP block takes `connection: true`, which
  takes no password or `oauth`, keeps `host` and `port`, the host a
  bound host, and needs `username`. Notifications sign in through it as
  a DAG's `smtp.connection` does, from a broker that keeps its tokens.
  Its events reach the global routes' channels except email, name the
  notification settings page, and mark the connection as the notification
  connection.
  `GET /connection-attention` reports it as `notificationConnection`.
  The notification settings page creates it on an `oauth2` app, connects,
  reconnects, or, for an admin, fetches its token, removes it, naming the
  settings, and shows its status, which it reads again when the attention
  stream changes. It shows while the settings use the connection or one
  exists. The Notifications navigation item carries its badge. `dagu
  connection --notifications` comes later.
- The [Connect Flow](#connect-flow) for `google` inside the server: the
  authorization request, the server callback, confirmation, the
  [checks after consent](#checks-after-consent), and the
  [consent errors](#consent-errors), in server callback, loopback, and
  paste modes.
- [Localhost Callbacks](#localhost-callbacks), for `web` apps that the
  API or a registration through RFC 7591 creates, with `callback_uri` in
  the API's apps.
- [REST API](#rest-api): `/connection-providers`, `/oauth-apps`,
  `/connections`, `/connections/{name}/authorization` with its complete,
  confirm, and cancel, `POST /connections/{name}/test`, and
  `GET /connections/{name}/tools`, with their
  [Permissions](#permissions) and [Audit](#audit), the audit of
  revocations, and [Deleting a Namespace](#deleting-a-namespace) for a
  workspace, which also cannot be renamed while it owns connections. The
  API takes apps of every provider, and creates a connection for the
  `authorization_code` grant, or for `client_credentials` on an `oauth2`
  app. A server callback connect confirmed at once is audited only at its
  start, since the callback has no Dagu user.
- [CLI](#cli): `dagu connection providers`, `add google`, `add oauth2`,
  `add mcp`, `list`, `show`, `test`, `reconnect`, `remove`, `tools`,
  `call`, and `apps list` and `apps remove`, without `--notifications`,
  through a remote context or this host's server.
- [Import](#import) of a refresh token into an `oauth2` connection, in
  `POST /connections/{name}/import` and `dagu connection import --app`,
  on an existing `oauth2` app; no client file registers an app yet.
  Imports are serialized per process, so two replicas that import one
  token at the same moment can both succeed. The editor warns on each
  mail `oauth` block in the first YAML document of the DAG, in
  `mail_accounts` and `smtp`: a `google_refresh` or `microsoft_refresh`
  block points to the import and `connection:`. For a `provider: google`
  mail account, which uses the Gmail API, the import fits only a token
  that holds the `https://mail.google.com/` scope IMAP needs. A
  `microsoft` block points to an `oauth2` connection with the
  `client_credentials` grant. An `smtp` hint without `host` also names
  the host that the block implied, which `smtp` with `connection` needs. A
  `google_service_account` block, which no connection replaces, a
  base config's blocks, and a local sub-DAG's blocks get no warning. The
  blocks keep working.
- The `mcp` provider ([Any MCP Server](#any-mcp-server)) in the API and
  the CLI: `POST /connections` with `resource` runs discovery and picks
  or registers the client, or uses the kind that `client` names, the
  connect flow sends `resource` and checks `iss` (RFC 9207), refreshes
  send `resource` too, and admission refuses a `server` beside an `mcp`
  connection. `GET /oauth/client-metadata.json` serves the Client ID
  Metadata Document. The UI's Any MCP server tile creates the connection
  from its URL, with the client kind, scopes, or an `mcp` app in advanced
  settings, and offers DCR when the authorization server refuses a CIMD
  client. The connection page shows the URL and client kind read-only.
- The `oauth2` provider ([Providers](#providers)) in the API and the CLI:
  apps with endpoints and `pkce`, connections with the authorization code
  grant in every redirect mode, and `client_credentials` connections,
  whose token the broker fetches again at expiry. The UI's Custom OAuth2
  tile registers or picks an app and creates a connection of either
  grant, signing in through server callback or paste mode; loopback needs
  the CLI's listener. The connection page changes its scopes and bound
  hosts. A `device_code` connection on a `public` client with a device
  URL signs in through [Device Code](#device-code) in the API, the CLI,
  and the UI: the Custom OAuth2 tile registers a public client and offers
  the grant, and Connect and Reconnect show the user code. An app's
  `authorization_params` ([OAuth App](#oauth-app)) in the API, the CLI's
  `--auth-param`, and the Custom OAuth2 app form.
- Provider traits ([Providers](#providers)), with every provider in
  `GET /connection-providers` and the gallery drawn from it.
- The provider `model` with the grants `api_key` and `none`, in the API,
  the CLI's `add model` and `rotate`, admission, the broker, and the model
  gateway of a local run and, in the coordinator, of a run on a worker,
  as the Status of
  [Spec 093](093-model-connections.md#status) states, and in
  `GET /connection-providers` with its presets.
- The grant `static` of the provider `mcp` in the API, with its
  admission, its tool catalog, a checked listing of
  [Tool Catalog](#tool-catalog), and Try it, as the Status of
  [Spec 095](095-mcp-servers.md#status) states.
- [MCP Read Targets](#mcp-read-targets), and `GET /connection-templates`
  with one `mcp.call` starter DAG for any connection, shown in the connect
  dialog's last step and by `dagu example`, whose shell completion names
  it. The getting started list
  offers "Connect an account", done once the workspace has a connection
  that signed in, read from the count the navigation badge uses.
  `GET /connections` takes `page` and `perPage`.
- [Events](#events), recorded by the server, a local run, or the
  coordinator, whichever made the change, and written to the
  [Audit](#audit) log. Notification routes offer both types, and new
  routes in the UI select them. The Reconnect URL is
  `<public URL>/connections/<name>?workspace=<workspace>`, and
  `<public URL>/connections/<name>?namespace=<namespace>` while namespaces are
  on, where the CLI command it offers without a public URL takes
  `--namespace` in place of `--workspace`. A channel that
  receives `connection.needs_attention` skips the failure message of a run
  that a broken connection failed. An admin's change of an `invalid` app's
  client ID or secret, which returns it to `ok`, records
  `connection.restored`.
- The Connections navigation badge, for connections that need
  reconnecting and for connected ones whose reported refresh token expiry
  is within two days. The Connections page and the connection page show
  the time left until that expiry.
- The DAG editor ([User Interface](#user-interface)): for a DAG of this
  server, not of a remote node, `connection` completes the names of the
  connections of the workspace the draft names that fit the field,
  every one in `mcp.call` and all but `mcp` ones in `http.request`, mail
  accounts, and `smtp`, and an `mcp.call`'s `server`, `tool`, and
  `arguments` keys complete from its connection's tools. Each list is
  read once per editor session. Validation reports the admission checks,
  connections the workspace lacks, and an `mcp` connection in
  `http.request`, a mail account, or `smtp`, as warnings that block no
  save. It does not yet warn on an app with `agent` set.

The rules of this spec for `mcp_servers` of a `chat.completion` step, and
of an `agent.run` and a `harness.run` step of `claude`, are implemented as
far as [Spec 095](095-mcp-servers.md#status) states, in a local run and on
a worker: their connections are declared and admitted, the MCP gateway
reads its own catalog of an OAuth connection
([Tool Catalog](#tool-catalog)), the coordinator answers a connection that
a DAG names only in `mcp_servers` to a check-only request alone
([Workers](#workers)), and a worker reports the consumers `mcp_servers`
and `mcp_servers.claude`. The node status of such a step records the
connections of its `mcp_servers` with the masked account, and its inline
entries by name, with the outcome of the last call, and the counts of calls and refused calls, which the REST
API returns, and a start that fails on one of its connections counts for
the failure cause of its run ([Run Records](#run-records)). Not implemented yet: the
consumers `mcp_servers.<cli>` of other CLIs.

Google documents that revoking a token ends the account's grant to every
client of the project, so [Token Cleanup](#token-cleanup) leaves Google's
unused tokens unrevoked, and [Remove](#remove) revokes a Google refresh
token at `https://oauth2.googleapis.com/revoke`. A token that Google
answers with `invalid_token` is already unusable and counts as revoked.

A DAG that names no connection behaves as it does without this spec, with
these exceptions:

- An `mcp.call` that receives HTTP 429 fails with kind `rate_limited`, not
  `transport`, whether or not it uses a connection. A DAG that branches on
  `transport` to catch rate limits must also check `rate_limited`.
- The stdout and stderr logs of every step of a run with at least one
  secret mask text that matches a Google token pattern. See
  [Masking](#masking).

An `mcp.call` without a connection advertises no elicitation capability, as
Spec 098 states.

## Scope

This spec covers:

- the records of OAuth apps, connections, token state, and tool catalogs,
  and their fields
- connection names, and which namespace owns a connection
- the notification connection, which belongs to no namespace
- providers and service presets, and how a connection's scopes and bound
  hosts are derived
- the connect flow: sessions, callbacks, confirmation, redirect modes,
  checks after consent, reconnect, import, and remove
- the token broker's guarantees, refresh results, and token delivery to
  workers
- the binding: which hosts receive a token, and over what transport
- declared connections, run admission checks, checks at use, run records,
  and masking
- the rules every step that uses a connection follows, and confirmation
  requests
- the `connection.*` events and how they reach notification channels
- the REST paths and CLI commands that manage connections
- permissions and audit
- failure behavior

This spec does not define:

- the fields of `mcp.call`, `http.request`, mail accounts, `smtp`, and the
  `connection` secret provider. Specs 098, 045, 044, 073, and 069 define
  them. This spec defines only the connection rules those fields follow.
- the MCP gateway of RFC 026, its steps, and its requests from a worker
  to the coordinator. See [Spec 095](095-mcp-servers.md#mcp-gateway).
- the wizard's pages and wording beyond the contracts in
  [User Interface](#user-interface)
- namespaces themselves, and the v3.0 migration beyond connections (Spec 102)
- users, authentication methods, and what each role may do outside
  connections
- a Dagu-hosted OAuth app, connections that Dagu Cloud keeps, personal
  connections, sharing a connection across namespaces, MCP sampling and
  URL-mode elicitation, inbound OAuth for Dagu's own MCP server, and
  creating Google Cloud projects or OAuth clients

## Goal

A user connects an account once, from the UI, the CLI, or the API, and
consents in a browser. Steps, mail accounts, and email notifications then
refer to the connection by name. YAML never holds a secret.

Dagu stores the tokens encrypted, refreshes a token once on a host however
many runs reach its expiry together, saves a rotated refresh token,
and sends a token only to the hosts the connection is bound to. An expired
or revoked sign-in is reported once per channel, names the connection, and
offers Reconnect. Connections work in one process, behind several frontend
replicas, and for runs on workers that share no filesystem with the server.

## Decisions

| ID | Closed | Decision |
| --- | --- | --- |
| G1 | 2026-11-26 | `mcp.call` declines a server's confirmation request at once and fails with kind `confirmation_required`. Holding the call open for a person's answer is a future enhancement. See [Confirmation Requests](#confirmation-requests). |
| G2 | 2026-11-26 | The notification connection is managed by whoever may change the notification settings. See [Ownership](#ownership) and [Permissions](#permissions). |

## Related Specs

- [RFC 025: Connections](../rfcs/025-connections.md) gives the design and
  its reasons.
- [RFC 026: MCP Tools for AI Steps](../rfcs/026-mcp-tools-for-ai-steps.md)
  adds AI steps that use connections.
- MCP read tool: [Spec 021](021-mcp-read-tool.md)
- Mail send: [Spec 044](044-mail-send.md)
- HTTP request: [Spec 045](045-http-request.md)
- Secrets providers: [Spec 069](069-secrets-providers.md)
- Mailbox actions: [Spec 073](073-mailbox-actions.md)
- MCP call: [Spec 098](098-mcp-call.md)
- Namespaces: [Spec 102](102-namespaces.md)
- Identity connections:
  [Spec 116](116-workload-identity.md#identity-connections)

## Terms

`<data_dir>` is `paths.data_dir`.

A namespace is the boundary that owns connections. Before v3.0 that is
a workspace, and the `.global` workspace serves DAGs without a `workspace`
label. From v3.0, and while `experimental_namespaces` is on before it, it
is a namespace of Spec 102, and the default namespace holds the
connections that `.global` held.

An OAuth app, or app, is a client registration at a provider that several
connections share.

A connection is one authorized account at a provider, used by name. It is
stored as a metadata record and a token state record.

The notification connection is the one connection that the notification
SMTP settings own. It belongs to no namespace.

A grant is the authorization a provider issues to one connect: its refresh
token, or, for client credentials, the app's secret.

A resource is a server that accepts a connection's access tokens. A Google
or `mcp` connection has one.

A connection's bound hosts are the hosts that may receive its access
tokens: its presets' hosts plus the hosts it adds. Its binding is its
provider, services, bound hosts, resource URL, and whether it allows token
export. A binding holds no secret.

A session is a connect or reconnect in progress. Its starter is the user
who started it.

The broker is the part of Dagu that hands out access tokens. A host is one
machine. A local process is a process that has `<data_dir>` and the
encryption key: the server, the scheduler, a local run, or a coordinator.
A worker has neither.

## Behavior

### Records

#### Storage

- Dagu keeps four collections under `<data_dir>`: `oauth-apps/`,
  `connections/`, `connection-tokens/`, and `connection-catalogs/`.
- Each collection directory is created with mode `0700`, readable only by
  the Dagu user.
- Client secrets, the API keys and static credentials of Specs 093 and
  095, refresh tokens, access tokens, and a session's tokens are stored
  only encrypted, with the server's key:
  `DAGU_ENCRYPTION_KEY`, or `auth/encryption_key` in `<data_dir>`.
- No record of this spec is stored in the secret store.
- While namespaces are off, every connection is in these collections, keyed
  by its workspace and name. While namespaces are on, a namespace's
  connections, their token state, and their catalogs are in
  `connections/`, `connection-tokens/`, and `connection-catalogs/` of its
  `settings/` directory, keyed by name, as [v3.0](#v30) describes. The
  OAuth apps and the notification connection stay in `<data_dir>`.

#### OAuth App

| Field | Values and rules |
| --- | --- |
| `id` | Assigned on create. Never changes |
| `name` | Shown in pickers |
| `provider` | `google`, `oauth2`, `mcp`, or `model`. A `model` app is a shared key of [Spec 093](093-model-connections.md#shared-keys) |
| `kind` | `byo`: a client the user registered. `cimd`: this server's Client ID Metadata Document. `dcr`: a client Dagu registered through RFC 7591. `hosted` is reserved and refused |
| `client_id` | Required, except for a `model` app |
| `client_secret` | Encrypted. Optional for a `public` client |
| `client_type` | `web`, `desktop`, or `public`. Decides the grants and redirect modes that work |
| `callback_uri` | `web` only: the localhost server callback, in full, that the client was registered with on a server without a public URL. See [Localhost Callbacks](#localhost-callbacks) |
| `agent` | True when the user attests that the client has Google's "Use this client for an AI-powered agent" set |
| `endpoints` | `oauth2` and `mcp` only: the authorize, token, revoke, and device URLs |
| `pkce` | `oauth2` only. On by default. An admin may turn it off for a provider that rejects PKCE |
| `authorization_params` | `oauth2` only, optional: names and values that every authorization request of the app carries, such as `access_type=offline`. At most 16; a name has 1 to 64 bytes without spaces, control characters, `=`, or `&`, and a value 1 to 512 bytes without control characters. A name that the request sets or that guards the sign-in is refused in any case: `response_type`, `response_mode`, `client_id`, `client_secret`, `client_assertion`, `client_assertion_type`, `redirect_uri`, `scope`, `state`, `code`, `code_challenge`, `code_challenge_method`, `code_verifier`, `grant_type`, `request`, and `request_uri`; so is a name that holds a credential, by the rule for an endpoint URL's query. `resource` is allowed, since an `oauth2` request never sets it. When an authorize URL is set, on create or in a change of it, its query may not name `response_type`, `client_id`, `redirect_uri`, `scope`, `state`, `code_challenge`, or `code_challenge_method`, which the request sets itself; a stored URL is never refused for it. Not secret, since the app, its audit entry, and every sign-in link show them. The device code and client credentials grants send none of them |
| `token_auth` | `oauth2` and `mcp` only: how a client with a secret sends it to the token and revoke endpoints, `client_secret_basic` (the default) or `client_secret_post` (RFC 7591). The code exchange, refreshes, client credentials, and revocations all send it that way, with no retry the other way |
| `status` | `ok` or `invalid` |
| `status_reason` | The provider's error code and text when `invalid`, without secrets |

- A new app has `status: ok`.
- Only the broker sets `invalid`, as [Refresh Results](#refresh-results)
  states. Only an admin's change to `client_id`, `client_secret`,
  `token_auth`, or the token URL sets it back to `ok`. A `model` app
  follows the 401 and rotation rules of
  [Spec 093](093-model-connections.md#connection-status) instead.
- An app that a connection uses cannot be deleted.
- A `dcr` app belongs to the one connection that registered it. It is
  created and deleted with that connection, and no other connection may use
  it.
- A server has at most one `cimd` app per authorization server, since an
  app holds its server's endpoints. Every `cimd` app has the same client
  ID, the document's URL, and holds no secret.

#### Connection Metadata

| Field | Values and rules |
| --- | --- |
| `name` | See [Names](#names) |
| `namespace` | The owning namespace. Empty for the notification connection |
| `provider` | The app's provider. A connection with no app names its own: `model`, `mcp`, `github`, or an identity provider of [Spec 116](116-workload-identity.md#identity-connections) |
| `app` | The app's `id`. Empty for an `api_key` connection with its own key, for the grants `static`, `none`, and `workload_identity`, and for `github` |
| `grant` | `authorization_code`, `device_code`, or `client_credentials`. [Spec 093](093-model-connections.md#credentials) adds `api_key` and `none`, [Spec 095](095-mcp-servers.md#static-credentials) adds `static`, and [Spec 116](116-workload-identity.md#identity-connections) adds `workload_identity` |
| `services` | Presets, such as `gmail`, each with `read` or `write` |
| `scopes` | Scopes added beyond the presets' scopes. The presets' own scopes are not stored |
| `bound_hosts` | Hosts added beyond the presets' hosts. Required for `oauth2` |
| `resource` | `mcp` only: the server's canonical URL (RFC 8707) |
| `allow_token_export` | Off by default. Set only by an admin |
| `holder` | `local`, or `cloud` for `github`, whose tokens Dagu Cloud hands out. `cloud` is refused for every other provider |
| `cloud_account` | `github` only, and required there: the numeric ID of the GitHub account in Dagu Cloud |

- A metadata change by a person never changes token state, except a
  change of a `client_credentials` connection's scopes, as
  [Providers](#providers) states, and a URL change that Specs 093 and 095
  pair with a new credential.
  A token refresh never changes metadata.

#### Token State

| Field | Values and rules |
| --- | --- |
| `refresh_token` | Encrypted. Absent for `client_credentials` |
| `access_tokens` | Per resource: one encrypted access token and its expiry |
| `refresh_token_expires_at` | Only when the provider reports it |
| `granted_scopes` | The scopes the provider granted. May be fewer than requested |
| `account` | The account's display name, such as an email address. Shown to people |
| `account_id` | The provider's immutable account ID, such as Google's `sub` |
| `status` | `pending`, `connected`, or `needs_reconnect`. See [Status Transitions](#status-transitions) |
| `status_reason` | The provider's error code and text, without secrets |
| `generation` | Starts at 0. Increases by 1 on each confirm, on an import, and on each successful token fetch without a session: at a create or a reconnect. Also on the discard that a change of a `client_credentials` connection's scopes makes, even when the fetch that follows fails |
| `session` | The session in progress, if any. See [Sessions](#sessions) |
| `confirmed_session` | The ID of the last confirmed session, so that its handle reads `connected` after the confirm clears the session |
| `refreshed_at` | Time of the last successful refresh |
| `import_hash` | Only for an imported connection: a hash of the refresh token the import was given. See [Import](#import) |

- Only the connect flow and the broker write token state.
- `account` and `account_id` are written only with tokens, in the same
  write: by a confirm, from the session; by an import, from the provider;
  and by a `client_credentials` token fetch, at create or reconnect. A
  refresh never changes them.
- A connection's account is compared with a session's, or with another
  connection's, by `account_id`, never by `account`. An expected account is
  compared with the email the provider vouches for, as
  [Confirmation](#confirmation) states.
- Creating a connection replaces any token state and tool catalogs left
  under its name, so a new connection never has an earlier connection's
  tokens and never reads its catalogs.
- The broker never creates a token state record.

#### Status Transitions

| From | To | When |
| --- | --- | --- |
| none | `pending` | The connection is created. It has no tokens |
| none | `connected` | An import succeeds, as [Import](#import) states. `generation` is 1 |
| `pending` | `connected` | A session is confirmed, for `authorization_code` and `device_code`. For `client_credentials`, the first token fetch succeeds |
| `connected` | `connected` | A reconnect is confirmed, or its token fetch succeeds for a grant without a refresh token. `generation` increases |
| `connected` | `needs_reconnect` | A refresh fails with `invalid_grant`, as [Refresh Results](#refresh-results) states |
| `needs_reconnect` | `connected` | A reconnect is confirmed |

- No other transition exists, except those that Spec 093 and Spec 095 add
  for the grants `api_key`, `static`, and `none`. Remove deletes the
  records and tool catalogs in any status.
- A connection whose token state is missing or cannot be decoded or
  decrypted has no status of its own. The API shows it as `broken`, as
  [REST API](#rest-api) states.
- A `client_credentials` connection fetches a token when it is created,
  with no session. When the fetch fails, the connection stays `pending`
  with the provider's error in `status_reason`. A reconnect of such a
  connection repeats the fetch. A failed fetch on reconnect changes no
  status.
- A `device_code` connect runs a session and needs the starter's confirm,
  as the other modes do.
- A grant without a refresh token never becomes `needs_reconnect`, except
  `api_key` and `static`, whose stored credential a provider can reject.
  A rotation of the credential clears it, as Specs 093 and 095 state.
- A step that uses a `pending` connection fails at once, without calling
  the provider, with `reconnect_required` and a reason saying the
  connection was never connected.

#### Tool Catalog

- For each connection and MCP service, a catalog holds the tools the
  service lists: each tool's name, description, input schema,
  annotations, and hash, and the time of the listing. It holds no secret.
- The UI, the editor, the API, and AI steps read tools from the catalog.
- A reader takes a catalog up to 10 minutes old. A reader that finds the
  catalog older, or missing, lists the service again with `tools/list`.
- On one host, at most one listing of a catalog runs at a time. Readers that
  arrive during a listing wait for it and read its result.
- A failed listing returns the provider's error to the reader and keeps the
  previous catalog. For 30 seconds, the error answers the readers of the
  listing's process without a new listing. A reader in another process
  that waited for the listing finds no new catalog and lists again, one
  process at a time.
- A listing fails, and keeps the previous catalog, when the service lists
  more than 1,000 tools or 1,000 pages, or describes one tool in more than
  64 KiB.
- A listing follows [Binding](#binding): it sends the token only over
  HTTPS to a bound host, and follows a redirect only to HTTPS on the same
  host and port. A 401 and a 403 are handled as
  [Rejected Tokens](#rejected-tokens) states.
- A static connection has one catalog, which all its readers share, the
  MCP gateway of [Spec 095](095-mcp-servers.md#mcp-gateway) included.
- An OAuth connection that the MCP gateway uses has a second catalog,
  the gateway's own, beside the one that the other readers share. Only a
  listing of the gateway writes it, and the gateway reads no other
  catalog of an OAuth connection, such as one that a
  [service probe](#checks-after-consent) saved before its session was
  confirmed. The other readers never read or replace it.
- Each catalog follows the rules above: it is taken up to 10 minutes old,
  is listed once at a time on a host, and keeps a failed listing's error
  for 30 seconds.
- A checked listing is a listing of a static connection's catalog or of
  the gateway's own catalog. It sends its requests only to `resource`
  itself, over HTTPS with a verified certificate, follows no redirect,
  and uses no proxy of the environment. The other listings keep the
  redirect rule of [Binding](#binding) above.
- A checked listing reads each answer to `initialize` and `tools/list`,
  server-sent events included, up to 8 MiB and 30 seconds before
  decoding it, takes at most 2 minutes in all, and assembles at most
  8 MiB of catalog, tool names included, across its pages. A listing over
  a size or count limit, these or those above, fails with
  `catalog_too_large`, and a listing that runs out of time with
  `upstream_unavailable`. Bytes that the server sends outside
  an answer to a request never reach a log.
- A checked listing removes the stored values from what it saves, and
  fails with `catalog_unsafe` where it cannot, as Spec 095
  [Credentials](095-mcp-servers.md#credentials) states.
- A checked listing records the connection and its credential
  `generation`. It is saved only when both are still the stored ones at
  the write, and its reader gets only what was saved. Otherwise nothing is
  saved, and the reader and each reader that waited for the listing fail
  with `connection_changed`. A catalog of another connection or
  generation reads as missing.

### Names

- A connection name matches `^[a-z0-9][a-z0-9-]{0,62}$`: 1 to 63
  lowercase ASCII letters, digits, and hyphens, starting with a letter or
  digit, so a name is never read as a CLI flag.
- A name is unique in its namespace. Two namespaces may each have a connection
  of the same name.
- A name never changes.

| Name | Valid | Reason |
| --- | --- | --- |
| `work-google` | yes | |
| `ops-mail-2` | yes | |
| `2fa-backup` | yes | |
| `-ops` | no | starts with `-` |
| `Work-Google` | no | uppercase |
| `work_google` | no | `_` is not allowed |
| `work.google` | no | `.` is not allowed |
| 64 letters | no | longer than 63 characters |

### Ownership

- A connection belongs to exactly one namespace, or is the notification
  connection.
- A name in a DAG resolves to its run's namespace's connection of that name,
  and to nothing else.
- A `.global` connection serves only DAGs without a `workspace` label. It
  is not a fallback for any other workspace, unlike a `.global` secret.
- While namespaces are on, a run uses its namespace's connections, locally and
  on a worker, and a DAG's `workspace` label chooses none. `.global` is no
  owner: its connections are the default namespace's.
- A connection is never shared or copied between namespaces. A namespace that
  needs an account another namespace connected connects it again, with its
  own consent and refresh token. A reconnect or removal in one namespace
  leaves the other working.
- Client credentials connections are added only by admins, in any
  namespace. Their secret stays in the app, so connections in several
  namespaces can share one, and rotating it is one change to the app.
- An `oauth2` client credentials connection acts as the client itself, and
  only an admin changes its scopes or bound hosts.
- OAuth apps are server-wide. A connection in any namespace may use any app
  of its provider, except a `dcr` app of another connection, and a `model`
  app, which only Share of [Spec 093](093-model-connections.md#shared-keys)
  attaches to a namespace.

#### The Notification Connection

- The notification SMTP settings own one connection. It belongs to no
  namespace.
- No DAG can name it. A DAG's `smtp` resolves in its run's namespace, as a
  step does.
- Whoever may change the notification settings manages it: `developer` or
  above before v3.0, and `admin` from v3.0.

#### Deleting a Namespace

- Deleting a namespace that owns connections is refused, and the error names
  them. Removing them first allows the delete.

#### v3.0

- RFC 003's migration moves each workspace's connections, with their token
  state and catalogs, into the `settings/` directory of the namespace made
  from the workspace, and the `.global` connections into the default
  namespace's. It moves them also on a data directory that an earlier start
  with namespaces on migrated, and whether `experimental_connections` is on
  or off.
- The migration's report and its preview list each directory of
  connections that moves.
- The migration copies no connection. Each connection exists once after it,
  and its refresh keeps working.
- The notification connection and the OAuth apps stay server-wide.

### Providers

What sets a provider apart beyond its grants is defined once, as the
provider's traits: its token endpoint, whether its services are
presets, whether each access token serves one resource, whether every
token is bound to the connection's `resource`, whether a refresh sends
scopes, and whether its MCP presets need the agent flag. The token
broker, `mcp.call`, `http.request`, mail, the `connection` secret
provider, and [Admission Checks](#admission-checks) ask a trait for
these. The rules on each provider's records in this table, such as
which apps take endpoints, PKCE, or `token_auth` and which connections
take a `resource`, still name the provider, as do the REST API's checks
of `oauth2` and `mcp` requests and the UI's Google wizard.
`GET /connection-providers` lists every provider in the order the UI
offers them, with `available` false for one this server cannot connect
yet. A response without `available` comes from a server that lists only
the providers it connects.

| Provider | Grants | Rules |
| --- | --- | --- |
| `google` | `authorization_code` | Services are presets. Its MCP presets need an app with `agent` set |
| `oauth2` | `authorization_code`, `device_code`, `client_credentials` | Endpoints, scopes, and `bound_hosts` are required. `device_code` needs a `public` client and the device URL. PKCE is on unless the app's `pkce` turns it off. Each scope is a scope token of RFC 6749, section 3.3. No endpoint URL holds a credential, in its userinfo or its query. A changed scope of a `client_credentials` connection discards its stored access token and granted scopes, increases `generation`, and fetches one for the new scopes, under the connection's lock; every fetch of that grant reads the stored scopes under the lock, so no token of the old scopes stays stored. A refused refresh token sets `needs_reconnect`; a refused `client_credentials` grant is a failure that may pass |
| `mcp` | `authorization_code`, `static` | Discovery and client registration as [Any MCP Server](#any-mcp-server) states. A fixed token or headers as [Spec 095](095-mcp-servers.md#static-credentials) states |
| `model` | `api_key`, `none` | A model API, as [Spec 093](093-model-connections.md) states |
| `aws`, `gcp`, `azure`, `vault`, `oidc` | `workload_identity` | A target that accepts this server's identity tokens, as [Spec 116](116-workload-identity.md#identity-connections) states. The connection has no app and no token state, and only the key `identity` uses it |
| `github` | none | A GitHub account that Dagu Cloud's GitHub App reaches, as [RFC 037](../rfcs/037-github-connections.md) proposes. The connection has no app, grant, scopes, `bound_hosts`, or `resource`, and never allows token export. It serves git sync alone: a DAG that declares it is not admitted, and a process without Dagu Cloud, such as a run or the coordinator, hands out none of its tokens, stored or not. Its one service is the `repos` preset. Each token serves one repository, `owner/name`, and comes from Dagu Cloud for the connection's scopes, with the server's license credentials. A stored token serves only while the scopes it was asked for are the connection's: after a change of the service's access, the next token request asks Dagu Cloud for the new scopes, read from the stored connection under its lock. Dagu Cloud's refusal of the account sets `needs_reconnect`, which the account's reconnect in Dagu Console clears: the next token request still goes to Dagu Cloud, and its token sets `connected`. Another refusal fails the request and keeps the status. `GET /connection-providers` does not list it, and the UI's new connection dialog does not add one: the git sync dialog does, as [Spec 102](102-namespaces.md#git-sync) states |

### Service Presets

A preset names one service of a provider. It gives the service's MCP URL,
REST hosts, and scope sets for `read` and `write`, the same shape for
every provider. Setup that only one provider needs,
such as the Google API IDs to enable, belongs to that provider and is
listed with the preset. Presets are compiled into the binary.
`GET /connection-providers` lists them.

Google presets:

| Service | MCP URL | REST hosts | APIs to enable |
| --- | --- | --- | --- |
| `gmail` | `https://gmailmcp.googleapis.com/mcp/v1` | `gmail.googleapis.com` | `gmail.googleapis.com`, `gmailmcp.googleapis.com` |
| `calendar` | `https://calendarmcp.googleapis.com/mcp/v1` | `www.googleapis.com` | `calendar-json.googleapis.com`, `calendarmcp.googleapis.com` |
| `drive` | `https://drivemcp.googleapis.com/mcp/v1` | `www.googleapis.com` | `drive.googleapis.com`, `drivemcp.googleapis.com` |
| `docs` | `https://docsmcp.googleapis.com/mcp/v1` | `docs.googleapis.com` | `docs.googleapis.com`, `docsmcp.googleapis.com` |
| `sheets` | `https://sheetsmcp.googleapis.com/mcp/v1` | `sheets.googleapis.com` | `sheets.googleapis.com`, `sheetsmcp.googleapis.com` |
| `slides` | `https://slidesmcp.googleapis.com/mcp/v1` | `slides.googleapis.com` | `slides.googleapis.com`, `slidesmcp.googleapis.com` |
| `chat` | `https://chatmcp.googleapis.com/mcp/v1` | `chat.googleapis.com` | `chat.googleapis.com`, `chatmcp.googleapis.com` |
| `people` | `https://people.googleapis.com/mcp/v1` | `people.googleapis.com` | `people.googleapis.com` |
| `search` | `https://workspacemcp.googleapis.com/mcp/v1` | none | `workspacemcp.googleapis.com` |

The GitHub preset:

| Service | REST hosts | `read` | `write` adds |
| --- | --- | --- | --- |
| `repos` | `github.com` | `contents:read` | `contents:write` |

- A preset's hosts are its MCP URL's host and its REST hosts.
- Scope sets follow each product's MCP setup guide, which lists every
  scope its tools use. `read` asks for the scopes that allow no change.
  `write` asks for those and adds the rest. Each scope below is under
  `https://www.googleapis.com/auth/`:

| Service | `read` | `write` adds |
| --- | --- | --- |
| `gmail` | `gmail.readonly` | `gmail.compose`, `gmail.modify` |
| `calendar` | `calendar.calendarlist.readonly`, `calendar.events.freebusy`, `calendar.events.readonly` | `calendar.events` |
| `drive` | `drive.readonly` | `drive.file` |
| `docs` | `drive.readonly`, `documents.readonly` | `drive.file`, `documents` |
| `sheets` | `drive.readonly`, `spreadsheets.readonly` | `drive.file`, `spreadsheets` |
| `slides` | `drive.readonly`, `presentations.readonly` | `drive.file`, `presentations` |
| `chat` | `chat.spaces.readonly`, `chat.memberships.readonly`, `chat.messages.readonly` | `chat.messages.create`, `chat.users.readstate`, `chat.users.spacesettings` |
| `people` | `directory.readonly`, `userinfo.profile`, `contacts.readonly` | none |
| `search` | `gmail.readonly`, `drive.readonly`, `calendar.readonly`, `chat.messages.readonly`, `chat.spaces.readonly`, `chat.memberships.readonly` | none |

- `chat` with `read` cannot read notification settings: Google's
  `get_notification_settings` tool needs `chat.users.spacesettings`, which
  also allows changing them.
- Every Google `authorization_code` connection also asks for `openid` and
  `email`, so Dagu can show the account.
- `people` and `search` are in Google's Workspace Developer Preview. They
  work only for an account in Google's preview program, and the presets
  mark them as preview.

#### Derived Scopes and Hosts

- A connection's requested scopes are its presets' scopes for the chosen
  `read` or `write`, plus its `scopes`. Its bound hosts are its presets'
  hosts, plus its `bound_hosts`, plus the host of its `resource`, as
  `host:port` when the resource URL names a port. Both are
  derived each time they are read.
- A `bound_hosts` entry is a hostname, or `host:port`. It has no scheme,
  path, or wildcard.
- An upgrade that adds a scope to a preset reaches every connection on
  read. The service then shows the missing scope until a reconnect.
- A refresh asks only for granted scopes, so such an upgrade never breaks a
  refresh.

### Connect Flow

The UI, the CLI, and the API run the same connect flow.

```text
starter (UI or CLI)          Dagu server                       provider
   | POST .../authorization    |                                   |
   |-------------------------->| session: waiting                  |
   |<-- authorization URL -----| state = enc{conn, session, PKCE   |
   |                           |   verifier, expiry}               |
   |  browser ------------------------------------------------------>| consent
   |                           |<-- GET /oauth/callback?code&state-|
   |                           |--- exchange code with verifier -->|
   |                           |--- identity, service probes ----->|
   |                           | session: confirm, with account    |
   | GET .../authorization     |                                   |
   |-------------------------->| confirm (account) | failed        |
   | POST .../confirm          |                                   |
   |-------------------------->| tokens live, generation + 1       |
```

#### Sessions

- A session has an ID, its starter, and a stored phase: `waiting`,
  `confirm`, or `failed`. In `confirm` it also holds the account,
  `account_id`, and the new tokens, encrypted.
- In `confirm` a session also holds `probes`, each service's result of the
  [checks after consent](#checks-after-consent), and `duplicates`, the
  names of the connections that the duplicates check found. Its status
  also carries the provider's advice on the refresh token's expiry, when
  the provider reports one. While `waiting`, it holds
  `claimed_at`, the time a callback began to complete it. Other callbacks
  are refused until that claim ends, so one code is exchanged per session.
- A session lives in the connection's token state, so any frontend replica
  serves any request of it.
- Starting a session replaces an earlier one. The earlier session fails.
- A session expires 10 minutes after it starts. An expired session changes
  nothing.
- A session in progress never changes the live tokens. Runs keep using the
  previous tokens until a confirm.

#### Authorization Request

- Every authorization request carries a `state` parameter that holds the
  connection, the session ID, the PKCE verifier, and the expiry, encrypted
  with the server's key.
- Every authorization request uses PKCE with `S256`, except for an
  `oauth2` app whose `pkce` is off. Its `state` then holds no verifier.
- A Google request also sends `access_type=offline` and `prompt=consent`,
  so the provider returns a refresh token on every connect.
- An `oauth2` request also sends the app's `authorization_params`. When
  the app's authorize URL is on `accounts.google.com`, it sends
  `access_type=offline` and `prompt=consent` as well, unless
  `authorization_params` sets them. A name that the authorize URL's own
  query has keeps that value, so each parameter is sent once (RFC 6749,
  section 3.1).
- An `mcp` request also sends `resource` (RFC 8707).

#### Callback

- `GET /oauth/callback` is a public route. It needs no Dagu login, since the
  browser that consents may have none.
- The callback exchanges the code only while the session named in `state`
  is `waiting`, and moves the session to `confirm` in one atomic write. A
  second callback for the same session is refused.
- A callback with a `state` that fails to decrypt, that has expired, or
  that names a session other than the current one is refused, and changes
  nothing.
- The callback page shows no token, and closes the popup that opened it.
- `GET /oauth/callback` completes only a server callback session. A
  loopback or paste session completes only through
  `POST .../authorization/complete` for its own connection.

#### Confirmation

- Only the starter confirms a session. A confirm by another user is refused,
  and the session stays in `confirm`.
- With authentication off, any API caller may confirm.
- A confirm is one atomic write of the token state record. It makes the
  session's tokens live, sets `account` and `account_id` to the session's,
  increases `generation` by 1, sets `status: connected`, and clears the
  session. No reader sees the new tokens with the previous account.
- A session that nobody confirms expires, and the previous tokens stay
  live.
- The starter may name an expected account, an email address, when
  starting. It is compared, without regard to case, with the email that the
  provider vouches for, such as a Google email that Google reports as
  verified. A session whose vouched email matches is confirmed without
  asking.
  Otherwise the starter confirms as usual. The comparison folds the case
  of ASCII letters only.
- A session confirmed without asking shows no checks of its own, and its
  duplicates warning is not shown. Its
  services' results come from `POST .../test`, and its granted scopes from
  the connection.
- The confirmation shows the account.

#### Sign-In by Someone Else

- In server callback mode, the starter may give the authorization URL to
  the account's owner. The owner consents in their own browser without a
  Dagu login, and the starter confirms.

#### Redirect Modes

| Mode | Used when | Redirect URI | Client type |
| --- | --- | --- | --- |
| Server callback | The server has a usable public URL | `<public_url>/oauth/callback`, or the app's [`callback_uri`](#localhost-callbacks) | `web` |
| Loopback | The CLI runs where a browser can open | An `http://127.0.0.1` URL on a random port that the CLI listens on | `desktop` |
| Paste | None of the above | A loopback URL that fails to load. The user pastes it into the UI or CLI | `desktop` |
| Device code | A `device_code` connection, when the caller asks for it | None. The UI or the CLI shows a code to enter on another device | `public` |

- The usable public URL is `public_url`, else the tunnel URL, else
  the UI's origin when the browser reaches Dagu at `localhost` or a
  loopback address, which Google accepts over HTTP. The server reads that
  origin from the request's host, so a CLI that reaches Dagu at
  `localhost`, and a browser at a published container port, get the same
  URL. A request with a forwarding header, or whose `Origin` or `Referer`
  names another origin, does not count, so a server behind a proxy needs
  `public_url`.
- Unless the caller names a mode, the UI and the CLI pick the first of
  server callback, loopback, and paste that works for the server's public
  URL and the app's client type.
- Device code is used only when the caller asks for it: `--device-code`
  in the CLI, or the mode in `POST .../authorization`.
- A mode named in `POST .../authorization` replaces the automatic choice.
  A mode that does not work for the server or the app's client type is
  refused, and no session starts.
- A device code session waits while the user enters the code, and then
  needs the starter's confirm, as other sessions do.
- Before consent, the UI and the CLI show the exact redirect URI to
  register in the client.
- A Google connection uses server callback, loopback, or paste. It never
  uses device code.
- In loopback mode, the CLI sends the code to the server. In paste mode,
  the user sends the pasted URL. Both go to
  `POST .../authorization/complete`, which follows the
  [Callback](#callback) rules.

#### Localhost Callbacks

On a server without `public_url` or a tunnel URL, a `web` app keeps the
localhost callback that its client lists. Its sessions redirect there
whatever origin the starter used, and still reach Dagu after Dagu's own
listener moved or stopped listening on that port.

- A request from this host is one that reached Dagu at a localhost
  origin, as [Redirect Modes](#redirect-modes) counts one, from a loopback
  address. A browser at a published container port comes from the bridge
  gateway, so its requests are not from this host and behave as before:
  the server cannot listen on that browser's host.
- A `web` app registered from a request from this host over plain HTTP,
  on a server without `public_url` or a tunnel URL, records the server
  callback at that origin in full as its `callback_uri`, such as
  `http://localhost:8080/oauth/callback`. So does a client that Dagu
  registers through RFC 7591. A change of an app's client type records
  it again, or clears it for a type other than `web`.
- A session of an app with a `callback_uri`, started from a request from
  this host, redirects to `callback_uri`, whatever that request's origin.
  A session started otherwise uses the usable public URL as before, so a
  server with `public_url` or a tunnel URL never uses `callback_uri`.
  `GET /connection-providers` reports `appCallbacks` for a request to
  which this applies, and the UI shows `callback_uri` as the redirect URI
  to register.
- When the starter's request reached Dagu at `callback_uri`'s origin,
  the redirect arrives the same way, and nothing more is needed.
  Otherwise the server receives it at each loopback address of
  `callback_uri`'s host, `127.0.0.1` and, when the host has it, `::1`
  for `localhost`, from the session's start until a callback with the
  session's `state` arrives, the session is cancelled, replaced, or
  expires, or its connection is removed.
- At such an address, Dagu's own listener serves the callback at
  `callback_uri`'s path, whatever its base path, when it serves plain
  HTTP on that port, at that address or on every address of its family.
  At any other, a listener opens that serves only `GET` of
  `callback_uri`'s host and path and closes once no session waits on it.
  Both apply the [Callback](#callback) rules and the request checks of
  Dagu's own listener, such as `ip_access`.
- When the server cannot listen at one of those addresses, as when
  another program holds it, the start is refused with `bad_request`,
  naming `callback_uri` and the reason, and no session starts. Other apps
  connect as before.
- `callback_uri` is plain HTTP to a loopback address, without
  credentials, a query, or a fragment. HTTPS callbacks are not supported:
  a request that reached Dagu over HTTPS records none, and the app's
  sessions use the usable public URL as before.

#### Device Code

- A `device_code` connection starts only in device code mode, and no
  other connection starts in it. Its app has a `public` client and names
  its device URL.
- A start asks the device URL for a device code (RFC 8628, section 3.1),
  and returns the user code, the verification URI, and, when the provider
  gives one, the URI that holds the user code. The device code is never
  stored, returned, or logged. A verification URI that is not HTTPS, or
  plain HTTP to a loopback address, is refused, and no session starts.
  The request to the device URL gives up after 15 seconds, as a token
  request does.
- The session expires 10 minutes after it starts, or when the device code
  expires, whichever comes first.
- The process that started the session polls the token URL. It waits the
  provider's interval before each poll, at least 5 seconds, which is also
  the wait when the provider names none, 5 seconds more after each
  `slow_down`, and twice as long, up to one minute, after a transport
  error or a server error without an OAuth error, which do not end the
  session. A host
  that does not exist or a certificate that fails verification ends the
  session at once with that reason. Before
  each poll it reads the token state, and stops once the session no
  longer waits, as after a cancel or a new start on any replica.
- Tokens move the session to `confirm` after the
  [checks after consent](#checks-after-consent), as a callback does, and
  an expected account is confirmed without asking as
  [Confirmation](#confirmation) states. A response without an access
  token, `access_denied`, `expired_token`, and any other OAuth error fail
  the session with the provider's error. The session's expiry stops the
  poll and writes nothing.
- Only the start, the tokens, and a failure write the token state. A poll
  answered with `authorization_pending` or `slow_down`, or one that may
  pass, writes nothing.
- A `POST .../authorization` for a `device_code` connection that names no
  device code mode is refused with a message that names
  `dagu connection reconnect`.
- A process polls at most 16 device code sessions at once. A start beyond
  them is refused with `rate_limited`, and no session starts.
- A session whose process stops is no longer polled, and expires.

#### Checks After Consent

- **Granted scopes.** A service whose scopes the provider did not grant
  shows each missing scope, with Reconnect. The connection is still
  created.
- **Identity.** Dagu reads `account` and `account_id` and shows them for
  confirmation. An `oauth2` server names the account only with an OpenID
  Connect ID token, which the token response carries when the connection
  asks for `openid`. The token must name the app's client in `aud`.
  `account_id` is its `sub`, `account` its email, preferred username,
  name, or `sub`, and the email is vouched for when `email_verified` is
  true. Without an ID token the connection has no account, and the
  starter confirms the session as it is: such a session is never confirmed
  without asking, matches no duplicate, and, on Remove, counts as holding
  the grant of every account-less connection of its client.
- **Refresh token.** A consent whose access token expires needs a refresh
  token. Without one, the session fails. An access token without an expiry
  serves without one.
- **Service probes.** Each service gets one probe: `tools/list` on an MCP
  service, and a profile read on a REST service. Each service reports its
  own result. A service with a missing scope reports the scope without a
  probe call.
  - The app's `agent` flag picks a Google probe. With `agent`, each service
    with an MCP server runs `tools/list` and saves the listing as its tool
    catalog. Without it, each service reads its REST API, and a service
    with no REST API, such as `search`, fails its probe, saying it needs an
    app with `agent`.
  - Docs, Sheets, and Slides have no profile read. Their probe reads a
    resource ID that does not exist, and passes only when the API answers
    with its JSON error whose `status` is `NOT_FOUND`.
  - A rejected Google MCP probe says that the client may lack the agent
    flag, with a link to the client's page in the Google Cloud console.
  - A Google probe refused with the `SERVICE_DISABLED` reason instead names
    the API to enable in the client's project, with a link to enable it.
- **Refresh token expiry.** When the provider reports
  `refresh_token_expires_in`, Dagu stores and shows the date. Google reports
  it for time-based access, which the account chose at consent, and Dagu
  says to reconnect before the date. When the date is within seven days,
  Dagu also says that publishing an app in Testing status to Production,
  or making it Internal, removes Google's seven-day limit.
- **Duplicates.** A second connection in the same namespace for the same
  `account_id` and client is created with a warning. Apps of the same
  provider with the same `client_id` and the same normalized token URL
  count as one client: a client ID and an account's `sub` are unique only
  per server. The token URL is compared with its scheme and host in lower
  case, without the scheme's default port or a trailing slash on its path;
  apps of a provider whose endpoints Dagu knows have none to compare. A
  connection whose server names no account matches none. A connection in
  another namespace for the same account produces no warning. A connection
  whose token state cannot be read is skipped, so this check never fails a
  consent.

#### Consent Errors

| Provider error | Shown |
| --- | --- |
| `access_denied` | Both causes: the user declined, or the app is in Testing status and the account is not a test user, with how to add a test user |
| `admin_policy_enforced` | The Workspace admin blocks the client. The client ID, with a copy button, and where the admin trusts it under API controls |
| `redirect_uri_mismatch` | The redirect URI to register, with a copy button |
| `invalid_client` | The client ID or secret is wrong, or the client was deleted. Upload the client file again |

Each of these fails the session.

#### Reconnect

- A reconnect runs the connect flow on an existing connection.
- The previous tokens stay live until the starter confirms.
- A session whose `account_id` differs from the connection's is never
  confirmed without asking, even when an expected account matches.
- A confirmed reconnect sets `account` and `account_id` from the session,
  clears `needs_reconnect`, and increases `generation`, in the one atomic
  write of [Confirmation](#confirmation).

#### Token Cleanup

- Each connect gets a new refresh token from the provider.
- These refresh tokens are unused: the one that a confirmed reconnect
  replaces, the one that a session holds in `confirm` when it expires, is
  cancelled, is replaced, or its connection is removed, and the one that a
  callback receives after its session ended or its connection was removed.
- Dagu revokes an unused token when revoking one token leaves the rest of
  the grant. When revoking would end the account's whole grant to the
  client, or when that is unknown for the provider, the token is left
  unused.
- The revocation happens at the confirm, the cancel, the start of the
  replacing session, the remove, or the callback that finds its session
  ended. For an expired session, it happens at the first request that
  reads the session after its expiry: a poll, a confirm, a cancel, or a
  new session. If no such request comes, the token is not revoked.

#### Import

- `dagu connection import` and `POST /connections/{name}/import` create a
  connection from an existing refresh token, with no consent. The import
  takes an existing `oauth2` app, the connection's scopes and bound
  hosts, and the grant a reconnect signs in with, `authorization_code` or
  `device_code`. Registering an app from a client file, which needs
  `admin`, is not implemented yet.
- The import fetches a token with the imported refresh token. When the
  provider accepts it, the connection is created `connected`, with
  `generation` 1, and `account`, `account_id`, and granted scopes read from
  the provider. Dagu then runs the
  [checks after consent](#checks-after-consent).
- When the provider rejects the refresh token, or the fetch fails for a
  transient reason, the import fails and nothing is stored.
- An imported connection records `import_hash`, a hash of the refresh
  token it was given.
- An import is refused when its refresh token equals a refresh token that
  a connection on the server stores, or matches a connection's
  `import_hash`. A token that a provider rotated after an import therefore
  still counts as held.
- The output says to replace every mail `oauth` block that holds the token
  with `connection:`.

#### Remove

- Remove deletes the metadata and token state records and the
  connection's tool catalogs, then revokes the refresh token where the
  provider supports revocation.
- Remove does not revoke while another connection on this server, in any
  namespace or for notifications, holds the same `account_id` on the same
  client: an app of the same provider with the same client ID and
  normalized token URL, as [Duplicates](#checks-after-consent) compares
  them. Without an account ID, only another connection that holds a refresh
  token without one, live while `connected` or in a session in `confirm`,
  counts. For
  `google`, whose revocation ends the account's tokens for every client of
  a Google Cloud project, the same client is any app in the same project,
  read from the project number that starts its client ID. Apps whose
  project cannot be read count as the same project. That
  connection keeps working. The check follows the delete, so of two
  connections of one grant removed at once, at least one revokes. When a
  record the check needs cannot be read, Remove does not revoke.
- Remove deletes a connection whose token state is missing or cannot be
  decoded, without revoking. Any other failure to read it fails the
  remove, which changes nothing.
- Revocation is best-effort. A failure is logged and audited without the
  token, and never fails the remove, confirm, cancel, or new session.
- Remove is exclusive with a refresh of the same connection. A refresh that
  races a remove drops its result, and the connection stays removed.
- The confirmation says that connections on other servers that use the
  same client may lose access. For `google`, it says the same Google Cloud
  project instead of the same client.
- After a remove, a DAG that names the connection fails at run start, or,
  for mail and SMTP, when it uses the account. The error names the
  connection.

#### Any MCP Server

An `mcp` connection connects a remote MCP server that follows the MCP
authorization spec:

1. Dagu calls the server without a token, and reads `resource_metadata`
   from the `WWW-Authenticate` header, or fetches the protected resource
   metadata (RFC 9728).
2. Dagu fetches the authorization server metadata (RFC 8414). It accepts
   the metadata only when its `issuer` matches the URL it came from.
3. Dagu picks a client in this order:
   - the server's `cimd` app, when the authorization server supports Client
     ID Metadata Documents and the server has a public HTTPS URL. The client
     ID is `<public_url>/oauth/client-metadata.json`, a public route that
     describes Dagu as a public client whose redirect URI is the server
     callback;
   - a `dcr` app, registered through RFC 7591 when the authorization server
     offers it;
   - otherwise an app the user registers.
4. Dagu runs the connect flow with PKCE and `resource`. The connection's
   `resource` is the server's canonical URL.

- Discovery runs once, when the connection is created, before it is
  stored. A connection's `resource` never changes, so no tool catalog
  outlives the URL it was listed from; a new URL is a new connection.
- The URL is HTTPS without a credential, a fragment, or the default port.
  Discovery fetches only HTTPS URLs and follows at most five redirects,
  each to HTTPS. Registration and token requests follow none. Each request
  takes at most 10 seconds and a discovery at most 30, and each response is
  read up to 1 MiB.
- The MCP server's host is resolved once. Unless every address it has is
  loopback, private, shared (RFC 6598), or link-local, no fetch of
  discovery or registration reaches such an address, checked as it dials,
  and the token and revocation endpoints may not resolve to one. Every
  dial to the MCP server's host during discovery goes to the addresses of
  that first lookup. With a proxy configured, only the dial to the proxy
  that a request goes through skips the check, and an internal MCP server
  is reached directly, never through the proxy, which would resolve its
  host on its own.
- A server without protected resource metadata, or an authorization server
  without metadata or without PKCE `S256`, is refused.
- An `mcp` app made by discovery records the authorization server's
  issuer, and whether its metadata sets
  `authorization_response_iss_parameter_supported`. A callback or a
  completed redirect whose `iss` differs from that issuer, or that lacks
  `iss` when the metadata sets the flag, fails the session before the code
  is exchanged (RFC 9207). An app that a user registered has no recorded
  issuer, and its responses are not checked.
- The scopes are those that the server's challenge names, else those of
  its protected resource metadata, with `offline_access` when the
  authorization server offers it, unless the request names its own. A
  request that names an `mcp` app skips discovery, whatever kinds of
  client the authorization server takes, so it names the scopes the server
  needs.
- The request may name the kind of client, `cimd` or `dcr`, in place of
  the automatic choice. A `cimd` client works only when the authorization
  server can fetch the document from this server's public URL; a server
  whose public URL is not reachable from the internet uses `dcr`. An
  authorization server that refuses a `cimd` client says so, and the
  failed session names the `dcr` client as the way through.
- A `dcr` client is public, using PKCE without a secret, unless the
  authorization server takes no public client. Its redirect URI is the
  server callback when the server has a usable public URL, else the paste
  redirect, which an OAuth 2.1 server also matches for a loopback listener
  on any port. Removing its connection deletes the app as a best effort: a
  failed delete is logged and leaves the app for an admin to remove. The
  client stays registered at the authorization server.
- An `mcp` connection has no services and no bound hosts, so its token
  goes only to its MCP server.
- Each refresh of an `mcp` connection sends `resource`.
- An authorization server that takes none of the clients that may be
  picked fails the create, naming the redirect URI and endpoints of the
  client to register. A manager may then name an `mcp` app that an admin
  added.

### Token Broker

#### Contract

Every token that Dagu uses comes from the broker:

```text
Token(connection, resource, minTTL) -> (access token, expiresIn)
```

- The returned token stays valid at `resource` for at least `minTTL`.
  `expiresIn` is how long it stays valid.
- An empty resource selects the connection's only resource.
- A `minTTL` longer than half the provider's token lifetime is cut to half.
  The caller learns the real lifetime from `expiresIn`.
- A step that uses a token in process asks for a `minTTL` of 5 minutes, and
  asks again when the token runs low.
- Token export asks for 50 minutes.
- A token refreshes only when its remaining life is shorter than the
  effective `minTTL`, or after a rejection of the stored token obtained at
  least a minute earlier.
- A caller whose token a resource rejected reports that token. The broker
  refreshes only while the reported token is still the stored one and was
  obtained at least a minute earlier. Otherwise the report causes no
  refresh: it returns the stored token, as any token request does,
  refreshing only when that token's remaining life is shorter than the
  effective `minTTL`. A server that refuses a token that new refuses it for
  a reason a refresh does not fix, such as a wrong username, so a server
  that refuses every token causes at most one refresh per connection and
  resource a minute.
- A connection in `pending` or `needs_reconnect`, or whose app is
  `invalid`, fails at once, without calling the provider. A run process
  keeps using a token it already holds, as
  [One Refresh per Host](#one-refresh-per-host) states.

#### One Refresh per Host

- On one host, at most one process refreshes a connection at a time.
- Callers on one host that reach the same expiry of a connection's
  resource together cause one refresh request to the provider, however
  many they are.
- A process that finds a refresh of the connection in flight does not call
  the provider while it runs. When it ends, the process reads the token
  state once. It returns the token for its own resource when that token
  meets its `minTTL`, or the error the refresh recorded for its resource.
  Otherwise, as when the refresh was for another resource or the refreshing
  process died, it starts again.
- A refresh of one connection never waits for a refresh of another. A
  token endpoint that hangs delays only its own connection's callers, for
  one token call's timeout.
- Within one run, steps and `foreach` items that use the same connection
  and resource cause no more provider requests than one step does.
- A run process keeps the tokens it receives in memory, and counts each as
  a token it holds. Every other process reads the token state on each
  token request, so it hands out no token after a reconnect or a status
  change replaced it.

#### Writes

- A refresh writes the new access token, and any rotated refresh token,
  without overwriting a concurrent change to the same record. A rotated
  refresh token is never lost, also when a session starts during the
  refresh.
- A refresh that finds `generation` changed drops its result and returns
  the reconnected token. A refresh result never overwrites a newer
  reconnect.
- A refresh that finds the record removed drops its result and fails.
- A rotated refresh token is used by the next refresh, across process
  restarts.

#### Refresh Results

| Result | Effect |
| --- | --- |
| Success | The access token is saved, with its expiry. A rotated refresh token replaces the old one. `refreshed_at` is set |
| `invalid_grant` | Dagu reads the token state once more. When the refresh token or `generation` changed, it retries once with the new state. Otherwise the connection becomes `needs_reconnect` |
| `invalid_client` or `unauthorized_client` | When the app's client ID, secret, `token_auth`, and token URL are the ones the refresh used, the app becomes `invalid`, and every connection of the app fails at once until an admin changes one of them. When an admin changed them during the refresh, the app keeps its status and the refresh is retried once with the current app |
| HTTP 5xx, a network error, or `temporarily_unavailable` | Transient. The status stays. The error is recorded for the refreshed resource. Processes waiting on this refresh for the same resource fail with it. Waiters for another resource start again, as [One Refresh per Host](#one-refresh-per-host) states. The step's retry policy applies |

- A connection becomes `needs_reconnect`, or an app `invalid`, once per
  failure. Later failures of the same kind change nothing.
- Only a confirmed reconnect clears `needs_reconnect`, or, for `api_key`
  and `static`, a rotation. Only an admin's change to the app clears
  `invalid`.
- `client_credentials`, a grant without a refresh token, never becomes
  `needs_reconnect`. Its permanent failures make the app `invalid`.

#### Workers

- A worker never reads connection records, never holds the encryption key,
  and never refreshes.
- A worker asks its coordinator for a token. The coordinator answers only
  when:
  - the request comes from an attempt the coordinator dispatched to that
    worker, for that DAG. The worker proves the dispatch with the attempt's
    claim token, which only the worker the attempt was dispatched to
    received, or with the worker certificate that accepted the attempt. A
    worker on the peer token must send the claim token, since every peer
    holds that token;
  - the run's DAG snapshot declares the connection;
  - the name resolves in the run's namespace.
- The notification connection never resolves for a worker.
- The answer holds the access token, its lifetime in seconds, and the
  binding. A lifetime in seconds makes the worker's clock irrelevant.
  A binding from a coordinator that does not send whether the connection
  allows token export allows none.
- A check-only request runs the same checks and returns the binding
  without a token. A worker uses it for admission.
- A connection that a DAG names only in `mcp_servers` is declared for the
  MCP gateway alone. It is not among the declared connections that
  authorize a token request: no token request answers it, so no token of
  it leaves the coordinator. A connection that another consumer of the
  DAG also names keeps the token answers of that consumer.
- The check-only request answers a gateway-only connection with its
  provider, its grant, and the host of its `resource`, and
  with no token, no header value, and no part of `resource` past its
  host.
- A coordinator of an older release finds no declaration of a
  gateway-only connection in the snapshot, and denies its requests as for
  an undeclared one. A worker therefore makes the check-only request for
  it only under a coordinator that serves the MCP gateway, as Spec 095
  [On a Worker](095-mcp-servers.md#on-a-worker) states.
- A worker reports a rejected token through the coordinator, which applies
  the broker's rejected-token rule.
- A run on a worker makes one check-only request per connection that
  admission checks, one token request per connection and resource each time
  its token falls below the `minTTL`, and one request per rejected token.
- A worker enforces the binding it receives as a local run does.
- A worker reports, with its polls and heartbeats, the connection consumers
  it runs: `mcp.call`, `http.request`, `mail`, `secret`, a `secrets` entry
  with `provider: connection`, `model`, a step that uses a model
  connection, and `model.<cli>` for each CLI adapter it runs
  ([Spec 094](094-ai-gateway.md#version-check)), and `mcp_servers` and
  `mcp_servers.<cli>` ([Spec 095](095-mcp-servers.md#on-a-worker)). The binding of
  a model connection names the protocols that the connection serves, and
  no base URL. The coordinator dispatches a DAG that declares
  connections only to a worker that runs every consumer the DAG and its
  local DAGs use. A run that only other workers match waits or fails,
  saying the matching workers must be upgraded.
- A worker that reports only that it makes token requests, as v2.28.0 and
  v2.28.1 do, sends no claim token. With a worker certificate it runs
  `mcp.call` and `secret`; on the peer token it runs none.
- Upgrade workers before their coordinator. A worker under an older
  coordinator runs as before. A run on a worker on the peer token that is
  older than its coordinator gets no token from the upgraded coordinator.
- The coordinator answers a run's DAG and the child DAGs the run names as
  written, in its steps, `foreach` bodies, and handlers. A child DAG file
  whose name holds a reference, such as `dag: mail-${params.team}`, that
  runs on the worker that runs its parent cannot use connections: its
  check fails, saying so. A child named as written, or one dispatched to a
  worker of its own, such as one with `worker_selector`, can.
- `mcp_servers` is the exception: a child DAG uses the MCP gateway on a
  worker only when it is dispatched to a worker of its own. In a child DAG
  that runs on the worker that runs its parent, a step with
  `mcp_servers` fails when it starts with `connection_forbidden`, whether
  the child is named as written or not.

#### Shared Storage

- Hosts that share `<data_dir>` refresh through the same per-connection
  exclusion.
- A host may read a token record older than another host's write. With
  Google, whose refresh tokens do not rotate, a stale read costs one extra
  refresh.
- One refresh per token lifetime across hosts is not guaranteed.

### Binding

- An access token is sent only to a URL whose host matches a bound host:
  - the URL's hostname equals the entry's hostname, compared without
    regard to case, after one trailing `.` is removed from either;
  - a subdomain does not match, and an entry has no wildcard;
  - an IP literal matches only the same IP literal;
  - an entry without a port matches only the default port of the URL's
    scheme: 443 for HTTPS, 993 for IMAP, and 465 or 587 for SMTP. An entry
    `host:port` matches only that port.
- Over HTTP, a token is sent only over HTTPS. Over IMAP or SMTP, it is sent
  only over TLS with a verified certificate.
- A redirect from a request that carries a token is followed only to an
  HTTPS URL on the same host and port. Any other redirect fails the
  request, and its target receives no token. A consumer may refuse every
  redirect, as `mcp.call` does (Spec 098).
- No step field, parameter, tool argument, or mail address changes a
  connection's bound hosts.
- Every URL that Dagu fetches for discovery, registration, or tokens, and
  every redirect it follows, is HTTPS. Plain HTTP to a loopback address is
  allowed only in a URL that an admin entered.

### Runs

#### Declared Connections

- Building a DAG collects every connection it names. The sources are step
  `with.connection`, except on a custom harness of Spec 067, which takes
  it as a CLI flag, `mail_accounts.<address>.connection` and
  `smtp.connection` in the DAG or its base config, and `secrets` entries
  with `provider: connection`. RFC 026 and
  [Spec 093](093-model-connections.md#keys) add sources.
- A connection name in these fields is a literal. A name taken from a
  parameter, variable, or other reference fails validation. So does a
  step's `server` beside it, which admission checks too.
- A DAG declares each connection once, with every `server` its steps name
  beside it.
- Validation stays offline. Building a DAG reads no connection record.
- A run receives tokens only for connections its DAG declares.

#### Admission Checks

A run checks each declared connection before its secrets resolve, so a
failed check is reported before a `connection` secret fails. A local run
reads the records. A run on a worker uses a check-only request. The
editor's server-side validation runs the same checks.

- The name resolves in the run's namespace.
- A step's `server` names one of the connection's services. For a provider
  with presets, that service's preset has an MCP URL. An `mcp` connection
  takes no `server`.
- A literal `http.request` URL is HTTPS and on the bound hosts.
- A Google MCP preset used by a user connection uses an app with `agent`
  set.

A failed check fails the run before its first step, and the error names the
connection. Mail accounts and `smtp` are not checked here; see
[Checks at Use](#checks-at-use).

- A run checks every declared connection and reports every failed check
  together.
- Admission reads a connection's metadata, and its app only for the agent
  check and for the protocols of a `model` connection on a shared key
  (Spec 093). It reads no token state, so a `pending` or `needs_reconnect`
  connection passes, as [Checks at Use](#checks-at-use) states.
- A DAG that declares no connection reads no connection record.
- A DAG whose `workspace` labels are malformed or name two workspaces fails
  each check, since it names no namespace. It never resolves in `.global`.
  While namespaces are on, the run's namespace decides, and the labels are not
  read. A missing connection's error names the namespace.
- A workflow test case (Spec 101) runs no admission check and reads no
  connection record, as no secret resolves through its provider under test.

Under a coordinator that does not support token requests, a worker skips
the check-only request. Each step that uses a connection then fails, saying
the coordinator must be upgraded, and the run's other steps run.

#### Checks at Use

- A mail account's or `smtp`'s connection is checked when a step or a
  notification uses it. A DAG that never uses the account runs as before,
  even when its namespace lacks the connection.
- A connection in `pending` or `needs_reconnect`, or whose app is
  `invalid`, passes admission. Each step that uses it fails with
  `reconnect_required` and the connection's name. The run's other steps run
  as before. A `connection` secret is the exception: secrets resolve once,
  before the first step, so such a connection fails the whole run there.
- The MCP gateway of Spec 095 applies this rule when its step starts.
  Once the step has started, a scope that a server refuses and a refresh
  that fails for a reason that may pass each give a tool call an error,
  and the step goes on. A call whose request the server rejects because
  the connection needs a reconnect gets the tool error
  `reconnect_required`. A call that the
  server answered keeps its result, also when the connection turned
  `needs_reconnect` while it was in flight, because the call already had
  its effect. Every later call to that server gets its outcome by the
  order of Spec 095 [Credentials](095-mcp-servers.md#credentials).
- A step's `http.request` URL that comes from a reference is checked
  against the binding when the step sends it.

#### Run Records

- A step that uses a connection records the connection's name and account
  in its node status. On a worker, the account is known once the
  coordinator has handed the run a token of the connection.
- A failed run records a broken connection as its failure cause only when
  every failed step of the run failed on a connection in `needs_reconnect`
  or on an `invalid` app, the states that send
  `connection.needs_attention`. The cause names those steps' connections. A
  run with any other failed step records no connection as its cause.
- A failed `call` or `parallel` step, or a step with nodes, counts as
  failed on a broken connection when each of its failed sub-DAG runs
  records a broken connection as its cause and has the parent run's
  workspace, so the connections' messages go through the routes that the
  parent's failure message would. Its node status records those
  connections, and the parent run's cause names them.
- A step that fails on a `pending` connection fails with
  `reconnect_required`, but its run records no connection as its cause, so
  every channel still sends the run's failure message.
- A step with `mcp_servers` keeps the connection above, its own or its
  model's, with its meaning. Beside it, its node status has:
  - `mcpConnections`: each connection of its `mcp_servers`, at most the
    first 32 and the one that failed the start, with `name`, `account`,
    and `lastOutcome`, the outcome of
    the last call of the final attempt, `ok` or an error of Spec 095,
    absent before a call. The account is that of the credential that the
    attempt uses, with the connection's stored values masked, and at most
    256 bytes. On a worker, it comes with the tool catalog. An inline
    entry of [Spec 090](090-agent-tools.md#mcp-servers) is listed by its
    `name`, with no account, and is never the failure cause of its run.
  - `mcpCalls`: the calls of the gateway in the final attempt, refused
    calls included. It can exceed the budget of 100, since each call past
    it counts with `budget_exhausted`.
  - `mcpRefused`: the calls of the final attempt that the gateway did not
    send to the server, such as with `approval_required`,
    `tool_not_offered`, `tool_changed`, `budget_exhausted`, or a held
    `rate_limited`. A call of a name that the gateway does not offer
    counts in both, and changes no connection's `lastOutcome`. A call on
    a worker whose answer the worker never got counts in `mcpCalls` only,
    with the outcome `upstream_unavailable`, since the server may have
    received it.
- The REST API returns these fields with the node, as optional fields.
- A step that failed when it started with `reconnect_required` on a
  connection of its `mcp_servers` in `needs_reconnect`, or on an
  `invalid` app, counts as failed on that connection for the failure
  cause. A tool error never does, since it fails no step.
- A Dagu of an older release that reads such a record ignores these
  fields: it shows no MCP connection, and finds a failure cause only
  through the step's own connection.

#### Masking

- A token that a step uses is masked in the step's logs, run status, and
  outputs, without becoming an environment variable. A step whose consumer
  refuses its connection's provider, such as `http.request` or mail with
  an `mcp` connection, gets no token.
- A token minted while the step runs, such as by a forced refresh, is
  masked from then on.
- The stdout and stderr logs of every step of a run with at least one
  secret, and of a step that uses a connection, mask text that matches a
  Google access token, `ya29\.[0-9A-Za-z._-]{20,}`, wherever it occurs, or
  a Google refresh token, `1//[0-9A-Za-z_-]{40,}`, unless the refresh token
  match follows a base64 or token character. This includes the output that
  a worker streams for such a step. The patterns apply to those logs only,
  not to outputs, run status, other masked text, or the logs of a step that
  uses no connection in a run with no secret.
- Step output that a worker streams to the coordinator is masked as local
  output is.

Masking covers what Dagu captures and stores: a step's stdout and stderr,
its outputs, including a value read `from: file`, run status, step errors,
and Dagu's logs. A file that a step writes itself, such as the response
body that `http.request` writes to `with.output`, is the step's data and is
not masked. Rewriting it would corrupt the file, and masking keeps the
token out of Dagu's records, not from the DAG's author, who can read it
through [Token Export](#token-export) when the connection allows it.

### Using a Connection

The owning specs define each field. Every use follows these rules.

#### Rejected Tokens

- A 401 whose token is the stored one causes one refresh and one retry.
  When that token was obtained less than a minute earlier, the report
  forces no refresh: the retry sends the stored token, which the broker
  refreshes only when its remaining life is shorter than the effective
  `minTTL`, as [Contract](#contract) states.
- A 401 whose token is older than the stored one takes the stored token and
  retries once, refreshing it only by the same rule of remaining life.
- Each tool call of the MCP gateway gets one such retry of its own. The
  requests that open and close the gateway's session with the server
  never use it ([Spec 095](095-mcp-servers.md#credentials)).
- The grants `api_key` and `static` neither refresh nor retry. Specs 093
  and 095 state what their 401 does.
- An IMAP or SMTP server that refuses the token is handled as a 401.
- A 403 with `insufficient_scope` fails with detail `insufficient_scope`
  and the missing scope, and does not refresh.

#### Rules per Consumer

| Consumer | Rules |
| --- | --- |
| `mcp.call` | `connection` replaces `url` and `headers.Authorization`. With a `google` connection, `server` names a preset. With an `mcp` connection, `server` is not allowed. A `url` must be on the bound hosts. `headers` may not set `Authorization`. An `auth` error carries the connection's name, and `reconnect_required` when it needs reconnecting |
| `http.request` | The token is added only to an HTTPS request to a bound host. `connection` cannot be combined with `debug: true`, `skip_tls_verify: true`, `headers.Authorization`, `headers.Host`, or a URL in `command` or `args`. A 401 after a redirect is not resent. `connection` takes no `mcp` connection, whose token is only for its MCP server |
| Mail accounts, a DAG's `smtp`, and the notification SMTP settings | `connection` replaces `oauth` and `password`. It takes a connection of any provider but `mcp`, such as a generic `oauth2` one, and the servers stay in the configuration: a mail account keeps its `imap` and `smtp` blocks, or its `provider`'s servers, and takes no `skip_tls_verify` or `tls_cert_sha256` in them; `smtp` keeps `host` and `port`, and needs `host` and `username`. Each server's host must be a bound host. A DAG's `smtp` without `port` uses 587. No address is checked against the connection's account |
| `connection` secret provider | Works only when `allow_token_export` is set. The token stays valid for at least 50 minutes, or half the provider's token lifetime when that is shorter. Its value is masked like any secret. `options.service`, when set, names one of the connection's services. No other option is allowed |

- Every `mcp.call`, with or without a connection, fails on HTTP 429 with
  kind `rate_limited`, the provider's message, and any `Retry-After`.

#### Confirmation Requests

- An MCP client that uses a connection, in `mcp.call`, Try it, or a tool
  catalog listing, advertises form elicitation, and calls Google's
  `/mcp/v1` endpoints. An `mcp.call` without a connection advertises no
  elicitation capability.
- Dagu never accepts a server's confirmation request on its own. Only a
  person accepts one.
- `mcp.call` declines a confirmation request at once and fails with kind
  `confirmation_required` (G1). The error names the ways to let the action
  through: approve it once in Try it or with `dagu connection call` and
  save the approval where the provider's form offers that; ask the
  provider's admin to change the confirmation rules; or use `http.request`
  with a standard connection. Try it and `dagu connection call` call the
  tool anew and do not resume the step, so the error says to check that
  call's result before retrying the run.
- Try it shows the form to the person, as [REST API](#rest-api) and
  [CLI](#cli) state.

### Events

Each transition in the table records exactly one event of kind
`connection`, however many processes saw it. No other transition records
an event, so a first connect from `pending` sends none.

| Type | Recorded when | Carries |
| --- | --- | --- |
| `connection.needs_attention` | A connection becomes `needs_reconnect`, or its app becomes `invalid` | The connection, or the app and its connections; the status; the provider's reason; a Reconnect URL |
| `connection.restored` | A connection goes from `needs_reconnect` to `connected`, or an app from `invalid` to `ok` | The connection, or the app and its connections; the status |

- Without a usable public URL, `connection.needs_attention` names the
  Connections page and `dagu connection reconnect <name>` in place of the
  URL.
- A connection's event goes through its namespace's notification routes. An
  app's event goes through the routes of each namespace with a connection on
  the app.
- While namespaces are on, the event of a namespace's connection is recorded
  in that namespace's event store and goes through that namespace's routes
  alone, never the default namespace's. An app's event and the notification
  connection's are recorded in the default namespace's store.
- A channel gets at most one message per event, also when several routes
  reach it. A connection that stays broken while many runs fail sends one
  message per channel.
- An app's message to a channel names only the connections of the
  namespaces whose routes reach that channel.
- A channel gets the messages of one connection or app in the order of
  its changes. A change replaces an earlier one that the channel has not
  received yet, also when the earlier delivery failed, so the channel's
  last message tells the current status.
- Messages are plain text, also on channels that format run events.
- Both types are in the default event set for new channels. Existing
  channels keep their event lists until changed.
- The notification connection's events go through the global routes before
  v3.0, and through the default namespace's routes from v3.0. They reach
  every channel of those routes except email.
- A channel that receives `connection.needs_attention` sends no run failure
  message for a run whose recorded failure cause is a broken connection.
  The decision reads only the run's record, so it holds when the monitor
  catches up after a reconnect.
- A channel that does not receive connection events sends every run
  failure message.
- A DAG's own failure handlers run as before. Scheduled runs keep starting.
- No event is sent before a refresh token expires.

### REST API

| Method and path | Purpose |
| --- | --- |
| `GET /connection-providers` | Providers, presets, scope sets, setup links, this server's redirect URIs and modes, and whether apps' [localhost callbacks](#localhost-callbacks) apply to the request |
| `GET`, `POST /oauth-apps` | List apps, or create one. A Google client JSON file is accepted as downloaded. When the server has a public URL, a web client's file is refused unless its redirect URIs list the server callback, and the error names that URI. A desktop client's file is not checked, since Google accepts any loopback port |
| `GET`, `PATCH`, `DELETE /oauth-apps/{id}` | Read, change, or delete an app that no connection uses |
| `GET`, `POST /connections` | List connections with their status, or create one in `pending`. With `resource`, an MCP server's URL, it creates an `mcp` connection, discovering and picking its client as [Any MCP Server](#any-mcp-server) states, on the `mcp` app that `app` names when set |
| `GET`, `PATCH`, `DELETE /connections/{name}` | Read, change metadata, or remove |
| `POST /connections/{name}/authorization` | Start a connect or reconnect. Takes the redirect mode, the loopback redirect URI, and an optional expected account. Returns the authorization URL and a session handle |
| `GET /connections/{name}/authorization` | The result of the session that a handle names. See below |
| `POST /connections/{name}/authorization/complete` | Paste and loopback modes: the code or the redirect URL |
| `POST /connections/{name}/authorization/confirm` | Confirm the account. Only the starter may |
| `DELETE /connections/{name}/authorization` | Cancel the session |
| `POST /connections/{name}/import` | Create a connection from an existing refresh token. See [Import](#import) |
| `POST /connections/{name}/test` | Probe each service |
| `POST /connections/{name}/token` | Reconnect a `client_credentials` connection: fetch a new token with the client's credentials |
| `GET /connections/{name}/tools?server=` | MCP tools with their input schemas, read from the tool catalog |
| `POST /connections/{name}/tools/{tool}/call` | Try a tool. Returns the output an `mcp.call` step writes, or a confirmation form and its ID |
| `POST /connections/{name}/calls/{id}/confirmation` | Answer the form that the ID names. Returns the output, or the server's next form and its ID |
| `GET /connection-templates?connection=` | Starter DAGs that work with a connection of any provider, naming the given connection |

- `GET /oauth/callback` and `GET /oauth/client-metadata.json` are public
  routes outside the generated API.
- A `workspace` parameter qualifies `{name}`. While namespaces are on, a
  `namespace` parameter does instead, as on a namespace's other paths, and the
  caller's role in that namespace applies. `workspace` must then be omitted
  or `global`, and a response names `global` as each connection's
  workspace. The notification connection has the same paths under
  `/notification-settings/connection` in place of `/connections/{name}`.
- The notification settings' SMTP block takes `connection`, with the role
  the rest of the settings need.
- No response includes a client secret, key, refresh token, or access
  token. Responses report `clientSecretConfigured`,
  `refreshTokenConfigured`, and similar flags. A `PATCH` with a blank secret
  keeps the stored one.
- A request whose `remoteNode` names another server is refused.
- A connection whose token state is missing or cannot be decoded or
  decrypted, as a create that stopped halfway leaves it, is shown with
  status `broken` and a reason that says to remove it and add it again. It
  is still listed and can be removed. Any other failure to read the token
  state fails the request.
- `POST .../authorization` also returns the redirect mode, the exact
  redirect URI to register, and the app's client ID, which the UI and the
  CLI show before consent. `GET /connection-providers` lists each redirect
  mode the server offers with its client type and redirect URI. In device
  code mode, `POST .../authorization` returns no redirect URI, and returns
  the user code and the verification URI instead.
- `GET .../tools` without `server` reads the catalog of every MCP service
  of the connection, and reports a listing that fails per service.
- `GET .../authorization` with a session handle returns `waiting`, or
  `confirm` with the account, while that session is in progress. After it
  ends, it returns `connected` when the session was confirmed, and
  otherwise `failed` with a reason: the provider's error, `expired`,
  `cancelled`, or `replaced`.
- A Try it call that waits for a confirmation answer is held for up to 10
  minutes from its start. Only the replica that received the call can
  answer it. An answer that reaches another replica, arrives later, or
  names an earlier form of the call, fails with `call_not_found`. Each
  form gets a new ID, and a call shows one form at a time.
- Only the user who started a Try it call may answer its confirmation.
- Each Try it request waits at most 50 seconds for the output or the next
  form, within the server's 60-second write deadline. A tool that takes
  longer fails with kind `timeout`. A request that ends before then ends
  the call.
- A form over 64 KiB, or one in url mode, which Dagu does not advertise,
  is cancelled without being shown, so the person sees only the tool's
  result.
- A server holds at most 8 Try it calls, 4 per user; another call gets
  429. Arguments or answer content over 64 KiB get 413. A call that reads
  more than 192 KiB of responses, or returns more than 128 KiB of output,
  fails with kind `too_large`.

### CLI

```sh
dagu connection providers
dagu connection add google [NAME] --services gmail,calendar:write [--agent] \
    [--app APP | --client-file FILE] [--no-browser] [--workspace W | --notifications]
dagu connection add mcp NAME --url URL [--app APP | --client cimd|dcr] [--scopes a,b] [--no-browser]
dagu connection add oauth2 [NAME] --scopes a,b --bound-host HOST \
    [--grant authorization_code|device_code|client_credentials | --device-code] \
    [--app APP | --token-url URL [--authorize-url URL] [--revoke-url URL] [--device-url URL] --client-id ID \
    [--client-secret-stdin] [--client-type web|desktop] [--no-pkce] [--token-auth basic|post] \
    [--auth-param KEY=VALUE]...] [--no-browser]
dagu connection import NAME --app APP --scopes a,b --bound-host HOST [--device-code] [--refresh-token-stdin] \
    [--workspace W]
dagu connection add model [NAME] --preset P [--base-url PROTOCOL=URL]... [--auth PROTOCOL=FORM]... \
    [--allowed-model ID]... [--key-stdin | --no-key]
dagu connection add aws|gcp|azure|vault|oidc [NAME] SETTINGS   # Spec 116, not released
dagu connection list
dagu connection show NAME
dagu connection test NAME
dagu connection reconnect NAME
dagu connection rotate NAME [--key-stdin]
dagu connection remove NAME [--yes]
dagu connection tools NAME [--server S] [--json]
dagu connection call NAME --tool T [--server S] [--args JSON] [--yes]
dagu connection apps list
dagu connection apps remove APP
```

- `--notifications` is not implemented yet, as [Status](#status) states.
- `connections` is an alias of `connection`.
- A command acts in the context's workspace, or in the one `--workspace`
  names. `--notifications` acts on the notification connection.
- While namespaces are on, a command in the local context acts in the
  namespace that `--namespace`, `DAGU_NAMESPACE`, or the current directory
  addresses, as other commands do, and refuses `--workspace`. A command
  in a remote context acts in the server's default namespace.
- `--scopes` separates scopes with commas or spaces, and repeats; empty
  and repeated scopes are dropped.
- `import` takes an existing `oauth2` app with `--app`, the connection's
  scopes and bound hosts, and, with `--device-code`, a reconnect in
  device code mode. It reads the refresh token without echo on a
  terminal, and from a redirected stdin only with `--refresh-token-stdin`.
- `add model` creates a model connection of Spec 093 on a preset. Without
  `--base-url` or `--auth` it serves every protocol of the preset with its
  defaults; once either names a protocol, it serves only the protocols
  they name. `--no-key` creates one of the grant `none`. `rotate`
  replaces the key of a model connection. Both read the key without echo
  on a terminal, and from a redirected stdin only with `--key-stdin`. No
  flag takes the key as a value. `reconnect` on a model connection names
  `rotate`.
- `list` and `show` print a model connection's preset, each protocol's
  origin, its allowed models, and when its key was set. `show` also
  prints each protocol's auth form.
- The group works against a remote server through a context. With the
  local context it calls the REST API of the server that the host's
  configuration describes, at `localhost` when that server binds every
  address, and sends the configured basic auth credentials. With builtin
  or OIDC auth the local context has no credential, and the CLI says to
  add a context with an API key.
- `add` without enough flags runs an interactive wizard on a terminal, and
  reads secrets without echo. Without a terminal it fails, naming what is
  missing. The pasted redirect URL, which holds the authorization code, is
  read without echo.
- `--client-secret-stdin` with a redirected stdin makes the sign-in ask
  the pasted redirect URL and the account question on the process's
  terminal, `/dev/tty` or `CONIN$`, since stdin held the secret. Without a
  terminal, `add` fails before it registers the app.
- When the sign-in or token fetch fails after `add` registered an app,
  the app stays with the pending connection for `reconnect`, and the
  error names the
  `apps remove` command that removes it once the connection is removed.
- `add` and `reconnect` pick the redirect mode as the UI does. They open a
  browser when they can, and print the authorization URL. With
  `--no-browser` they only print it. In paste mode they ask for the pasted
  redirect URL. They wait for the session and ask the user to confirm the
  account. Before consent they print the redirect URI to register and the
  client ID, and for Google, where a Workspace admin trusts the client.
- `reconnect` names the connection's account as the expected account, so
  a session of the same account is confirmed without asking, as
  [Confirmation](#confirmation) states.
- `add` and `reconnect` name the mode only for a desktop client, whose
  loopback mode needs a browser on the CLI's host, and for a `public`
  client, which signs in in device code mode. Another client takes the
  server's choice.
- `add oauth2 --device-code`, or `--grant device_code`, creates a
  `device_code` connection, and with the endpoint flags registers a
  `public` client with `--device-url` and no secret. In device code
  mode, `add` and `reconnect` print the verification URI and the user
  code, and the URI that holds the code when it differs, and wait for
  the session as in other modes.
- Until the account is confirmed, an interrupt, a declined account, or a
  failure that ends the CLI's wait cancels the session, which discards
  its tokens. A cancel that does not arrive leaves them until a request
  reads or replaces the session, as [Token Cleanup](#token-cleanup)
  states, and the CLI names `reconnect`, and `remove` for a pending
  connection, as the ways to drop them. The CLI says that the previous
  tokens stay only when the cancel shows the session was still open,
  since a session that already ended may have been confirmed.
- The CLI measures a session's 10 minutes on its own clock, from before
  the start, since the server's clock may differ. While a request fails
  for a reason that may pass, it says so once and keeps waiting.
- `remove` asks before it removes, and without a terminal needs `--yes`.
- `--client-file` registers an app and needs `admin`. A manager names an
  existing app with `--app`.
- `call` shows a server's confirmation form on a terminal and sends the
  person's answer. An interrupt or the end of the input cancels the form.
  Without a terminal it declines each form and fails with
  `confirmation_required`. `--yes` skips only Dagu's own question before a
  tool that is not read-only, never the server's. `--server` is left out
  for an `mcp` connection, and `--args` for a tool without arguments.
- No command prints a client secret, key, refresh token, or access token.

### User Interface

- A Connections page lists each connection the user can see in the current
  namespace, with its name, provider, account, and status. While namespaces
  are on, the Connections page and the connection page read the page's
  namespace, offer no workspace, and ignore a `workspace` an older link
  names.
- A connection page shows the status and its reason, the account, services
  and granted scopes, the namespace, and Reconnect, Test, and Remove.
- The New connection gallery shows one tile per provider that
  `GET /connection-providers` lists, in its order. A provider that is not
  `available`, or that has no wizard, shows as not available yet.
- The consent popup opens before any request, so a browser does not block
  it. A blocked popup falls back to a link. Copy sign-in link gives the
  authorization URL to the account's owner.
- Scope fields split scopes only at whitespace, since an RFC 6749 scope
  may hold a comma, and warn on a scope that holds one. The CLI's
  `--scopes` also splits at commas.
- Connect and Reconnect of a `device_code` connection open no popup. They
  show the user code and the verification URI, each with a copy button,
  and a link to the URI, and read the session as server callback mode
  does until the server's poll moves it on. A denied or expired code, and
  a start beyond the 16 sessions, each say so.
- Try it asks before calling a tool that is not marked read-only.
- The Connections navigation item shows a badge while any connection the
  user can see needs reconnecting, or is connected with a refresh token
  that expires within two days or has expired. Its dot is a warning when
  no connection needs reconnecting. While namespaces are on, it counts the
  connections of the page's namespace.
- For a connected connection whose refresh token expiry the provider
  reported, of any provider, the Connections page and the connection page
  show the time left, as a warning within the same two days.
- On a server that runs DAGs locally, creating a connection says that DAG
  authors can read its tokens.
- The notification settings page connects, reconnects, and removes the
  notification connection, and shows its status.
- The DAG editor reports the [admission checks](#admission-checks) and
  connections that the DAG's namespace lacks. It warns on an `http.request`,
  mail account, or `smtp` that uses a connection whose app has `agent`
  set, or that uses an `mcp` connection, whose token is issued for its MCP
  server alone, and on each mail `oauth` block, which is deprecated and
  keeps working.
- The run page shows the connection and account of each step that used
  one, and Reconnect next to a step that failed with
  `reconnect_required`. A `call` or `parallel` step, or a step with nodes,
  whose node status records the connections that failed its sub-DAG runs
  ([Run Records](#run-records)) shows each of those connections once, with
  Reconnect and a link to its sub-runs, or, for a step with nodes, to its
  node runs.
  Reconnect shows only to a user who may reconnect the connection.

### MCP Read Targets

- `dagu_read` takes `target=connections` and `target=connection`. Both
  return names, providers, services, bound hosts, resource, and status,
  and never a secret, with the roles of the Connections list.
- `target=connections` returns one page, 50 connections unless `perPage`
  says otherwise, and reads the status of only that page's connections. It
  returns no tools.
- `target=connection` also returns each MCP service's tools from its saved
  catalog, never listing a server, for `developer` or above in the
  connection's namespace.

### Permissions

| Action | Role |
| --- | --- |
| Create, change, or delete an OAuth app | `admin` |
| List and read OAuth apps, without secrets | `manager` or above in any namespace, or whoever may change the notification settings |
| Set `allow_token_export` | `admin` |
| Create, connect, reconnect, change, or remove a connection | `manager` or above in its namespace |
| Add a client credentials connection | `admin` |
| Change the scopes or bound hosts of a client credentials connection | `admin` |
| Change the access of a `github` connection's service | `admin` |
| Create, connect, reconnect, or remove the notification connection | Whoever may change the notification settings: `developer` or above before v3.0, `admin` from v3.0 |
| Test a connection, list its tools | `developer` or above in its namespace |
| Try a tool | `developer` or above in its namespace |
| Answer a Try it confirmation | The user who started the call |
| Name a connection in a DAG | Whoever may edit the DAG. The name resolves only in the DAG's namespace |
| See a connection: name, namespace, provider, account, status | `viewer` or above in its namespace |

- No role sees a token, client secret, or key.
- A client credentials notification connection needs `admin`, before and
  after v3.0. The `admin` row wins over the notification connection's
  row.
- A manager's `mcp` connect may use the server's `cimd` app, or register a
  `dcr` app that belongs to that connection alone.
- A manager who finds no fitting app is shown what to ask an admin for: the
  client type, the redirect URI, and whether the agent flag is needed.

### Audit

The audit log records:

- app and connection changes;
- connects, reconnects, imports, and removals;
- status changes;
- tests of identity connections, as in
  [Spec 116](116-workload-identity.md#testing-an-identity);
- tool calls from Try it.

Token issuance is not audited. No audit entry holds a secret.

## Constraints

- While no connect session waits, nothing runs on a timer: no ticker, file
  watcher, or periodic scan. Tokens refresh only when a caller needs one,
  and catalogs list only when read stale.
- A service is listed with `tools/list` at most once per connection per 10
  minutes on a host, whatever the number of tabs or runs, while its
  listings succeed. While they fail, each process lists it at most once
  per 30 seconds. The same bound holds for the gateway's own catalog of
  an OAuth connection, apart from the catalog that the other readers
  share. Both bounds hold while the connection keeps its credential
  `generation`: a rotation or a reconnect makes the next reader list
  again.
- A Try it call waits for a confirmation answer for at most 10 minutes.
- Listing connections reads two records per connection, and no run or DAG
  directory.

## Errors

### Names and Records

- Creating a connection with a name that breaks the [name rules](#names),
  or that exists in its namespace, is refused and changes nothing.
- Before v3.0, creating a connection in a workspace that does not exist,
  or whose name has an uppercase letter, is refused. A workspace created
  later under the name would inherit the connection, and a run finds its
  connections by the DAG's `workspace` label, which is lowercased.
- Creating an app with `kind: hosted`, or a connection with
  `holder: cloud`, is refused.
- Creating an `oauth2` connection without `bound_hosts`, or an `oauth2` app
  without endpoints, is refused.
- Deleting an app that a connection uses is refused, naming the
  connections.
- Deleting a namespace that owns connections is refused, naming them.

### Connect Flow

- A callback after its session expired, a second callback for a session,
  and a callback for a replaced session are refused. Nothing changes.
- A confirm by a user other than the starter is refused. The session stays
  in `confirm`.
- A denied consent, a closed popup, and a consent error fail or expire the
  session. A new connection stays `pending`. A reconnected one keeps its
  previous tokens.
- An import of a refresh token that another connection stores, or was
  imported from, is refused.
- An import whose refresh token the provider rejects, or whose token fetch
  fails for a transient reason, fails, and nothing is stored.
- Authorization server metadata whose `issuer` does not match its URL is
  refused, and the connect fails.
- A redirect mode that does not work for the server or the app's client
  type is refused, and no session starts.
- A start whose app's `callback_uri` the server cannot listen at is
  refused, naming `callback_uri`, and no session starts.
- A device code start beyond the 16 sessions a process polls is refused
  with `rate_limited`, and no session starts.
- A client credentials connection whose first token fetch fails stays
  `pending`, with the provider's error.

### Tokens

- A step that uses a connection in `needs_reconnect`, or whose app is
  `invalid`, fails with `reconnect_required` and the connection's name.
  For the MCP gateway, this and the two rules below hold when its step
  starts; later, a call gets a tool error, as
  [Checks at Use](#checks-at-use) states.
- A step whose token lacks a scope fails with `insufficient_scope` and the
  missing scope.
- A transient refresh failure fails the call with the provider's error. The
  status stays, and the step's retry policy applies.
- A step that uses a `pending` connection fails with `reconnect_required`
  and a reason saying the connection was never connected.
- On a worker whose coordinator does not support token requests, a step
  that uses a connection fails, saying the coordinator must be upgraded.
  Other steps run, as [Admission Checks](#admission-checks) states.
- A token request from a worker for a connection its DAG does not declare,
  or declares only in `mcp_servers`, for one of another namespace, or for
  the notification connection is refused, and the step fails.
- A checked listing of [Tool Catalog](#tool-catalog) during which the
  connection is rotated, reconnected, or replaced saves nothing and fails
  with `connection_changed`. A checked listing over a size or count limit
  fails with `catalog_too_large`, one that runs out of time with
  `upstream_unavailable`, and one that holds a stored value it cannot
  remove with `catalog_unsafe`. Other listings keep their errors.
- A token request for an attempt that was not dispatched to the asking
  worker is refused, even with the attempt's IDs.

### Admission and Use

- A DAG whose connection name is not a literal fails validation.
- A run whose DAG names a connection its namespace lacks fails before its
  first step, naming the connection.
- A `server` that is not one of the connection's services, a literal
  `http.request` URL off the bound hosts or not HTTPS, or a Google MCP
  preset on a user connection whose app lacks `agent`, fails the run before
  its first step, naming the connection.
- A mail account with `connection` and `password` or `oauth`, or with
  `skip_tls_verify` or `tls_cert_sha256` in its `imap` or `smtp` block,
  fails validation, naming the field. So does an `smtp` with `connection`
  and `password` or `oauth`, or without `host` or `username`.
- An `mcp.call` with `connection` and a `headers.Authorization`, or an
  `http.request` with `connection` and `debug: true`,
  `skip_tls_verify: true`, `headers.Authorization`, `headers.Host`, or a
  `command` or `args`, fails validation.
- An `http.request` URL from a reference that is off the bound hosts or not
  HTTPS fails the step before any request.
- An `mcp` connection in `http.request`, a mail account, or `smtp` fails
  the step, or the notification, before any server receives its token.
  The error names the field and says the token is only for the
  connection's MCP server, which `mcp.call` calls.
- A redirect that [Binding](#binding) does not allow fails the request.
- A `connection` secret on a connection without `allow_token_export` fails
  the run at secret resolution, naming the connection. So does one whose
  `options.service` is not one of the connection's services, and one on a
  connection in `pending` or `needs_reconnect` or whose app is `invalid`,
  with `reconnect_required`. No step of such a run starts.

## Examples

Each example runs on a server with workspaces `ops` and `sales`, a Google
app `google-agent` with `agent: true`, a Google app `google-std` without
it, and the connections that [Names in Two Namespaces](#names-in-two-namespaces)
lists. Every connection is `connected`. A DAG in `ops` carries the label
`workspace=ops`.

### Names in Two Namespaces

| Namespace | Connection | App | Services | Account |
| --- | --- | --- | --- | --- |
| `ops` | `work-google` | `google-agent` | `gmail` read | `ops@example.com` |
| `sales` | `work-google` | `google-agent` | `gmail` read | `ops@example.com` |
| `ops` | `ops-mail` | `google-std` | `gmail` write | `ops@example.com` |

- Each `work-google` has its own refresh token. Reconnecting the one in
  `sales` leaves `ops` unchanged.
- Removing `work-google` in `ops` does not revoke its refresh token, since
  `sales` holds the same `account_id` and app.
- Creating a second connection in `ops` for `ops@example.com` on
  `google-agent` warns. The `sales` connection caused no warning.

### `mcp.call` With a Connection

```yaml
labels:
  - workspace=ops
steps:
  - id: unread
    action: mcp.call
    with:
      connection: work-google
      server: gmail
      tool: search_threads
      arguments: { query: "is:unread newer_than:1d" }
```

The run admits. The step calls `https://gmailmcp.googleapis.com/mcp/v1`
with the access token of `ops`'s `work-google`, and its node status records
`work-google` and `ops@example.com`.

### Admission Failures

| DAG in `ops` | Result |
| --- | --- |
| `mcp.call` with `connection: missing` | Fails before its first step, naming `missing` |
| `mcp.call` with `connection: ops-mail` and `server: gmail` | Fails before its first step: the app of `ops-mail` lacks `agent` |
| `mcp.call` with `connection: work-google` and `server: drive` | Fails before its first step: `drive` is not one of the connection's services |
| `mcp.call` with `connection: ${CONN}` | Fails validation: not a literal |
| `mcp.call` with `connection: work-google` and `headers: { Authorization: x }` | Fails validation |
| `http.request` with `connection: ops-mail` and `url: http://gmail.googleapis.com/...` | Fails before its first step: not HTTPS |

A DAG in a workspace without `work-google`, or a DAG without a `workspace`
label when `.global` has no `work-google`, fails before its first step,
naming `work-google`.

### A Broken Connection

`ops`'s `work-google` has its refresh token revoked at Google. 100
scheduled runs then reach an expired token together.

- Google receives one refresh request, which fails with `invalid_grant`.
- The connection becomes `needs_reconnect` once. Each run's step that uses
  it fails with `reconnect_required`, naming `work-google`. Other steps run.
- Each channel that `ops`'s routes reach and that receives connection
  events gets one `connection.needs_attention` message, and no run failure
  message for those runs.
- A reconnect confirmed by the starter sets `connected`, increases
  `generation`, and sends one `connection.restored` per channel.

### Concurrent Refresh

100 runs on one host reach an expired token of `work-google` together.

- One process refreshes. Google receives one refresh request.
- The other 99 do not call Google, and each reads the new token once.
- When Google answers HTTP 503, Google still receives one request, the 99
  fail with that error, and the status stays `connected`.

### Connect From the CLI Over SSH

On a server with `public_url: https://dagu.example.com`:

```text
$ dagu connection add google team-google --workspace ops --services gmail \
    --agent --app google-agent --no-browser
Open this URL to sign in:
https://accounts.google.com/o/oauth2/v2/auth?...
Register this redirect URI in the client: https://dagu.example.com/oauth/callback
Waiting for consent (Ctrl-C to cancel)...
Signed in as ops@example.com. Is this the right account? [Y/n] y
Warning: work-google in ops already holds ops@example.com on google-agent.
  gmail  read  ok  (10 MCP tools)
Connection team-google is ready.
```

`team-google` is created, with the warning, since `work-google` in `ops`
holds the same `account_id` on the same app. A browser with no Dagu session
completes consent. A confirm sent by another
user is refused, and the session stays in `confirm`.

### Token Export

```yaml
labels:
  - workspace=ops
secrets:
  - name: GOOGLE_TOKEN
    provider: connection
    key: work-google
steps:
  - id: list
    run: |
      curl -H "Authorization: Bearer $GOOGLE_TOKEN" https://gmail.googleapis.com/gmail/v1/users/me/profile
```

Without `allow_token_export` on `work-google`, the run fails at secret
resolution, naming `work-google`. With it, `GOOGLE_TOKEN` holds a token
valid for at least 50 minutes, and its value is masked in the step's log.

### Mail

A mail account and `smtp` name their servers. Here `ops-imap` is an
`oauth2` connection in `ops` whose bound hosts are `imap.example.com` and
`smtp.example.com`:

```yaml
labels:
  - workspace=ops
mail_accounts:
  ops@example.com:
    connection: ops-imap
    imap:
      host: imap.example.com
    smtp:
      host: smtp.example.com
smtp:
  connection: ops-imap
  host: smtp.example.com
  username: ops@example.com
```

- Mail actions for `ops@example.com` sign in with `ops-imap`'s token to
  `imap.example.com:993` and `smtp.example.com:465` over TLS, and a
  `mail.send` without `with.mailbox` to `smtp.example.com:587` over
  STARTTLS, each with a verified certificate.
- A server whose host is not one of `ops-imap`'s bound hosts fails the
  step that uses it before the server receives a token.
- Without `host` or `username`, the DAG's `smtp` fails validation.
