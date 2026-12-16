# RFC 037: GitHub Connections

- **Status:** Proposed
- **Date:** 2026-12-16
- **Builds on:** [RFC 034](034-cloud-held-connections.md) (cloud-held
  connections)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5, as RFC 034
  amends it), [RFC 034](034-cloud-held-connections.md) (a second provider,
  and tokens per repository), and Spec 102 (git sync authentication)
- **Affected areas:** `connection` (GitHub provider, repository resources),
  `connection/broker`, `gitsync` (connection authentication),
  `runtime/builtin/git` (`git.checkout`), `cloudaccess` (push notices),
  `service/frontend` (API, git sync dialog), `api/v1`, `ui`, `specs`,
  `docs`, and Dagu Cloud (GitHub App, list and token endpoints, push
  notices)

## Summary

Let a project's git sync and its `git.checkout` steps use a GitHub
repository without a personal access token or a deploy key. A workspace
owner installs Dagu Cloud's GitHub App once in Dagu Console and picks the
repositories it may reach. A server admin then picks one of those
repositories in a project's git sync settings, from a list.

The server asks Dagu Cloud for a token when it needs one. Each token reaches
one repository and lasts an hour; the server keeps nothing that lasts
longer. A push to the synced branch reaches the server through Dagu Cloud
and starts a pull within seconds.

On the server, the GitHub account is an [RFC 034](034-cloud-held-connections.md)
connection with `holder: cloud` and `provider: github`.

## Problem statement

Git sync takes a token or an SSH key per project, and each choice has a
cost:

- A personal access token acts as a person. It stops working when they
  leave, and a classic token reaches every repository they can.
- A fine-grained token expires, within a year under most organization
  policies, and the sync stops on that day.
- A deploy key reaches one repository, but someone makes a key, pastes its
  public half into GitHub and its private half into Dagu, for every
  repository.
- Nothing lists the repositories, so the admin types the URL and the branch.
- Pulls run on an interval, five minutes by default, so a merged change
  waits up to that long.

A team that already connects its servers to Dagu Cloud has no way to say,
once, which repositories its servers may use.

## Goals

1. **One install.** An owner installs the GitHub App once per GitHub
   account or organization, and every server of the workspace can use the
   repositories it picked.
2. **Nothing lasting on servers.** A server keeps tokens that last an hour,
   each for one repository.
3. **No repository content in Dagu Cloud.** Dagu Cloud mints tokens and
   relays push notices. It never reads or writes a repository. Servers talk
   to GitHub directly.
4. **The server decides.** A GitHub account reaches a project only when a
   server admin adds it there, as RFC 034 requires.
5. **Pick from a list.** The git sync dialog lists the repositories the
   account reaches and fills the URL and the branch.
6. **Push, then see it.** A push to a synced branch starts a pull within
   seconds. The interval pull stays, for notices that do not arrive.

## Non-goals

- **GitHub Enterprise Server and `ghe.com`.** Dagu Cloud's app lives on
  github.com.
- **GitLab, Bitbucket, and other hosts.**
- **`http.request`, `mcp.call`, and token export.** Their tokens would need a
  repository that these steps do not name. See [Future
  enhancements](#future-enhancements).
- **Publishing through pull requests.** Git sync pushes to its branch, as
  today.
- **Starting runs on GitHub events.** [RFC 028](028-public-webhook-urls.md)'s
  public webhooks do that.
- **Servers without Dagu Cloud.** They keep token and SSH key
  authentication.

## Design

### Overview

```text
 GitHub                     Dagu Cloud                      server
   |                            |                              |
   |<-- owner installs the app, picks repositories (Console)   |
   |--- installation ---------->| links it to the workspace    |
   |                            |                              |
   |                            |<-- list accounts ------------| admin picks an
   |<-- list repositories --------------------------------------| account and a
   |                            |                              | repository
   |<-- token for one repo -----|<-- token request, on a miss -|
   |--- token, 1 hour --------->|--- token ------------------->|
   |<-- fetch, push --------------------------------------------|
   |                            |                              |
   |--- push event ------------>|--- push notice, relay ------>| pull
```

### Records

A GitHub connection uses RFC 034's metadata:

| Field | Value |
| --- | --- |
| `provider` | `github` |
| `holder` | `cloud`. A GitHub connection is always cloud-held |
| `cloud_account` | The GitHub account's numeric ID, which Dagu Cloud keys the workspace's installation by. It outlives a reinstall, which makes a new installation ID |
| `services` | `repos`, with `read` or `write` |
| Other fields | As RFC 034 states |

Its token state holds the account's login (`acme`), the status, and one
access token per repository. RFC 025's token state already keys access
tokens by resource. A GitHub connection's resource is a repository,
`acme/dags`.

`Connection.Validate` accepts `provider: github` only with `holder: cloud`,
a `cloud_account`, and the `repos` service.

### Services

| Service | Access | GitHub permission |
| --- | --- | --- |
| `repos` | `read` | `contents: read` |
| `repos` | `write` | `contents: write` |

GitHub adds `metadata: read` to every token.

### Tokens

The broker's Dagu Cloud source (RFC 034) asks for a token for one
repository:

```http
POST /api/v1/servers/connections/token
Authorization: Bearer <heartbeat_secret>
{"license_id", "server_id", "provider": "github",
 "account_id": "<GitHub account ID>", "resource": "acme/dags",
 "scopes": ["contents:write"], "min_ttl": 300}

200 {"access_token", "expires_in", "scopes", "account": "acme", "account_id"}
```

- `provider` defaults to `google`, so RFC 034's requests keep their meaning.
- `scopes` holds GitHub permissions as `name:level`, no more than the
  connection's service allows.
- `resource` names one repository the installation reaches. A request
  without it may ask only for `metadata:read`, which lists the installation's
  repositories.
- GitHub's tokens last an hour. Dagu Cloud keeps each one, per installation,
  repository, and scopes, while it outlasts `min_ttl`, as it does for
  Google.
- The broker caches tokens per connection and repository, and many callers
  that reach an expired token cause one request, as RFC 025 states. A
  worker's `git.checkout` asks its coordinator, naming the repository.

Dagu Cloud's answers, beyond RFC 034's:

| Dagu Cloud | Effect on the server |
| --- | --- |
| `not_connected` | The app was uninstalled from the account, or the account was unlinked in Dagu Console. `needs_reconnect`, with Reconnect linking to Dagu Console's GitHub page |
| `resource_not_granted` | The installation does not reach the repository. The pull or step fails, naming the repository and Dagu Console's GitHub page. The status stays |
| `reconnect` | The installation is suspended. `needs_reconnect` until a token request succeeds |

The list endpoint returns GitHub accounts beside Google ones, with
`provider: github`, the login as `account`, and the account ID.

### Git sync

Authentication type `connection` joins `token` and `ssh`:

```json
{"repository": "https://github.com/acme/dags.git", "branch": "main",
 "auth": {"type": "connection", "connection": "github-acme"}}
```

- The connection is one of the project's, with `provider: github`. Saving
  refuses any other connection, and a repository that is not
  `https://github.com/<owner>/<name>`.
- Git sync asks the broker for a token for `<owner>/<name>`, with the
  scopes of the connection's `repos` service: `contents:read`, and
  `contents:write` too when it writes. Saving requires `write` while push
  is on. The broker keeps one token per connection and repository, so
  pulls and pushes share it. It sends the token as HTTPS basic
  authentication with the user `x-access-token`, from memory. The clone's
  configuration holds no credential.
- Removing the connection stops the sync, whose status names the missing
  connection.
- `git_sync` in `config.yaml` keeps `token` and `ssh` only.

### Git sync dialog

1. **Authentication** offers **GitHub** first when the server is connected
   to Dagu Cloud. It lists the project's GitHub connections, and the
   workspace's GitHub accounts from Dagu Cloud that the project does not
   have yet.
2. The admin picks an account, then a repository from the ones it reaches.
   The branch defaults to the repository's default branch. The URL is filled
   in and cannot be typed.
3. Saving adds an account from Dagu Cloud to the project as a connection
   named `github-<login>`, with a number added when the name is taken. Its
   `repos` service is `write` while push is on and `read` otherwise. Turning
   push on later raises an existing connection to `write`; nothing lowers
   it. Then the git sync is saved. Both changes are audited.
4. Without a Dagu Cloud connection, **GitHub** names the license settings
   page that connects one. With no GitHub account in the workspace, it links
   to Dagu Console's GitHub page, and lists again when the window regains
   focus.

The server lists repositories with a `metadata:read` token:
`GET https://api.github.com/installation/repositories`, 100 per page. The
dialog shows up to 1,000, with a filter. Three admin endpoints serve the
dialog:

- `GET /sync/github-accounts?project=`: the accounts, each with its
  connection name when the project has one, its login, account ID, and
  status, and the URL of Dagu Console's GitHub page.
- `GET /sync/github-accounts/{accountID}/repositories?project=`: each
  repository's full name, default branch, and whether it is private.
- `POST /sync/github-accounts/{accountID}/connection?project=` with
  `{"write": true}` or `false`: adds the account to the project as a
  connection, or raises the project's connection to `write`, and returns
  its name. The dialog then saves the git sync naming it.

### `git.checkout`

```yaml
steps:
  - type: git.checkout
    with:
      repository: https://github.com/acme/tools.git
      connection: github-acme
```

- The connection must be the run's project's, through RFC 025's admission.
- The step's token has the connection's access, as git sync's does. `token`,
  `username`, `password`, and `ssh_key_path` are refused beside
  `connection`, as is a repository that is not on github.com.
- The token is masked in the step's logs, as for every connection.

### Push notices

- Dagu Cloud receives the app's `push` events and checks their signature.
  It sends a notice to each server of the installation's workspace that
  asked for a token for that repository in the last 7 days.
- A notice is a call over the server's access connection to the relay, the
  path that Dagu Cloud's MCP calls use: `POST /gitsync/push` with
  `{"repository": "acme/dags", "ref": "refs/heads/main", "after": "<sha>"}`.
  Its assertion has `use: notify` and names no user.
- The server holds the access connection while remote access is on, as
  today, or while a project's git sync uses a GitHub connection with auto
  sync on. With remote access off, the connection serves notices only.
- The server answers `202` at once. It then pulls each project whose git
  sync follows that repository and branch, has auto sync on, and has not
  synced `after` yet. A notice that arrives during a pull waits for it, so
  a burst of pushes causes at most one more pull.
- A notice that does not arrive costs only time: the interval pull catches
  up.

### Dagu Cloud

Dagu Cloud's RFC 028 (GitHub connections) specifies its side:

- A GitHub App named "Dagu Cloud", with `contents: write` and `metadata:
  read`, subscribed to `push`.
- A GitHub page in Dagu Console, for owners: install, change repositories,
  and disconnect.
- The installation is linked to the workspace only after the installer's
  GitHub authorization shows they can reach it. One workspace links each
  GitHub account.
- The list and token endpoints above, and push notices.

## Amendments

**RFC 002.** Goal 5, as RFC 034 amends it, adds: "A git sync that uses a
cloud-held GitHub connection pulls and pushes while its cached token has
more than five minutes left, or while Dagu Cloud answers." Runs never
depend on it: they read DAG files the sync already wrote.

**RFC 034.** The provider is `google` or `github`. A token request names a
`provider` and, for GitHub, a `resource`. The list endpoint returns both
providers.

**Spec 102.** Git sync's authentication gains `connection`, which names a
GitHub connection of the project.

## Security

- **What a compromised Dagu Cloud gives.** Tokens with `contents: write`
  for every repository that a linked installation reaches: source code.
  Owners limit this with GitHub's "Only select repositories". The app asks
  for no other permission, its private key stays in Secret Manager, and
  GitHub records each token's use as the app in the organization's audit
  log.
- **Who gets tokens.** Only a server of the account's workspace, with a
  valid license, server ID, and heartbeat secret. A server admin must add
  the connection to a project, and a `git.checkout` step passes RFC 025's
  admission.
- **How far a token reaches.** One repository, with the least permission
  its use needs, for an hour.
- **Linking.** Dagu Console links an installation only after the person's
  GitHub user authorization lists it, so a forged setup redirect links
  nothing.
- **Notices.** Dagu Cloud signs each one, and a notice only starts a pull
  that the interval would start anyway.
- **Pushes.** Commits keep the author that git sync's settings name; GitHub
  shows the app as the pusher. Branch protection applies to the app as to
  anyone.
- **Secrets on the server.** Access tokens only, in the token state, never
  in a clone, a log, or an API response.

## Failure behavior

| Situation | Behavior |
| --- | --- |
| Dagu Cloud unreachable | Git sync works while its cached token has more than five minutes left, then fails each pull until Dagu Cloud answers. Runs are unaffected |
| App uninstalled, or account unlinked | `needs_reconnect`. The git sync status links to Dagu Console's GitHub page |
| Repository removed from the installation | The next pull fails with `resource_not_granted` |
| Push notice lost | The interval pull catches up |
| Server leaves Dagu Cloud | As RFC 034 states |

## Performance

- **Token requests:** at most one per repository and server in about 55
  minutes while a sync or step uses it.
- **Repository lists:** when the dialog opens or the account changes, one
  request per 100 repositories.
- **Notices:** one call per push to each server that follows the
  repository, and at most one extra pull per burst.
- **Idle cost:** no new periodic task. A server with a GitHub git sync and
  auto sync on keeps one relay connection open, as remote access does.

## Compatibility and rollout

1. **Dagu Cloud:** the app, the GitHub page, and GitHub in the list and
   token endpoints. Requests without `provider` stay Google's.
2. **Dagu:** RFC 034's cloud-held connections, which this RFC builds on,
   then the GitHub provider, git sync's `connection` authentication,
   `git.checkout`, and the dialog.
3. **Push notices:** Dagu Cloud's webhook and calls, the relay's
   `/gitsync/push` path, and the server's handler.

An older server ignores GitHub connections. After a downgrade, a git sync
with `auth.type: connection` fails to authenticate, and its status says so,
until an admin sets a token or an SSH key.

## Verification and acceptance criteria

1. An owner installs the app on an organization with one repository. A
   server admin picks it in a project's git sync dialog, typing neither a
   URL nor a token, and a pull brings the project's DAGs.
2. With push on, publishing a DAG lands a commit on the branch, pushed by
   the app.
3. With auto sync on, a push on GitHub is pulled within 10 seconds.
4. `git.checkout` on a worker clones a private repository through the
   coordinator.
5. A token for repository A cannot read repository B.
6. Removing the repository from the installation fails the next pull with
   `resource_not_granted`, naming Dagu Console's GitHub page.
7. Uninstalling the app makes the next pull fail with `needs_reconnect`.
   Installing it again on the same account restores the connection.
8. No token appears in a clone's configuration, a log, or an API response.

## Alternatives considered

- **Deploy keys that the server makes.** One key per repository, pasted
  into GitHub by hand, with no list and no notices. SSH authentication keeps
  this path open.
- **A GitHub OAuth app with user tokens.** It acts as a person, stops when
  they leave, and reaches every repository they can.
- **A GitHub App that each server creates.** Every server would keep a
  private key that never expires, and set up its own webhook.
- **Dagu Cloud proxies git traffic.** Dagu Cloud would see repository
  contents.
- **Dagu Cloud mirrors the installation's repositories**, as its earlier
  event dispatch integration did. Servers list them directly, so there is
  no mirror to keep in step.

## Future enhancements

- `http.request` and `mcp.call` with a GitHub connection and a named
  repository, such as for GitHub's MCP server.
- Publishing through pull requests.
- GitHub Enterprise Server.
- A GitHub App that a server keeps, for servers without Dagu Cloud.
