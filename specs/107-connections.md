# Spec 107: Connections

A connection is an account or a service that Dagu can use, stored on the server under a name. Someone
signs in once, in a browser, and workflow steps then use the account by its name. No workflow file holds
a password or a token.

## Scope

This spec defines:

- what a connection is, who owns it, which kinds exist, and where its token can go
- how an admin sets up an OAuth app
- how a manager connects an account, repairs the sign-in, and removes the connection
- how a workflow uses a connection, and what Dagu checks, records and masks
- what an operator must plan for: workers, shared storage, messages and the audit log
- the REST API, the CLI, the UI and the permissions of connections

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `mcp.call`, a step that calls one MCP tool | [Spec 098](098-mcp-call.md#connections) |
| `http.request` | [Spec 045](045-http-request.md) |
| `mail.send` and the key `smtp` | [Spec 044](044-mail-send.md) |
| Mail accounts, and the steps that read and sort mail | [Spec 073](073-mailbox-actions.md#authentication) |
| Secrets, and the secret provider `connection` | [Spec 069](069-secrets-providers.md) |
| Connections to model APIs | [Spec 093](093-model-connections.md) |
| MCP servers for AI steps, and MCP connections with a fixed token | [Spec 095](095-mcp-servers.md) |
| Connections that use the identity of the server, such as `aws` | [Spec 116](116-workload-identity.md#identity-connections) |
| Namespaces, and the GitHub accounts of git sync | [Spec 102](102-namespaces.md) |
| Reading connections with the MCP tool `dagu_read` | [Spec 021](021-mcp-read-tool.md#connections) |

## Goal

- A person connects an account once. Workflows refer to it by name.
- The token of a connection goes only to the hosts of that connection.
- When a sign-in stops working, Dagu tells people once, and one new sign-in repairs every workflow.

This step searches a mailbox through the connection `work-google`:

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

Each kind of reader finds their part here:

| You want to | Role | Section |
| --- | --- | --- |
| Register Dagu at Google or another provider | `admin` | [Setting up an OAuth app](#setting-up-an-oauth-app) |
| Connect an account | `manager` | [Connecting an account](#connecting-an-account) |
| Use a connection in a workflow | `developer` | [Using a Connection](#using-a-connection) |
| Run the server and its workers | operator | [Operating the server](#operating-the-server) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Provider**: the kind of account or service that a connection is for, such as `google`.
- **Service**: one product of a provider, such as `gmail`.
- **Token**: the value that Dagu sends to a service to prove its access. It works for a short time, often
  an hour.
- **Refresh token**: the value with which Dagu gets new tokens, so that nobody has to sign in again.
- **Scope**: one permission of a token, such as reading mail.
- **Grant**: the way in which a connection gets its access, such as a sign-in in a browser.
- **OAuth app**, or app: a client that someone registered at a provider for Dagu, with an ID and mostly a
  secret. Many connections can use one app.
- **Bound host**: a host that can receive the token of a connection.
- **Namespace**: a part of a Dagu server with its own DAGs and connections. On a server without
  namespaces, a workspace takes its place ([Spec 102](102-namespaces.md)).
- **Public URL**: the address at which browsers reach the server. It is `public_url` in the
  configuration, or else the URL of the tunnel.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.

## Connections

### Names

A name has 1 to 63 characters: lowercase letters from `a` to `z`, digits and hyphens. It starts with a
letter or a digit. So `work-google` and `2fa-backup` are names, and `Work-Google` and `work_google` are
not.

A name is unique in its namespace, and never changes.

### Ownership

A connection belongs to one namespace. A name in a DAG means the connection of that name in the namespace
of the run, and nothing else.

- Namespaces do not share connections. A second namespace that needs the same account connects it again,
  with a sign-in of its own. A reconnect or a remove in one namespace leaves the other one working.
- OAuth apps belong to the server. A connection in any namespace can use them.
- A namespace that owns connections cannot be deleted. The error names them, and the delete works after
  someone removes them.

On a server without namespaces:

- A DAG with a `workspace` label uses the connections of that workspace. A DAG without the label uses
  those of `global`.
- The connections of `global` are not a fallback. A DAG in the workspace `ops` does not find them.
- A workspace must exist before it gets a connection. While it owns one, it can be neither deleted nor
  renamed.

When a server starts to use namespaces, its connections [move with their
workspaces](102-namespaces.md#what-moves) and keep working.

### Providers

| Provider | For | How Dagu gets access |
| --- | --- | --- |
| `google` | A Google account | A person signs in |
| `mcp` | A remote MCP server | A person signs in, or a fixed token ([Spec 095](095-mcp-servers.md#static-credentials)) |
| `oauth2` | Any other service with OAuth 2.0 | A person signs in, or the app signs in as itself |
| `model` | A model API | An API key, or none ([Spec 093](093-model-connections.md)) |
| `aws`, `gcp`, `azure`, `vault`, `oidc` | A cloud or a service that trusts this Dagu server | No secret ([Spec 116](116-workload-identity.md#identity-connections)) |
| `github` | A GitHub account for git sync | Dagu Cloud holds the access |

The rest of this spec is about `google`, `mcp` and `oauth2`, unless it names another provider.

A `github` connection differs from the others:

- Git sync adds it ([Spec 102](102-namespaces.md#git-sync)). The dialog for a new connection does not
  offer it.
- Only git sync uses it. A run of a DAG that names it fails before its first step.
- Dagu Cloud gives out its tokens. Each token works for one repository.
- When the account loses its access, the connection gets the status `needs_reconnect`. A person repairs it
  in Dagu Console.

### Settings of a connection

| Field | Meaning |
| --- | --- |
| `name` | The name, by the rules above. |
| `app` | The ID of the OAuth app. |
| `grant` | `authorization_code`, the default, is a sign-in in a browser. `device_code` is a [sign-in with a code](#device-code). `client_credentials` is the [app itself](#client-credentials). |
| `services` | For `google`: the services, each with `read` or `write` access. |
| `scopes` | More scopes to ask for. An `oauth2` connection needs at least one. |
| `boundHosts` | More bound hosts. An `oauth2` connection needs at least one. |
| `resource` | For `mcp`: the URL of the MCP server. It never changes. |
| `allowTokenExport` | Whether a DAG can read the token as a secret. Off by default. See [Token Export](#token-export). |

An `mcp` connection has neither `services` nor `boundHosts`, since its token is for its own server only.

A manager can change `services`, `scopes` and `boundHosts` later. New scopes need a [reconnect](#reconnect).

### Connection status

| Status | Meaning | What to do |
| --- | --- | --- |
| `pending` | Nobody has finished the first sign-in. | Connect it. |
| `connected` | The connection works. | Nothing. |
| `needs_reconnect` | The provider refused the refresh token, for example because someone withdrew the access. | [Reconnect](#reconnect) it. |
| `broken` | Dagu cannot read what it stored for the connection. | Remove it and add it again. |

`statusReason` holds the reason, with the error of the provider.

A failure that can pass, such as a network error or a server error at the provider, does not change the
status. The step fails with that error, and its retry policy applies.

[Model connections](093-model-connections.md#connection-status) and [MCP connections with a fixed
token](095-mcp-servers.md#connection-status) have rules of their own for the status.

### Binding

Dagu sends a token only to a bound host. The bound hosts of a connection are the hosts of its services,
its `boundHosts`, and the host of its `resource`.

- An entry of `boundHosts` is a host such as `api.example.com`, or a host with a port. It has no scheme,
  path or wildcard.
- The host of a request must equal the entry. A subdomain does not match.
- An entry without a port matches only the usual port: 443 for HTTPS, 993 for IMAP, and 465 and 587 for
  SMTP.
- Dagu sends a token only over an encrypted connection to a server whose certificate it could verify.
- A redirect gets the token only on the same host and port. Any other redirect fails the request.
- Nothing in a DAG changes the bound hosts: no field, parameter, tool argument or mail address.

### Who can read a token

Dagu stores client secrets, keys and tokens encrypted. After a person enters a secret, no role can read
it back. No API response, command, page, message or audit entry shows a secret or a token.

A token can still reach a workflow author in these ways:

- **Token export.** An admin can allow it for one connection. Then a DAG can read the token as a secret.
- **DAGs on the host of the server.** A step that runs there runs as the user of Dagu, so its author can
  read what Dagu stores on the server, tokens included. A step on a worker cannot.

## Setting up an OAuth app

Google, most OAuth 2.0 services and some MCP servers accept a sign-in only from a client that is
registered with them. An admin registers one there, and adds it to Dagu as an OAuth app. After that,
managers connect accounts with no more help.

An app has these fields:

| Field | CLI option | Meaning |
| --- | --- | --- |
| `provider` | `add google` or `add oauth2` | `google`, `oauth2` or `mcp`. An `mcp` app is added through the API. |
| `clientId` | `--client-id` | The ID from the provider. |
| `clientSecret` | `--client-secret-stdin` | The secret from the provider. A `public` client has none. |
| `clientType` | `--client-type` | `web`, `desktop` or `public`. |
| `clientFile` | `--client-file` | For Google: the JSON file of the client. It replaces the three fields above. |
| `agent` | `--agent` | For Google: whether the client is one for AI agents. |
| `endpoints` | `--authorize-url`, `--token-url`, `--revoke-url`, `--device-url` | For `oauth2` and `mcp`: the URLs of the sign-in server. |
| `tokenAuth` | `--token-auth` | For `oauth2` and `mcp`: how Dagu sends the client secret. `client_secret_basic`, the default, uses a header. `client_secret_post` uses the body. |
| `pkce` | `--no-pkce` | For `oauth2`: a protection of the sign-in, on by default. Turn it off only for a service that rejects it. |
| `authorizationParams` | `--auth-param` | For `oauth2`: more parameters for the sign-in link. |

The values in this table are those of the API. The CLI takes `web` or `desktop` for `--client-type`, and
`basic` or `post` for `--token-auth`. With `--device-code`, it registers a `public` client.

The client type decides how people can sign in:

| Client type | Sign-in | Redirect URI to register at the provider |
| --- | --- | --- |
| `web` | The browser returns to the server | `<public URL>/oauth/callback` |
| `desktop` | The browser returns to the CLI, or the person pastes a URL | An address on `127.0.0.1` |
| `public` | The person enters a code on any device | None |

`dagu connection providers` prints the exact redirect URIs for this server. The UI shows them too, before
the sign-in.

While a connection uses an app, nobody can delete the app or change its client type. The error names the
connections.

### Google apps

The UI and `dagu connection providers` link to the pages of the Google Cloud console and name the APIs to
enable for each service.

Google separates the clients of AI agents from all others. Its MCP servers accept only a client with the
setting "Use this client for an AI-powered agent". For such a client, set `agent`. So two uses of one
account need two apps, and a connection on each:

| Use | App |
| --- | --- |
| Google's MCP servers, in `mcp.call` and Try it | With `agent` |
| Google's REST APIs in `http.request`, and mail | Without `agent` |

When the server has a public URL, Dagu refuses the file of a web client that does not list the redirect
URI of this server. The error names the URI to add.

A Google app in Testing status accepts only its test users, and each sign-in ends after seven days. To
remove both limits, publish the app, or make it Internal.

### OAuth 2.0 services

- `endpoints` always needs `tokenUrl`. A sign-in in a browser also needs `authorizeUrl`, and a sign-in
  with a code needs `deviceUrl`.
- `revokeUrl` is optional. Without it, Dagu cannot end the access at the provider when a connection is
  removed.
- Each URL starts with `https`, or with `http` for the local host. It holds no credential.

`authorizationParams` has at most 16 names, such as `access_type`. A name has at most 64 bytes, and a value
at most 512. These parameters are not secret, since every sign-in link shows them. Dagu refuses a name that
it sets itself, such as `client_id` or `scope`, and a name that looks like a credential.

This command registers an app and connects an account on it:

```text
dagu connection add oauth2 crm --scopes contacts.read --bound-host api.crm.example.com \
    --authorize-url https://login.crm.example.com/authorize \
    --token-url https://login.crm.example.com/token \
    --client-id dagu-prod --client-secret-stdin < secret.txt
```

### When a provider rejects an app

When the provider no longer accepts the ID or the secret of an app, the app gets the status `invalid`, and
`statusReason` tells why. Every connection on the app then fails.

An admin repairs it with a new client ID, client secret, `tokenAuth` or token URL. The connections then
work again without a new sign-in.

## Connecting an account

A manager connects an account on the Connections page, with `dagu connection add`, or through the
[REST API](#sign-in-through-the-api). The steps are the same:

1. The manager chooses the provider, the app and the access. Dagu creates the connection with the status
   `pending`.
2. Dagu shows a sign-in link. The owner of the account opens it and agrees at the provider.
3. Dagu checks the result, and shows the account.
4. The manager confirms the account. The connection is now `connected`.

A manager who finds no fitting app sees what to ask an admin for.

### Confirmation

A sign-in changes nothing until someone confirms it. Runs use the earlier tokens until then.

- Only the person who started the sign-in can confirm it. On a server without authentication, every
  caller of the API can.
- A sign-in ends 10 minutes after its start. A new sign-in of the same connection replaces it.
- The start can name the expected email address. When the provider vouches for that address, Dagu confirms
  without asking. On a reconnect, the account must also be the same one as before.
- Some services name no account. An `oauth2` service names one only when the scopes include `openid`. The
  manager then confirms the sign-in without an account.

The owner of the account can be someone else. When the server has a public URL, the manager can send them
the sign-in link. The owner needs no Dagu login, and the manager still confirms.

### Redirect modes

After the person agrees, the provider sends their browser back to Dagu. The redirect mode is the way back.
Unless someone chooses a mode, Dagu uses the first one in this table that fits the server and the client
type:

| Mode | API value | When it works |
| --- | --- | --- |
| Server callback | `server_callback` | The app is `web`, and browsers can reach the server. |
| Loopback | `loopback` | The app is `desktop`, and the CLI runs on a host with a browser. |
| Paste | `paste` | The app is `desktop`. The browser ends on a page that does not load, and the person pastes its URL into the UI or the CLI. |
| Device code | `device_code` | The app is `public`, and the grant of the connection is `device_code`. |

A mode that does not fit is refused, and no sign-in starts. A caller of the API must always name
`device_code`.

A server without a public URL also accepts the server callback from a browser that reaches Dagu at
`localhost`. A server behind a proxy always needs `public_url`.

### Localhost callbacks

On a server without a public URL, a `web` app that someone adds on the host of the server remembers its
callback address, such as `http://localhost:8080/oauth/callback`. The API shows it as `callbackUri`.

- Sign-ins from that host keep using this address, also after Dagu moves to another port. So the client at
  the provider needs no change.
- During the sign-in, Dagu listens on that address. When another program uses the port, the sign-in does
  not start, and the error names the address.
- A browser outside the container of the server does not count as on the host of the server.

### Device code

With the grant `device_code`, Dagu shows a code and an address. The person opens the address on any
device, such as a phone, and enters the code. This helps when no browser can return to Dagu.

- Only an `oauth2` connection can use it. In the CLI, the option is `--device-code`.
- The sign-in ends when the code expires, and after 10 minutes at the latest.
- One server process waits for at most 16 of these sign-ins at a time. Another start fails with
  `rate_limited`.
- When the server restarts, the sign-in is lost. Start it again.

### Checks after consent

After the person agrees, Dagu checks the sign-in before it shows the account:

| Check | Result |
| --- | --- |
| Did the provider give a refresh token? | Without one, the sign-in fails, unless its token never expires. |
| Did the person grant every scope? | The service shows each missing scope. A reconnect asks for it again. |
| Does each service answer? | Each service shows its own result. A failure names the fix, such as the Google API to enable. |
| Does the namespace have this account on the same client already? | A warning names the other connection. |
| Does the refresh token expire? | When the provider tells the date, Dagu shows it. |

A missing scope, a service that fails and a warning do not stop the sign-in.

### When a sign-in fails

A connection keeps its earlier tokens when a sign-in fails, and a new one stays `pending`. For these errors
of Google, Dagu says what to do. For another provider, it does so for `invalid_client`:

| Error | What Dagu tells the person |
| --- | --- |
| `access_denied` | The person declined, or the app is in Testing status and the account is not one of its test users. Dagu explains how to add one. |
| `admin_policy_enforced` | The Google Workspace of the account blocks the app. Dagu shows the client ID, and where the admin of the Workspace trusts it. |
| `redirect_uri_mismatch` | The redirect URI to register at the provider. |
| `invalid_client` | The client ID or the secret is wrong, or the client was deleted. |

### Google services

A Google connection names its services. `read` asks only for scopes that change nothing. `write` asks for
those and for the scopes in the last column. Each scope starts with `https://www.googleapis.com/auth/`.

| Service | REST host | Scopes of `read` | Added by `write` |
| --- | --- | --- | --- |
| `gmail` | `gmail.googleapis.com` | `gmail.readonly` | `gmail.compose`, `gmail.modify` |
| `calendar` | `www.googleapis.com` | `calendar.calendarlist.readonly`, `calendar.events.freebusy`, `calendar.events.readonly` | `calendar.events` |
| `drive` | `www.googleapis.com` | `drive.readonly` | `drive.file` |
| `docs` | `docs.googleapis.com` | `drive.readonly`, `documents.readonly` | `drive.file`, `documents` |
| `sheets` | `sheets.googleapis.com` | `drive.readonly`, `spreadsheets.readonly` | `drive.file`, `spreadsheets` |
| `slides` | `slides.googleapis.com` | `drive.readonly`, `presentations.readonly` | `drive.file`, `presentations` |
| `chat` | `chat.googleapis.com` | `chat.spaces.readonly`, `chat.memberships.readonly`, `chat.messages.readonly` | `chat.messages.create`, `chat.users.readstate`, `chat.users.spacesettings` |
| `people` | `people.googleapis.com` | `directory.readonly`, `userinfo.profile`, `contacts.readonly` | Nothing |
| `search` | None | `gmail.readonly`, `drive.readonly`, `calendar.readonly`, `chat.messages.readonly`, `chat.spaces.readonly`, `chat.memberships.readonly` | Nothing |

- Each service also has a Google MCP server, whose host is a bound host of the connection too.
- Every Google connection also asks for `openid` and `email`, so that Dagu can show the account.
- `people` and `search` work only for accounts in Google's preview program. Dagu marks them as preview.
- When a new release of Dagu adds a scope to a service, existing connections keep working. The service
  shows the missing scope until a reconnect.

### Client credentials

With the grant `client_credentials`, an `oauth2` connection signs in as the app itself, with no person. The
app needs a client secret.

- Only an admin adds such a connection, or changes its scopes or bound hosts.
- Dagu gets the first token when the connection is created. When that fails, the connection stays
  `pending`, with the error of the provider.
- A reconnect gets a new token, with no sign-in. When it fails, the status stays as it was.
- A change of the scopes drops the old token.
- Such a connection never becomes `needs_reconnect`. When the provider rejects the client, the app becomes
  `invalid`.

### Any MCP server

For an MCP server that follows the authorization rules of MCP, a manager enters only its URL. Dagu asks the
server where and how to sign in, and which scopes it needs. The URL starts with `https`.

Dagu then takes the first of these clients that the sign-in server accepts:

| Client | How to choose it | When it works |
| --- | --- | --- |
| A public document that describes this Dagu server | `client: cimd` | The sign-in server can fetch the document from the public URL of this server. |
| A client that Dagu registers for this connection alone | `client: dcr` | The sign-in server offers registration. |
| An app of the provider `mcp`, added by an admin | `app` | The manager names the app, and the scopes that the server needs. |

- The CLI has the options `--client` and `--app` for this choice. Use `dcr` when the internet cannot reach
  the public URL of this server.
- When neither works, the connection is not created. The error names the redirect URI and the URLs that an
  admin needs to register an app.
- An MCP server that does not publish how to sign in is refused. So is a sign-in server without support for
  PKCE, a protection of the sign-in.
- The search for the sign-in server cannot make Dagu call an address of your internal network, unless the
  MCP server itself is internal.
- A new URL needs a new connection.
- With a `dcr` client, a remove deletes the app in Dagu. The client stays registered at the sign-in server.

### Reconnect

A reconnect is a new sign-in of an existing connection. It repairs `needs_reconnect`, asks for scopes that
are missing, and can change the account. No DAG needs a change.

Dagu then deletes the old refresh token. It does not revoke the token at the provider, since that could
also end the new sign-in. So the old token can stay valid there. When it may be in wrong hands, end the
access of the app in the account at the provider, and then sign in again.

### Import

An import creates an `oauth2` connection from a refresh token that you already have, with no new sign-in.
It suits a mail account that has its token in an `oauth` block of a DAG.

```text
dagu connection import ops-mail --app mail-app --scopes https://mail.google.com/ \
    --bound-host imap.gmail.com --bound-host smtp.gmail.com
```

- The app must exist, and must be the client that the token was issued to.
- Dagu gets a token from the provider with it first. When that fails, nothing is stored.
- A refresh token that a connection on this server holds, or was imported from, is refused.
- The output says to replace each `oauth` block that holds the token with `connection`.

### Remove

A remove deletes the connection, and then revokes its refresh token when the provider supports that.

- While another connection on this server has the same account on the same client, Dagu does not revoke, so
  that the other one keeps working. For Google, all apps of one Google Cloud project count as one client.
- Two connections that name no account count as the same account.
- Dagu cannot see connections on other servers. The question before a remove warns that they can lose
  their access.
- A revoke that fails does not stop the remove. A `broken` connection is removed without a revoke.

## Using a connection

A DAG names a connection in one of these places:

| Where | Key | Defined in |
| --- | --- | --- |
| `mcp.call` | `connection`, and `server` for a Google service | [Spec 098](098-mcp-call.md#connections) |
| `http.request` | `connection` | [Spec 045](045-http-request.md) |
| A mail account | `mail_accounts.<address>.connection` | [Spec 073](073-mailbox-actions.md#authentication) |
| The mail server of a DAG | `smtp.connection` | [Spec 044](044-mail-send.md) |
| A secret | An entry with `provider: connection` | [Token Export](#token-export) |
| The model of an AI step | `connection` | [Spec 093](093-model-connections.md#keys) |
| The tools of an AI step | `mcp_servers` | [Spec 095](095-mcp-servers.md#the-key-mcp_servers) |
| The identity of a step | `identity` | [Spec 116](116-workload-identity.md#use) |

- The name is written out. A reference such as `${params.CONN}` fails validation, and so does one in
  `server`.
- A run gets tokens only for the connections that its DAG names.
- The token of an `mcp` connection works only in `mcp.call` and `mcp_servers`.

A mail account keeps its servers in the DAG, and each of them must be a bound host of the connection. Dagu
does not check that the address belongs to the account of the connection.

```yaml
mail_accounts:
  ops@example.com:
    connection: ops-imap
    imap:
      host: imap.example.com
    smtp:
      host: smtp.example.com
```

### Admission checks

Before the first step, and before it reads any secret, a run checks the connections that its DAG names:

- The connection exists in the namespace of the run.
- `server` is one of the services of the connection. An `mcp` connection takes no `server`.
- A Google service in `mcp.call` uses an app with `agent`.
- A URL that is written out in `http.request` uses HTTPS, and its host is a bound host.
- The kind of the connection fits its use, as the specs of `model`, `mcp` and identity connections state.

When a check fails, no step runs. The error names every connection that failed.

These cases differ:

- `dagu validate` reads no connection. The DAG editor makes these checks and shows the failures as
  warnings.
- A mail account and `smtp` are checked only when something uses them. A DAG that sends no mail runs
  without the connection.
- A DAG whose `workspace` label is malformed, or that names two workspaces, fails these checks on a server
  without namespaces.
- A [workflow test](101-workflow-tests.md) checks no connection.

### Checks at use

These problems fail the step that uses the connection. The other steps of the run go on.

| Problem | What the step reports |
| --- | --- |
| The connection is `pending` or `needs_reconnect`, or its app is `invalid` | The error contains `reconnect required` and names the connection. In `mcp.call`, `detail` is `reconnect_required`. |
| An MCP server answers that the token lacks a scope | In `mcp.call`, `detail` is `insufficient_scope`, and `scope` is the missing scope. |
| `http.request` has a URL from a reference, and the URL does not use HTTPS or is not on a bound host | An error, before it sends anything |
| The host of a mail server is not a bound host | An error, before it sends anything |
| `http.request` or mail uses an `mcp` connection | An error, before it sends anything |

A secret with `provider: connection` is an exception. Secrets are read before the first step, so a
connection that needs a sign-in then fails the whole run.

[Spec 095](095-mcp-servers.md#errors) defines the errors of `mcp_servers`.

### Rejected tokens

When a service rejects a token, Dagu gets a new one and tries once more. This applies to an HTTP answer
401 and to a refused sign-in at a mail server. A second rejection counts as the answer of the service. An
answer 403 causes no new token.

Dagu does not replace a token that is less than a minute old. So a service that rejects every token, for
example because of a wrong user name, does not cause a flood of requests to the provider.

### Token export

A program that a step starts can use a token too. The DAG reads it as a secret:

```yaml
secrets:
  - name: GOOGLE_TOKEN
    provider: connection
    key: work-google
steps:
  - id: profile
    run: |
      curl -H "Authorization: Bearer $GOOGLE_TOKEN" https://gmail.googleapis.com/gmail/v1/users/me/profile
```

- An admin must first set `allowTokenExport` with `PATCH /connections/{name}`. Without it, the run fails
  before its first step.
- The bound hosts do not protect an exported token. The program can send it anywhere.
- The token works for at least 50 minutes, or for half of its normal life when that is shorter. Dagu does
  not replace it during the step.
- A `github` connection and an MCP connection with a fixed token never allow the export.

### Confirmation requests

An MCP server can ask a person to confirm an action before it acts. Dagu never confirms on its own, and a
step cannot wait for a person. So the request is declined, and `mcp.call` fails with
`confirmation_required`.

These ways let the action through:

- Confirm it in Try it, on the page of the connection, or with `dagu connection call`. Save the approval if
  the form of the provider offers that.
- Ask the admin of the provider to change its rules for confirmations.
- Call the REST API of the service with `http.request` instead.

Try it calls the tool a second time. It does not continue the step. So look at its result before you retry
the run, or the action can happen twice.

### Run records

The run page and the REST API show which connections a step used. The step in the API response has these
fields:

| Field | Meaning |
| --- | --- |
| `connection` | The `name` and the `account` of the connection, and `failure` when it gave the step no token. |
| `connectionCause` | For a step that runs child DAGs: the broken connections that made them fail. |
| `mcpConnections` | Each entry of `mcp_servers`, with `name`, `account` and `lastOutcome`: `ok`, or the error of the last call. |
| `mcpCalls` | How many calls the agent made to the tools of `mcp_servers`. |
| `mcpRefused` | How many of these calls Dagu did not send to a server. |

- `failure` is `needs_attention` for a connection that Dagu [sent a message](#events) about, and
  `reconnect_required` for one that is `pending`.
- The MCP fields describe the last attempt of the step. They list at most 32 connections, and the one that
  stopped the start of the step.
- An inline entry of `mcp_servers` has no account.

### Masking

Dagu masks the token of a connection in the logs, the outputs and the status of the step that uses it. This
includes a token that Dagu gets while the step runs, and output that comes from a worker.

Dagu also masks text that looks like a Google token. It does so in the logs of each step that uses a
connection, and of every step in a run with at least one secret.

Dagu does not change a file that a step writes itself, such as the file in `output` of `http.request`. A
token in such a file stays readable.

## Operating the server

### Turning connections off

Connections are on by default. `experimental_connections: false` in the configuration turns them off:

- The API routes, the pages and the MCP targets of connections are gone. `dagu connection` says that the
  server does not serve connections.
- A run whose DAG names a connection fails before its first step. A mail account and `smtp` fail only when
  something uses them.
- Nothing is deleted. Connections work again when the setting is back.
- For a run on a worker, the setting of the coordinator counts.

The run fails with this error:

```text
connection "work-google": connections are not enabled; set experimental_connections: true to use them
```

### Encryption key

Dagu encrypts what it stores for connections with the key in `DAGU_ENCRYPTION_KEY`, or with a key that it
creates in its data directory. A server that loses this key cannot read its connections, and shows them as
`broken`.

### Shared storage

Dagu gets a new token only when something needs one. An unused connection causes no requests.

- When many runs on one host need a new token at the same time, Dagu asks the provider once.
- Hosts that share a data directory also take turns, but storage that is slow to show a change can cause
  an extra request to the provider.
- With several server processes, a browser sign-in can start at one and end at another. An answer in
  [Try it](#try-a-tool-through-the-api) must reach the process that made the call.

### Tool catalog

Dagu keeps the list of tools of each MCP server, for the UI, the editor and AI steps. A list can be up to
10 minutes old. A reconnect, or a new fixed token, makes Dagu read it again.

When a server cannot list its tools, readers get its error. Dagu asks the server again after 30 seconds.

A list has these limits. A list over a limit fails:

| Limit | Value |
| --- | --- |
| Tools | 1,000 |
| Description, input schema and annotations of one tool together | 64 KiB |
| Whole list, for `mcp_servers` and for a connection with a fixed token | 8 MiB, read in 2 minutes |

### Workers

A worker gets as little as its steps need:

- It asks the coordinator for a token, and gets only the token. Refresh tokens, client secrets, model keys
  and fixed MCP tokens stay with the coordinator.
- It gets no token of a connection that the DAG names only in `mcp_servers`. The coordinator makes those
  calls.
- It sends a token only to the bound hosts, as the server does.

The coordinator answers only when all of these are true:

- The run was sent to this worker. The worker proves it with a value that came with the run, or with its
  own certificate. The token that all workers share is not enough.
- The DAG of the run names the connection.
- The connection is in the namespace of the run.

Two rules help to avoid surprises:

- **Upgrade workers before the coordinator.** A worker tells the coordinator which uses of connections it
  supports. A run goes only to a worker that supports all uses in its DAG. When only older workers match,
  the run waits or fails, and the error says to upgrade them. Under a coordinator that is too old, each
  step that uses a connection fails, and the other steps run.
- **Write out the names of child DAGs.** A child DAG whose name comes from a reference, such as
  `dag: mail-${params.team}`, cannot use connections when it runs in the process of its parent. It can when
  it has a `worker_selector`.

### Events

Dagu sends a message when a connection breaks and when it works again:

| Event | When |
| --- | --- |
| `connection.needs_attention` | A connection becomes `needs_reconnect`, or its app becomes `invalid`. |
| `connection.restored` | A connection becomes `connected` again, or its app becomes `ok` again. |

- The message names the connection and the reason, and links to the page where a person reconnects.
  Without a public URL, it names the command `dagu connection reconnect`.
- It goes through the notification routes of the namespace. The message about an app goes to each
  namespace with a connection on it, and names only the connections that this namespace can see.
- A channel gets one message for each change, however many runs fail.
- A channel that gets `connection.needs_attention` gets no failure message for a run that failed only
  because of broken connections. A channel without these events gets every failure message.
- A new channel gets both events. An existing channel keeps the events that someone chose for it.
- The first sign-in sends no message, and neither does a refresh token that expires soon.

### The notification connection

The server can send its notification mail through a connection. This connection belongs to the notification
settings, not to a namespace, and no DAG can use it.

- Whoever can change the notification settings manages it, on the page of these settings, with
  `dagu connection` and `--notifications`, or through the API.
- It uses an `oauth2` app, with the grant `authorization_code` or `client_credentials`. Only an admin adds
  or renews one with `client_credentials`.
- In the mail settings, `connection: true` replaces the password. `host` must be a bound host, and
  `username` is required.
- Its events go through the notification routes of the default namespace, or of the server when it has no
  namespaces. They reach every channel except email, which would need the broken connection.

### Audit

The audit log records:

- each change of a connection or an app, and each import and remove
- each start, confirm and cancel of a sign-in, and each revoke
- each change of a status
- each call of a tool in Try it, without its arguments
- each test of an identity connection ([Spec 116](116-workload-identity.md#testing-an-identity))

It does not record each token that a run gets.

## REST API

| Route | Use |
| --- | --- |
| `GET /connection-providers` | Lists the providers with their services and scopes, and the redirect modes and URIs of this server. |
| `GET /oauth-apps`, `POST /oauth-apps` | List the apps, or add one. |
| `GET`, `PATCH`, `DELETE /oauth-apps/{id}` | Read, change or delete an app. |
| `GET /connections`, `POST /connections` | List the connections by page, or create one. |
| `GET`, `PATCH`, `DELETE /connections/{name}` | Read, change or remove a connection. |
| `POST /connections/{name}/import` | Creates a connection from a refresh token. |
| `POST`, `GET`, `DELETE /connections/{name}/authorization` | Start, read or cancel a sign-in. |
| `POST /connections/{name}/authorization/complete` | Hands over the result of a sign-in in the loopback or paste mode. |
| `POST /connections/{name}/authorization/confirm` | Confirms the account. |
| `POST /connections/{name}/token` | Reconnects a `client_credentials` connection. |
| `POST /connections/{name}/test` | Checks each service. |
| `GET /connections/{name}/tools` | Lists the tools with their input schemas. `server` selects one service. |
| `POST /connections/{name}/tools/{tool}/call` | Tries a tool. |
| `POST /connections/{name}/calls/{id}/confirmation` | Answers the confirmation request of a tried tool. |
| `GET /connection-attention` | Counts the connections that need a person. |
| `GET /connection-templates` | Returns example DAGs that use a connection, as `dagu example` does. |

- The query parameter `namespace` selects the namespace of `{name}`. On a server without namespaces, it is
  `workspace`.
- [Spec 093](093-model-connections.md#rest-api) has the routes for shared model keys and for the models of a
  connection.
- `/notification-settings/connection` has the routes to create, read, remove and sign in the notification
  connection.
- In place of a secret, a response has a flag such as `clientSecretConfigured`. A `PATCH` with a blank
  secret keeps the stored one.
- These routes work only on the server that receives the request. `remoteNode` cannot name another one.
- Two more routes need no Dagu login, and are not under the path of the API. `GET /oauth/callback` receives
  the browser after a sign-in. `GET /oauth/client-metadata.json` is the document that describes this
  server to [MCP sign-in servers](#any-mcp-server). A proxy in front of Dagu must let both through.

Errors have these status codes:

| Status | When |
| --- | --- |
| 400 | A field is wrong, or the redirect mode does not fit. Or the provider refused a sign-in or did not answer it. |
| 403 | The role is too low, or someone else started the sign-in or the call. |
| 404 | The connection, the app or the sign-in does not exist, or connections are turned off. |
| 409 | The name is taken, an app or a workspace is in use, the token is imported already, or the sign-in has ended. Or the connection needs a sign-in first. |
| 413 | The request is too large. |
| 429 | Too many device code sign-ins or tried tools are open. |
| 502 | The provider refused another request or did not answer it, such as a refresh of a token or the search for the sign-in server of an MCP server. |

### Sign-in through the API

In these steps, `...` stands for `/connections/{name}`.

1. `POST .../authorization` starts the sign-in. `mode`, `loopbackRedirectUri` and `expectedAccount` are
   optional. The answer has `session`, which names the sign-in in later requests, the `authorizationUrl` for
   the browser, and the `redirectUri` to register. For a device code, `userCode` and `verificationUri` are
   what the person needs, and `redirectUri` is empty.
2. In the loopback and paste modes, `POST .../authorization/complete` hands over the result: the whole
   `redirectUrl`, or `state` with `code` or `error`.
3. `GET .../authorization?session=` returns the `phase`.
4. `POST .../authorization/confirm` with `session` confirms.

| Phase | Meaning |
| --- | --- |
| `waiting` | The person has not agreed. |
| `confirm` | The person agreed. The answer has `account`, `grantedScopes`, `duplicates`, and `probes`, the result of each service. |
| `connected` | The sign-in is confirmed. |
| `failed` | `reason` is the error of the provider, `expired`, `cancelled` or `replaced`. |

### Try a tool through the API

Try it calls a tool once, outside a run. The answer has `status`:

- `done`, with the `output` that an `mcp.call` step would write
- `confirm`, with the question of the server in `confirmation`, and the ID `call` for the answer. The answer
  has `action`: `accept` with `content`, `decline` or `cancel`.

Only the person who started the call can answer. These limits apply:

| Limit | Value | Beyond it |
| --- | --- | --- |
| Time to answer all questions of a call | 10 minutes | `call_not_found` |
| Wait for the server in one request | 50 seconds | `timeout` |
| Open calls | 4 for each user, 8 for each server process | 429 |
| Arguments, and the content of an answer | 64 KiB | 413 |
| Output | 128 KiB | `too_large` |

## CLI

`dagu connection` calls a Dagu server. `dagu connections` is the same command. The context of the CLI decides
which server it is:

- The local context calls the server that the configuration of this host describes, with its basic auth
  credentials. When that server uses built-in or OIDC login, the CLI says to add a context with an API key.
- A remote context holds an API key for its server. A command then acts in the default namespace of that
  server.

| Command | Use |
| --- | --- |
| `providers` | Lists the providers, their services, and the redirect URIs to register. |
| `add google [NAME]` | Connects a Google account. `--services gmail,calendar:write` names the services. Without `:write`, the access is `read`. |
| `add mcp NAME --url URL` | Connects an MCP server. `--scopes` replaces the scopes that the server asks for. |
| `add oauth2 [NAME]` | Connects another OAuth 2.0 service. It needs `--scopes` and `--bound-host`. |
| `add model [NAME] --preset P` | Adds a model connection. |
| `add aws`, `gcp`, `azure`, `vault` or `oidc` | Adds an [identity connection](116-workload-identity.md#connection-commands). |
| `import NAME` | Creates a connection from a refresh token. |
| `list`, `show NAME` | Show the connections, or one of them. |
| `test NAME` | Checks each service. |
| `reconnect NAME` | Signs in again. |
| `rotate NAME` | Replaces the key of a model connection. |
| `remove NAME` | Removes a connection. |
| `tools NAME` | Lists the tools. `--server` selects one service, and `--json` prints the schemas. |
| `call NAME --tool T` | Tries a tool. `--args` takes its arguments as JSON. |
| `apps list`, `apps remove APP` | List or delete the OAuth apps. |

The options of `add` and `import`:

| Option | Command | Meaning |
| --- | --- | --- |
| `--app` | `google`, `mcp`, `oauth2`, `import` | Uses this app. |
| The [fields of an app](#setting-up-an-oauth-app) | `google`, `oauth2` | Register a new app first. This needs `admin`. |
| `--grant`, `--device-code` | `oauth2`, `import` | Set the grant. `import` takes only `--device-code`. |
| `--client` | `mcp` | `cimd` or `dcr`. |
| `--no-browser` | `google`, `mcp`, `oauth2`, `reconnect` | Prints the sign-in link and does not open it. |
| `--refresh-token-stdin` | `import` | Reads the refresh token from the standard input. |
| `--base-url`, `--auth` | `model` | Set the URL or the kind of authentication of one [protocol](093-model-connections.md#fields). Only the protocols that these options name are then on. |
| `--allowed-model` | `model` | Allows only this model. It can repeat. |
| `--key-stdin`, `--no-key` | `model` | Read the key from the standard input, or set none. `rotate` also takes `--key-stdin`. |

- In the local context, `--namespace` selects the namespace, as for
  [every command](102-namespaces.md#cli). On a server without namespaces, it is `--workspace`.
- On a terminal, `add` asks for what is missing. Without a terminal, it fails and names it.
- No option takes a secret as its value. The CLI reads a secret from the terminal without showing it, or
  from the standard input.
- `reconnect` confirms without asking when the same account signs in.
- An interrupt during a sign-in cancels it, and the earlier tokens stay.
- `remove` asks first, and so does `call` for a tool that is not marked as read-only. `--yes` skips this
  question. It never answers a confirmation request of the MCP server.
- Without a terminal, `remove` needs `--yes`, and `call` declines each confirmation request.

This is a sign-in on a server with a public URL, from a terminal with no browser:

```text
$ dagu connection add google team-google --services gmail --app google-agent --no-browser
Open this URL to sign in:
https://accounts.google.com/o/oauth2/v2/auth?...
Register this redirect URI in the client: https://dagu.example.com/oauth/callback
Waiting for consent (Ctrl-C to cancel)...
Signed in as ops@example.com. Is this the right account? [Y/n] y
  gmail  read  ok  (10 MCP tools)
Connection team-google is ready.
```

## User interface

- **Connections page.** It lists the connections of the namespace with their provider, account and status.
  New connection shows a tile for each provider.
- **Page of a connection.** It shows the status with its reason, the account, the services and the granted
  scopes. It has the buttons Reconnect, Test and Remove, and the tools with Try it. A tool can be copied as an
  `mcp.call` step.
- **Sign-in link.** A manager can copy the link and send it to the owner of the account.
- **Badge.** The navigation item Connections has a badge while a connection needs a reconnect, or while its
  refresh token expires within two days.
- **Warning for the host.** On a server that runs DAGs itself, the page for a new connection says that DAG
  authors can read its tokens.
- **Run page.** A step shows its connection and account. A step that failed with `reconnect_required` has a
  Reconnect button, for a person who can use it.
- **DAG editor.** It completes the names of connections, and the services, tools and arguments of
  `mcp.call`.

The editor also warns about these cases. No warning stops a save:

- a failed [admission check](#admission-checks), or a mail account whose connection does not exist
- an `mcp` connection, or a connection whose app has `agent`, in `http.request` or mail
- an `oauth` block in a mail account or in `smtp`. These blocks are deprecated and keep working.

## Permissions

A role counts in the namespace of the connection.

| Action | Needed role |
| --- | --- |
| See a connection: its name, provider, account and status | `viewer` or higher |
| Name a connection in a DAG | Whoever can edit the DAG |
| Test a connection, list its tools, or try a tool | `developer` or higher |
| Create, connect, reconnect, change, import or remove a connection | `manager` or higher |
| Add a `client_credentials` connection, or change its scopes or bound hosts | `admin` |
| Allow the token export | `admin` |
| Change the access of a `github` connection | `admin` |
| Add, change or delete an OAuth app | `admin` |
| Read the OAuth apps, without their secrets | `developer` or higher on the whole server, or `manager` or higher in any namespace |
| Manage the notification connection | Whoever can change the notification settings: `admin`, or `developer` or higher on a server without namespaces |

A manager can connect an MCP server without an admin, since Dagu finds or registers the client itself.
