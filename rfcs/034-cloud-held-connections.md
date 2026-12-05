# RFC 034: Cloud-Held Connections

- **Status:** Accepted
- **Date:** 2026-12-02
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5 and the
  failure table) and [RFC 025](025-connections.md) (the reserved `holder:
  cloud`)
- **Affected areas:** `connection` (records, admission), `connection/broker`
  (a Dagu Cloud token source), `license` (Dagu Cloud client), `service/frontend`
  (API, Connections page), `cmd` (`dagu connection`), `api/v1`, `ui`,
  `docs`, and Dagu Cloud (connection list and token endpoints)

## Summary

Let a server use a Google account that a workspace owner connected once in
Dagu Console. Dagu Cloud keeps the account's refresh token. A server keeps
none: when a step needs a token, its broker asks Dagu Cloud for a
short-lived access token and calls Google itself, so calendar events and
files never pass through Dagu Cloud.

On the server, such a connection is an ordinary [RFC 025](025-connections.md)
connection with `holder: cloud`. Steps use it through `with.connection`, as
they use any other. Only a server admin can add one, to one project at a
time.

This is the third layer that [RFC 025](025-connections.md#dagu-cloud)
reserved. It amends RFC 002: a step that uses a cloud-held connection needs
Dagu Cloud when its cached access token is about to expire. Nothing else
does.

## Problem statement

A Dagu user who wants a workflow to read a calendar or save a file to Drive
has to bring their own Google OAuth client. RFC 025's wizard makes that
easier, but it still means a Google Cloud project, a consent screen, a
client, and, for an app that stays unverified, either Google's warning
screen or refresh tokens that expire after seven days. Most people stop at
the first step.

Dagu Cloud now has its own Google app, verified by Google for
`calendar.events` on 2026-12-01, with `calendar.calendarlist.readonly` and
`drive.file`, which need no review. A workspace owner connects an account in
Dagu Console without any Google Cloud setup, and Dagu Console already hands
a workspace's servers short-lived access tokens for it. No Dagu release can
use them: RFC 025 reserves `holder: cloud` and refuses it
(`internal/connection/connection.go:129`).

A team with several servers also pays RFC 025's per-server cost: five
servers mean five consents, five reconnects, and five refresh tokens per
account. A connection Dagu Cloud keeps is consented and reconnected once.

## Goals

1. **One consent.** An owner connects an account in Dagu Console once, and
   every server of the workspace can use it.
2. **No refresh token on servers.** A server stores the connection's
   metadata and short-lived access tokens only.
3. **No Google data in Dagu Cloud.** Dagu Cloud refreshes and revokes tokens
   and never calls Google APIs with them. Servers call Google directly.
4. **The server decides.** A cloud connection reaches a project only when a
   server admin adds it there, as RFC 002's goal 4 has servers decide.
5. **Same steps.** `mcp.call`, `http.request`, and token export take a cloud
   connection by name, with RFC 025's binding, admission, masking, and
   failure handling.
6. **Bounded dependency.** Only steps that use a cloud connection depend on
   Dagu Cloud, and only when their cached token is about to expire.

## Non-goals

- **Gmail.** Dagu Cloud's app asks only for Calendar and Drive scopes.
  Gmail's scopes are restricted and need a yearly paid security assessment
  for Dagu Cloud's app. A later change can add a `gmail` preset once Google
  has approved it.
- **Microsoft and other providers.** Dagu Cloud has a Google app only.
- **Mail and SMTP.** They need the `mailbox` or `gmail` scopes, which Dagu
  Cloud's app does not have.
- **Granting through project bindings.** RFC 002 lets a server bind a
  project to a Dagu Cloud project. Dagu Cloud has no projects for servers
  yet, so a server admin adds each connection by hand. See [Future
  enhancements](#future-enhancements).
- **Cloud-wide notifications.** Each server reports its own status changes,
  as RFC 025 does today.
- **Air-gapped servers.** Offline licenses never reach Dagu Cloud.

## Design

### Overview

```text
 Dagu Cloud                     server (data dir)                Google
   |                               |                               |
   |<- owner connects an account, once, in Dagu Console ---------->| consent
   |   keeps address, sub, scopes, sealed refresh token            |
   |                               |                               |
   |<- list the connections -------| admin adds it to a project    |
   |                               |                               |
   |<- token request, on a miss ---|                               |
   |   POST /servers/connections/  |                               |
   |   token: license, sub, scopes |                               |
   |-- refresh with the sealed token ----------------------------->|
   |-- access token, expiry ------>| broker: lock, CAS, cache      |
   |                               |-- step: http.request, ------->|
   |                               |   mcp.call                    |

 worker: asks its coordinator (ResolveConnectionToken), never Dagu Cloud
```

### Records

A cloud connection uses RFC 025's two records.

**Metadata** (`<data_dir>/connections/`), written by a server admin:

| Field | Value |
| --- | --- |
| `name`, `project` | As for any connection. The admin picks them |
| `provider` | `google` |
| `holder` | `cloud` |
| `cloud_account` | New. The Google account's `sub`, which Dagu Cloud keys the workspace's connection by. Required for `holder: cloud`, refused otherwise |
| `services` | A subset of the services the account's granted scopes serve (see [Services](#services)) |
| `app`, `grant`, `subject`, `scopes`, `bound_hosts`, `resource` | Empty. Dagu Cloud owns the client, the grant is its own, and the presets give the hosts |
| `allow_token_export` | As for any connection. Off by default |

**Token state** (`<data_dir>/connection-tokens/`), written only by the
`connection` package, as in RFC 025. For a cloud connection it never holds
a refresh token. It holds the access token, its expiry, `granted_scopes`,
`account`, `account_id` (Google's `sub`), `status`, and `status_reason`, as
Dagu Cloud last reported them.

`Connection.Validate` accepts `holder: cloud` with `provider: google`, a
`cloud_account`, and the empty fields above, and refuses every other
combination.

### Services

A cloud connection serves a preset only when Dagu Cloud's app was granted
that preset's write scopes:

| Service | Granted scopes it needs | Note |
| --- | --- | --- |
| `calendar` | `calendar.events` | `calendar.calendarlist.readonly` lists calendars |
| `drive` | `drive.file` | Only files the workflows create or are given |

The presets' other scopes, such as `drive.readonly` and
`calendar.events.readonly`, are not in Dagu Cloud's app. A request is made
with the granted scopes, never the preset's, and a tool that needs a missing
scope fails with `insufficient_scope`, as RFC 025's `mcp.call` reports it.

Dagu Cloud's client carries Google's AI-powered agent flag, so Google's MCP
presets accept its tokens. Google verified the client with REST calls to the
Calendar and Drive APIs, so the editor does not warn on `http.request` with a
cloud connection, as RFC 025 does for other agent connections. If Google
later requires a separate client for non-agent use, Dagu Cloud adds one and
offers each account through both.

### Adding a connection

Only a server admin adds a cloud connection, in any project, as RFC 025
lets only admins add service accounts: the account belongs to the workspace
owner, and the admin decides which project's DAGs may act as it.

1. The Connections page shows **Add from Dagu Cloud** when the server has an
   online license. The CLI has the same flow:
   `dagu connection add cloud [NAME] --account me@example.com --services
   calendar:write,drive:write [--workspace ops]`.
2. The server lists the workspace's connections from Dagu Cloud: address,
   granted services, status, and who connected it.
3. The admin picks an account, a project, a name (the address's local part
   by default), and services among those it serves.
4. The server asks Dagu Cloud for a first access token. On success it writes
   both records, with `status: connected`. A refusal writes nothing and shows
   Dagu Cloud's reason.

A project can hold several cloud connections, and the same account can be
added to several projects. Each addition is its own connection on the
server; they share Dagu Cloud's one refresh token. Removing a connection on
the server deletes its records and nothing in Dagu Cloud.

Adding and removing a cloud connection, and its status changes, are written
to the server's audit log, as RFC 025 audits other connections. Token
issuance is not audited there. Dagu Cloud records which servers use each
account and when they last asked, and shows it on the Google accounts page.

### Token source

The broker gains a source for `holder: cloud`. It keeps RFC 025's local path
(read the token state, try the connection's lock, read again, write with
CAS) and replaces only the refresh: instead of calling Google's token
endpoint with a refresh token, it calls Dagu Cloud.

```http
POST /api/v1/servers/connections/token
Authorization: Bearer <heartbeat_secret>
{"license_id", "server_id", "account_id": "<sub>",
 "scopes": ["https://www.googleapis.com/auth/calendar.events"],
 "min_ttl": 300}

200 {"access_token", "expires_in", "scopes", "account", "account_id"}
```

- `scopes` are those granted for the services the connection uses. Dagu
  Cloud refreshes with no more than that.
- `min_ttl` is the broker's effective `minTTL` in seconds, as RFC 025
  describes: 300 for steps that use the token in process, and up to half
  the token's lifetime for token export. Dagu Cloud returns the access
  token it keeps while that token stays valid for longer than `min_ttl`,
  and refreshes otherwise, so busy servers do not refresh once per request.
- Run processes cache tokens in memory, coordinators answer workers, and
  100 runs that reach an expired token together cause one request to Dagu
  Cloud, all as in RFC 025.
- A rejected token is reported as RFC 025 describes. The broker then asks
  Dagu Cloud with `"rejected": "<token>"`, and Dagu Cloud refreshes only when
  the rejected token is still the one it keeps.

Dagu Cloud's answers and their effect:

| Dagu Cloud | Effect on the server |
| --- | --- |
| `200` | The access token, `account`, and granted scopes are saved |
| `reconnect` | Google refused the refresh token, for example after the person revoked access. `needs_reconnect`, with Reconnect linking to Dagu Console's Google accounts page. `connection.needs_attention` is sent once, as RFC 025 describes |
| `not_connected` | The account was disconnected in Dagu Console. `needs_reconnect`, with the reason "Disconnected in Dagu Console". Dagu Cloud keys an account by its `sub`, so connecting the same Google account there restores the server's connection |
| `scope_not_granted` | The step fails with `insufficient_scope`. The status stays |
| `needs_plan` | The workspace has no plan or trial. The step fails with that reason. The status stays |
| `401` on the license credentials | The server is disconnected from Dagu Cloud. The step fails, naming the license settings page. The status stays |
| `5xx`, network error | Transient, as a provider's 5xx is in RFC 025. The step's retry policy applies |

A cloud connection in `needs_reconnect` does not fail at once, as RFC
025's connections do. The person reconnects in Dagu Console, which the
server cannot see, so each step still asks Dagu Cloud. Dagu Cloud answers
from its own record without calling Google: it marks an account whose
refresh token Google refused, and answers `reconnect` until the person
connects it again. A `200` is the confirmed reconnect: the status returns
to `connected`, and `connection.restored` is sent once.

The Connections page confirms a reconnect without waiting for a step. When
the listing shows an account connected while a connection to it is in
`needs_reconnect`, the server makes one token request for that connection.

### Listing and status

```http
POST /api/v1/servers/connections/list
Authorization: Bearer <heartbeat_secret>
{"license_id", "server_id"}

200 [{"provider": "google", "account", "account_id", "scopes",
      "status": "connected" | "needs_reconnect", "reason", "connected_by"}]
```

The server calls it for **Add from Dagu Cloud** and when the Connections
page opens, so the page shows Dagu Cloud's status even for a connection no
step has used lately. It never changes a record: only token requests write
the status.

### Dagu Cloud

- **Records.** The `google_connections` table already keeps the address,
  Google's `sub`, the granted scopes, the refresh token sealed with the
  console's secretbox key (purpose `google-connection`), and who connected
  it. A workspace has one row per `sub`, and connecting an account it
  already has updates that row, so a server's `cloud_account` outlives a
  disconnect and reconnect.
- **Endpoints.** The two endpoints above, authenticated as reports are in
  RFC 002's wire contract, for a server of the connection's workspace.
  They replace `POST /api/v1/servers/google/token`, which takes an address
  and has no released client.
- **Plans.** Trial and paid workspaces, as today.
- **What Dagu Cloud sends Google.** Token refreshes and revocations only, as
  today.

### Workers

A worker asks its coordinator through `ResolveConnectionToken`, as for any
connection. The coordinator's broker asks Dagu Cloud. A worker never talks
to Dagu Cloud for tokens and needs no license.

## Amendments

**RFC 002.** Goal 5 becomes:

> **No execution dependency.** An unreachable Dagu Cloud changes nothing
> about how workflows run, except for steps that use a cloud-held connection
> ([RFC 034](034-cloud-held-connections.md)). Such a step needs Dagu Cloud
> when its cached access token has less than the step's `minTTL` left
> (five minutes for most steps), within about an hour for Google.

The summary's "Workflows never depend on Dagu Cloud" gains the same
exception, and the failure table's "Dagu Cloud unreachable" row adds that
steps using a cloud-held connection fail once their cached token has less
than the step's `minTTL` left, and recover with the step's retry policy.

**RFC 025.** The Dagu Cloud section's table marks the cloud-held layer as
specified by RFC 034, and `holder` in the metadata table points here.

## Security

Holding users' refresh tokens makes Dagu Cloud a target. The review RFC 025
asked for:

- **What a stolen database gives.** Sealed refresh tokens, unusable without
  the secretbox key, which Dagu Cloud keeps in Secret Manager apart from the
  database.
- **What a compromised Dagu Cloud gives.** The ability to mint access tokens
  for every connected account, within the scopes it was granted:
  `calendar.events`, `calendar.calendarlist.readonly`, and `drive.file`.
  No Gmail, no full Drive. The scope set is the main limit, and adding a
  scope needs a new Google review.
- **Who gets tokens.** Only a server of the connection's workspace, with a
  valid license, server ID, and heartbeat secret. A server admin must add the
  connection before any DAG can use it, and RFC 025's admission ties each
  use to a declared connection in the run's project.
- **Where tokens go.** RFC 025's bound hosts: the token is sent only to the
  preset's HTTPS hosts. A server logs no token, and masks Google token
  patterns in step logs.
- **Revocation.** Disconnecting in Dagu Console revokes the grant at Google
  and deletes the row. Every server's next request fails with
  `not_connected`, and a cached access token stops working within its
  remaining life, at most about an hour. Deleting the workspace disconnects
  its accounts the same way.
- **Staff access.** Dagu Cloud staff do not read Google user data: it never
  reaches Dagu Cloud. Its privacy policy states this, and the Limited Use
  commitments Google requires.

## Failure behavior

| Situation | Behavior |
| --- | --- |
| Dagu Cloud unreachable | Steps that use a cloud connection keep working until less than their `minTTL` (five minutes in process) is left on the cached token, then fail as transient and retry by policy, as RFC 025's broker does when a refresh fails. Everything else is unaffected |
| Account disconnected or revoked | `needs_reconnect` on each server that uses it, one `connection.needs_attention` per server, and Reconnect links to Dagu Console |
| Server's license released or revoked | Token requests fail with the license reason. Existing connections stay, with their status unchanged |
| Workspace loses its plan | Token requests fail with `needs_plan` |
| Server removed from the workspace | As a revoked license |

## Compatibility and rollout

1. Dagu Cloud: the list and token endpoints, and the servers each account
   is used by on the Google accounts page. The old address-based endpoint
   is removed; nothing released calls it.
2. Dagu: `holder: cloud` and `cloud_account` in records, the broker's Dagu
   Cloud source, the license client calls, **Add from Dagu Cloud** in the
   UI and CLI, and the docs. This builds on RFC 025's connections UI, API,
   and CLI, and ships after them.
3. Dagu Console's Google accounts page and https://dagu.sh/cloud link to the
   docs and name the first Dagu version that can use the accounts.

A server older than step 2 ignores cloud connections, and a record with
`holder: cloud` stays refused there, as today.

## Verification and acceptance criteria

1. An owner connects a Google account in Dagu Console. A server admin adds
   it to a project with **Add from Dagu Cloud**, and an `http.request` step
   with `with.connection` lists calendars and adds an event.
2. The same connection works from a step on a worker, through the
   coordinator.
3. 100 runs that start together with an expired token cause one request to
   Dagu Cloud.
4. Revoking the grant in the Google account makes the next step fail with
   `reconnect_required`, sends `connection.needs_attention` once, and
   reconnecting in Dagu Console makes the next step, or opening the
   Connections page, restore it and send `connection.restored` once.
5. With Dagu Cloud unreachable, a step succeeds while its cached token has
   more than five minutes left, then fails as transient.
6. Token export of a cloud connection gets a token that stays valid for at
   least 30 minutes, even while Dagu Cloud keeps an older one.
7. A `drive` step that needs `drive.readonly` fails with
   `insufficient_scope`, naming the scope.
8. A non-admin cannot add a cloud connection, and a project's DAG cannot use
   another project's cloud connection.
9. No refresh token appears on the server, in its records, logs, or API
   responses.

## Alternatives considered

- **An `oauth` block on steps with `provider: dagu-cloud`** (Dagu PR 4160).
  It duplicated `with.connection`, put refresh tokens and client secrets in
  YAML for its other providers, which RFC 025 rules out, and bypassed the
  broker, admission, and project ownership.
- **A hosted app with server-held tokens** (RFC 025's `kind: hosted`).
  Every server would consent and keep refresh tokens, and Dagu's web client
  secret would have to reach every server. One consent per workspace, and no
  refresh token on servers, are the point of this RFC.
- **Dagu Cloud grants connections to projects.** RFC 025 sketched it, through
  RFC 002's project bindings. Dagu Cloud has no projects for servers yet, so
  it waits for them.
- **Dagu Cloud proxies Google calls.** It would see calendar events and files,
  which Dagu Cloud's privacy policy and Google verification rule out.

## Future enhancements

- Grant a cloud connection to a Dagu Cloud project, so every server project
  bound to it gets the connection without an admin adding it.
- Send `connection.needs_attention` once from Dagu Cloud for every server.
- A `gmail` preset, after Google approves Gmail scopes for Dagu Cloud's app.
- Microsoft accounts, with a Dagu Cloud app for Microsoft.
