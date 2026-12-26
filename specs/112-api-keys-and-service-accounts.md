# Spec 112: API Keys and Service Accounts

An API key lets a program, such as a script or an AI agent, use a Dagu server without the password of a person. A
service account is an identity for such programs. It has a name, a role and API keys of its own, and does not depend
on any person.

## Scope

This spec defines:

- when to use the key of a user, and when a service account
- how to create, limit, replace and delete a key
- what a key can do, and what changes when its owner changes
- how to see who used a key, and what to do when one is stolen
- service accounts in the configuration of the server
- how a program sends a key, and which answers it can get
- the API for keys and service accounts

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Namespaces, and the roles in them | [Spec 102](102-namespaces.md#roles) |
| The sign-in of the MCP server, and what each role can do there | [Spec 020](020-mcp-server.md#signing-in) |
| The stricter rules for calls that come through Dagu Cloud | [Spec 036](036-mcp-execute-tool.md#calls-from-dagu-cloud) |
| DAGs that other agents call through A2A, and who owns a task | [Spec 111](111-a2a-agents.md#access) |
| `dagu nodes` on a remote server, which uses a key | [Spec 088](088-node-inventory.md#commands-on-a-remote-server) |
| Requests for the run history of a service, which take a key as every request does | [Spec 100](100-service-run-history.md#reading-the-history-through-the-api) |
| The other direction: a workflow that signs in to another service | [Spec 107](107-connections.md) |
| The API key of a model provider | [Spec 093](093-model-connections.md#credentials) |

The [design document](../rfcs/036-service-accounts.md) gives the reasons behind service accounts.

## Goal

A program should have only the access that it needs. An admin should be able to replace its key, or stop it, without
touching anything else.

### Example: let a deploy script start a workflow

**1. Create a service account.** On the page **Service Accounts** of the web UI, an admin clicks **Create account**,
enters the name `ci-bot` and chooses the role **Operator**. An operator can start workflows, but not change them.

**2. Create a key.** On the page of the account, the admin clicks **Create key** and enters the name `ci-bot-1`. Under
**Accepted Surfaces**, the admin keeps only **REST API**, the part of Dagu that the script needs. Dagu shows the key
once. The admin copies it to the secrets of the script.

**3. Use the key.** The script starts the workflow `hello`:

```sh
curl -X POST http://localhost:8080/api/v1/dags/hello/start \
  -H "Authorization: Bearer dagu_..." \
  -H "Content-Type: application/json" \
  -d '{}'
```

**4. Dagu answers** with the ID of the run:

```json
{ "dagRunId": "06hT3kQmXz7LpWvR9sNd2B" }
```

The page of this run names `ci-bot` as the one who started it. With a wrong key, the script gets the status `401` and
no run starts.

## Which part to read

| You want to | Read |
| --- | --- |
| Choose between the key of a user and a service account | [When to use a service account](#when-to-use-a-service-account) |
| Create a key | [How to create a key](#how-to-create-a-key) |
| Know what a key can do | [What a key can do](#what-a-key-can-do) |
| Give a key less access | [How to limit a key](#how-to-limit-a-key) |
| Replace a key without an interruption | [How to replace a key](#how-to-replace-a-key) |
| Delete or disable a key, an account or a user | [What happens after a delete or a disable](#what-happens-after-a-delete-or-a-disable) |
| Stop a stolen key | [When a key is stolen](#when-a-key-is-stolen) |
| Find out who used a key | [How to see who used a key](#how-to-see-who-used-a-key) |
| Call Dagu from a program | [How to send a key](#how-to-send-a-key) and [Answers to a refused request](#answers-to-a-refused-request) |
| Manage keys from a program | [Managing keys through the API](#managing-keys-through-the-api) |

## Terms

- **DAG**: a workflow, written in a YAML file. A **run** is one execution of it.
- **Owner**: the user or the service account that a key belongs to.
- **User's key**: a key whose owner is a user. **Account key**: a key whose owner is a service account.
- **Surface**: a way into the server that a key can open: the REST API, MCP or A2A.
- **Role**: a level of rights, from `viewer` up to `admin`.
- **Access**: all roles of a key, an account or a user, and where each role counts.
- **Namespace**: a part of the server with its own DAGs and runs. [Spec 102](102-namespaces.md) says when namespaces
  are on.
- **Workspace**: while namespaces are off, a named group of DAGs. A DAG joins it with the label `workspace`.
- **Built-in sign-in**: Dagu keeps the users itself. This is the default, and the value `builtin` of `auth.mode` in the
  configuration of the server.

API keys and service accounts need the built-in sign-in.

## For admins

### When to use a service account

| Question | Service account | User's key |
| --- | --- | --- |
| Who uses it? | A shared program: a CI job, a bot, an agent of a team | The scripts and tools of one person |
| Whose name do runs and the audit log show? | That of the account | That of the user |
| Where is the access set? | On the account, once for all its keys | On each key |
| What happens when the person leaves? | Nothing | The key stops when the user is disabled or deleted |

A service account cannot sign in to the web UI. An API key cannot either, whoever its owner is.

### How to create a key

**For a service account.** Create the account on the page **Service Accounts**, then create the key on the page of the
account. The page **API Keys** can do both in one step: **Create API Key**, then **Service account** under **Owner**.

**For a user.** On the page **API Keys**, click **Create API Key** and choose **User owned**. The form asks for the user
and for the access of the key.

- **The full key appears only once**, right after you create it. Dagu cannot show it again. Afterwards, the pages show
  only its first characters.
- **Limits.** An account has at most 10 keys. An expired key counts until you delete it. The number of users' keys has
  no limit.
- **Names.** Two keys cannot have the same name, also when they have different owners. The names of accounts are unique
  too, and there `CI-Bot` and `ci-bot` count as the same name.
- **Changes.** You can change the name, the description and the surfaces of a key later. An account key always stays
  with its account. An admin can give a user's key to another user.

### What a key can do

#### Roles

Each role can also do everything that the roles above it can do:

| Role | What it allows |
| --- | --- |
| `viewer` | See DAGs, runs and logs |
| `operator` | Start, stop and retry runs |
| `developer` | Create, change and delete DAGs |
| `manager` | Read the audit log, when the role is server-wide. While namespaces are on, [manage some keys](#who-can-manage-keys). |
| `admin` | Everything, also users, keys and the settings of the server |

[Spec 020](020-mcp-server.md#what-each-role-allows) has the same list for MCP, and
[Spec 102](102-namespaces.md#roles) lists the roles that settings need.

**A key that can change DAGs can run any command.** With the role `developer` or higher, a program can write a DAG and
start it. Its commands run with the rights of the Dagu process.

#### An account key

An account key has no access of its own. It has the access of its account, and all keys of the account have the same.
When you change the access of the account, the next request with any of its keys already follows the change.

The keys also share one identity. Runs that `ci-bot-1` and `ci-bot-2` start both show `ci-bot`.

#### A user's key

A user's key has its own access, but never more than its owner has at that moment. In each place, the lower of the two
roles counts. When one of them has no role there, the key has none.

| Access of the user | Access of the key | What the key can do |
| --- | --- | --- |
| `viewer` | `developer` | What a `viewer` can do |
| `developer` | `viewer` | What a `viewer` can do |
| `operator` in the namespace `payments` | `developer` in `payments` and in `infra` | What an `operator` can do in `payments`, and nothing in `infra` |

- Dagu checks this at each request, so a change to the user counts at once.
- The key keeps its own access. When the user gets a higher role again, the key can do more again, up to its own access.
- The roles that a user has through [groups](102-namespaces.md#roles-from-groups) count too.
- When either role comes only from the [fallback grant](102-namespaces.md#access-after-migration), the key counts as
  `viewer` there.
- The page **API Keys** marks such a key with **Limited by the owner's access**, and shows both roles.

### How to limit a key

#### To one use

The surfaces of a key decide which parts of the server it opens:

| Surface | Value in the API | Opens |
| --- | --- | --- |
| **REST API** | `rest_api` | The REST API, the `dagu` CLI with a remote context, and the connection from another Dagu server |
| **MCP** | `mcp` | The [MCP server](020-mcp-server.md), for AI agents |
| **A2A** | `a2a` | DAGs that are [published as A2A agents](111-a2a-agents.md) |

A key has at least one surface, and does not work anywhere else. The UI selects REST API and MCP for a new key. A key
has A2A only when somebody chose it. Keys from before surfaces existed open the REST API and MCP.

Surfaces limit the way in. What the key may do there depends on its role.

#### To one place

By default, a role is server-wide: it counts for all DAGs. The server decides which smaller places there are:

| Namespaces | How to limit the access | What the key or the account can still do elsewhere |
| --- | --- | --- |
| On | Choose no server-wide role, and add a role for each namespace | Nothing. The other namespaces do not exist for it. |
| Off | Choose the workspaces, with a role for each | See the DAGs that belong to no workspace. The other workspaces are hidden. |

The role `admin` is always server-wide. For an account key, set the limit on the account.

#### In time

A key can have an expiry time. From this time on, it no longer works. The key stays in the list, marked as expired,
until you delete it.

The forms in the web UI have no field for the expiry. Through [the API](#fields-of-a-key), you can set it for a new key,
and change or remove it later. In the UI, only **Rotate** sets one, on the old key.

### How to replace a key

**An account key** has the action **Rotate**, on the page of the account and on the page **API Keys**. The old and the
new key work side by side, so that no request fails while you change the program:

1. Click **Rotate**. The form suggests a name and a description for the new key, and an expiry for the old one in 7
   days. You can change all three.
2. Copy the new key. It has the same account and the same surfaces.
3. Give the new key to the program before the old one expires.

- **The old key can only expire earlier than before, never later.** When it already expires within 7 days, the form
  suggests that time.
- **An expired key cannot be rotated.** Create a new key instead.
- **With 10 keys, Rotate is refused, and nothing changes.** Delete a key first.
- **Sometimes only the new key is created**, and the old one gets no new expiry. The UI then shows the new key, and says
  that the old one was not set to expire, or that its expiry is not known. Delete the old key when the program no longer
  uses it.

**A user's key** has no Rotate. Create a second key with the same access, change the program, and delete the first one.

### What happens after a delete or a disable

| You | What stops | What stays |
| --- | --- | --- |
| Delete a key | This key | The account, also when it has no other key, and the other keys |
| Disable an account | All its keys | The account and its keys. When you enable it again, the keys that have not expired work again. |
| Delete an account | The account and all its keys, for good | Its runs, A2A tasks and entries in the audit log |
| Disable a user | All keys of this user | The keys stay in the list. They work again when you enable the user. |
| Delete a user | All keys of this user, for good | The keys stay in the list until you delete them. A new user with the same name does not get them. |
| Delete or disable the person who created a key or an account for somebody else | Nothing | Everything. This person may still know the key, so [replace it](#how-to-replace-a-key). |
| Delete a [namespace](102-namespaces.md#delete) | All roles in it. An account or a user's key without any other role is deleted. | Accounts and keys that have another role |

- **From the next request.** A delete, a disable and an expiry count for each new request. A request that Dagu is
  already answering goes on. [Spec 102](102-namespaces.md#live-updates) says when an open event stream closes.
- **Runs go on.** Runs that a key has started do not stop when the key does.

### When a key is stolen

Whoever has the key can do everything that its access allows, from any place that reaches the server. This lasts until
the key expires, or until somebody stops it. How bad it is depends on the role:

| Role of the key | What the thief can do |
| --- | --- |
| `viewer` | Read DAGs, runs and logs |
| `operator` | Also start and stop runs |
| `developer`, `manager` | Also run any command with the rights of the Dagu process, and read what this process can read |
| `manager` in a namespace, with the REST API | Also create accounts and keys that open this namespace |
| `admin`, with the REST API | Also create users, accounts and keys with any access |

What to do:

1. **Delete the key.** When you do not know which key of an account it is, disable the account. This stops all its keys.
2. **Stop the runs** that the thief started. They go on without the key.
3. **Look for what the thief left behind.** [Filter the audit log](#how-to-see-who-used-a-key) by the ID of the key.
   Look for new users, accounts and keys, and for changed DAGs. A key that the thief created keeps working after you
   delete the stolen one.
4. **Change other secrets.** When the key had the role `developer` or higher, count all secrets that the server can read
   as stolen too.
5. **Create a new key** for the program. Do not use [Rotate](#how-to-replace-a-key) for a stolen key, since it lets the
   old key work for a while.

### How to see who used a key

| Place | What it shows |
| --- | --- |
| The column **Last Used** on both pages | The time of the last request, exact to about one minute. A request that failed only because of its surface or the role counts too. |
| The page of a run | The name of the account or the user that started it |
| The audit log | Changes and started runs through the REST API, and calls through MCP and A2A, with the owner, the key and the network address |

An audit entry has the name and the ID of the key as its credential. The filter **Credential ID** finds all entries of
one key.

- **License.** The server needs an active Dagu license or trial for the audit log. Without one, it records no entries,
  and a later license does not bring them back.
- **Role.** To read the audit log, you need the server-wide role `manager` or `admin`.
- A successful read through the REST API leaves no entry. Only **Last Used** shows it.

#### Entries about keys and accounts

These entries have the category `api_key`. No entry has the key itself:

| Event | Action |
| --- | --- |
| An account is created, changed or deleted | `service_account_create`, `service_account_update`, `service_account_delete` |
| An account is disabled or enabled | `service_account_disable`, `service_account_enable` |
| A key is created, changed or deleted | `api_key_create`, `api_key_update`, `api_key_delete` |
| A request with a key to the REST API or A2A is refused | `api_key_request_denied` |

- **Two entries for one request.** This happens when a request disables an account and also changes something else, and
  when a request to `/api-keys` creates or changes the account of a key.
- **Deleting an account** leaves one entry, and none for its keys.
- **Deleting a namespace** leaves an entry for each account that is deleted with it. It names the user who deleted the
  namespace. After `dagu namespace delete`, this is the user of the operating system.
- **Refused requests to the MCP server** have the category `mcp` and the action `mcp.request.denied`.
- **Refused requests.** The detail `denial_reason` is `api_key_surface_denied` when the key does not have the surface,
  and the entry then names the key. It is `auth_failed` for an unknown, expired or disabled key. These entries do not
  tell the three apart, and do not name the key.

### Who can manage keys

An admin manages all keys and accounts. While namespaces are off, nobody else does.

While namespaces are on, a `manager` of a namespace can manage some of them too:

| Key or account | Who manages it |
| --- | --- |
| An account whose only roles are in namespaces where the person is `manager` | This manager |
| A user's key with only such roles | This manager, when the key is their own |
| Anything with a server-wide role or a role in a workspace | Only admins |

- **What you cannot manage, you do not see.** It is not in any list, and a request for it gets `404`.
- **Nobody can give more than they manage.** A manager cannot give an account or a key a role that would take it out of
  their hands.
- **Other people have no access at all.** They cannot create or delete their own keys. An admin does it for them.
- **An account can manage keys too**, when it has one of these roles.

### Accounts from the configuration

An admin can also declare service accounts in the configuration of the server, each with one key. This suits a server
that a tool sets up:

```yaml
auth:
  builtin:
    service_accounts:
      - name: ci-bot
        description: Starts the deploys
        role: operator
        allowed_surfaces: [rest_api]
        api_key_file: /run/secrets/ci-bot-key
```

| Field | Required | Meaning |
| --- | --- | --- |
| `name` | Yes | The name of the account and of its key. Two entries cannot have the same name, also not in another case. |
| `description` | No | At most 500 characters |
| `role` | Yes | A server-wide role. These accounts cannot be limited to a namespace or a workspace. |
| `allowed_surfaces` | Yes | At least one [surface](#to-one-use) |
| `api_key_file` | Yes | A file with the full key: `dagu_`, and then 32 to 67 letters, digits, `-` or `_`. A line break at the end does no harm. |

**At each start**, Dagu makes the accounts match the entries:

| Change in the configuration | Effect |
| --- | --- |
| A new entry | Dagu creates the account with its key. The key does not expire. |
| Another description, role or surface | The account and its key take it |
| Another key in the file | It replaces the old key at once. The two never work side by side. |
| Another name | The old account is deleted, and a new one is created. Only a change of upper and lower case keeps the account. |
| An entry is removed | The account and its key are deleted |

**In the UI and the API**, you can only disable and enable such an account. Any other change gets `403`. The setting
survives a restart. The pages mark the account and its key with **Managed by Config**.

**Dagu does not start** in these cases. The error names the entry, and never shows the key:

- An entry is not valid, or its key file is missing or empty.
- Two entries have the same name or the same key.
- An account that was not created from the configuration has the name of an entry.
- Another key has the name or the key of an entry.

When only a name or a key is already in use, Dagu may have changed the accounts of other entries before it stopped.

Changes from the configuration leave no entry in the audit log. The log of the server has them.

### Several servers with one data directory

- **New keys need a restart.** A running server accepts a key that another server created only after it restarts.
- **A delete, a disable and an expiry** count on all servers at once.
- **All servers need the same entries** in `service_accounts`. Otherwise, each start undoes the accounts of the others.

### Upgrade from before v2.29

Service accounts exist since v2.29. The first start after the upgrade prepares the older keys:

- **Every key without a user as its owner gets a service account of its own**, with the name and the access of the key.
  When the name is taken, Dagu adds `-2`, `-3` and so on.
- **These keys keep working.** Their earlier runs, A2A tasks and audit entries belong to the new account.
- **A very old key, which names no kind of owner,** becomes an account key too. The API marks it with
  `migratedAsServiceAccount: true`.
- **A user's key can lose access.** From now on, it can do [no more than its owner](#a-users-key).
- **A key whose stored access is not valid** gets no account and stops working. The log of the server names it.

When Dagu cannot store the new accounts, the server does not start.

When you turn on namespaces later, the access of an account changes as
[Spec 102](102-namespaces.md#access-after-migration) says for all keys.

### Downgrade to an older version

**To a version before v2.29.** It ignores three limits: the access of the owner, a disabled account or user, and the
expiry. **Keys that you stopped work again.** Before the downgrade:

1. Delete all expired keys, all keys of disabled accounts, and all keys of disabled or deleted users.
2. For each user's key with the mark **Limited by the owner's access**, set its access to the lower one that the page
   shows. Delete the key when no access is left.

Do not change account keys in the older version. After the next upgrade, such a change is lost, or the key has a new
account of its own.

**To a version before v2.31.** It does not know [accounts from the configuration](#accounts-from-the-configuration),
and lets people change them. After such a change, v2.31 and later do not start. Delete this account in the older
version, and Dagu creates it again. A new name is not enough.

## For authors of programs

### How to send a key

Send the full key in the header `Authorization`:

```text
Authorization: Bearer dagu_...
```

| Client | How it sends the key |
| --- | --- |
| A program that calls the REST API | In the header |
| An MCP client | In the header, or [in the address](020-mcp-server.md#signing-in) as `/mcp?token=dagu_...` |
| A client of the event stream `/api/v1/events/stream` | In the header, or in the address as `?token=dagu_...` |
| An A2A client | In the header |
| The `dagu` CLI | From a remote context. `dagu context add prod --server https://dagu.example.com/api/v1` asks for the key. |

- Prefer the header. An address can end up in the logs of a proxy.
- When a request has a header and a `token` in the address, only the header counts.
- A [webhook](102-namespaces.md#webhooks) takes its own token, not an API key.

### Answers to a refused request

Dagu checks a key in this order. The first check that fails decides the answer:

| Check | REST API | MCP | A2A |
| --- | --- | --- | --- |
| The key exists, has not expired, and its owner exists and is not disabled | `401` | `401` | `401` |
| The key has the surface | `403` | `403` | `401` |
| The role allows the request | `403`, or `404` for something that the caller cannot see | An [error of the tool](020-mcp-server.md#errors) | The [errors of A2A](111-a2a-agents.md#errors) |

- **`401` never gives the reason.** A wrong key, an expired key and a key with a disabled owner all get the same answer.
  On the REST API and MCP, it has no body. Do not try again with the same key. Ask an admin.
- **The two `403` differ in the body.** A missing surface gives a plain text, not JSON. A role that is too low gives
  the usual error of the REST API:

```text
API key is not allowed for this surface
```

```json
{ "code": "forbidden", "message": "Insufficient permissions" }
```

A server with another sign-in does not know API keys. With `auth.mode: basic`, a request with a key gets `401`. With
`auth.mode: none`, Dagu does not look at the key, and everyone who reaches the server is an admin.

### Managing keys through the API

The routes are under `/api/v1`. A program calls them with a key that has the surface `rest_api`, and that belongs to
somebody [who can manage keys](#who-can-manage-keys). Create this first key in the web UI. Without the built-in sign-in,
the routes answer `403`.

#### Example: an account for one namespace

This request creates an account that can start runs in the namespace `payments`, and has no access to anything else:

```sh
curl -X POST http://localhost:8080/api/v1/service-accounts \
  -H "Authorization: Bearer dagu_..." \
  -H "Content-Type: application/json" \
  -d '{
    "name": "payments-bot",
    "role": "viewer",
    "workspaceAccess": { "all": false, "grants": [] },
    "namespaceGrants": [{ "namespace": "payments", "role": "operator" }]
  }'
```

The answer has the new account in `serviceAccount`. Put its `id` into the variable `ACCOUNT_ID`. The second request
creates a key with an expiry:

```sh
curl -X POST "http://localhost:8080/api/v1/service-accounts/$ACCOUNT_ID/keys" \
  -H "Authorization: Bearer dagu_..." \
  -H "Content-Type: application/json" \
  -d '{
    "name": "payments-bot-1",
    "allowedSurfaces": ["rest_api"],
    "expiresAt": "2027-12-31T23:59:59Z"
  }'
```

The answer has the full key in `key`. No later answer has it again:

```json
{
  "apiKey": {
    "id": "5f0c2a9e-7d41-4b8e-9c36-1e2f3a4b5c6d",
    "name": "payments-bot-1",
    "keyPrefix": "dagu_Xa3",
    "allowedSurfaces": ["rest_api"],
    "attributionClass": "service_account",
    "serviceAccountName": "payments-bot",
    "expiresAt": "2027-12-31T23:59:59Z",
    "expired": false
  },
  "key": "dagu_..."
}
```

This answer is shortened. [Fields of a key](#fields-of-a-key) lists the rest.

#### Requests

| Request | Purpose | Answer |
| --- | --- | --- |
| `GET /service-accounts` | List the accounts by name | `200` with `serviceAccounts` |
| `POST /service-accounts` | Create an account. Required: `name`, `role` | `201` with `serviceAccount` |
| `GET /service-accounts/{id}` | Read an account and its keys, the oldest first | `200` with `serviceAccount` and `apiKeys` |
| `PATCH /service-accounts/{id}` | Change, disable or enable an account | `200` with `serviceAccount` |
| `DELETE /service-accounts/{id}` | Delete an account and its keys | `204` |
| `POST /service-accounts/{id}/keys` | Create a key. Required: `name`, `allowedSurfaces` | `201` with `apiKey` and `key` |
| `PATCH /service-accounts/{id}/keys/{keyId}` | Change a key | `200` with `apiKey` |
| `DELETE /service-accounts/{id}/keys/{keyId}` | Delete a key | `204` |
| `GET /api-keys` | List all keys, of users and of accounts | `200` with `apiKeys` |
| `POST /api-keys` | Create a [user's key](#the-api-keys-requests). Required: `name`, `role`, `allowedSurfaces`, `attributionClass` | `201` with `apiKey` and `key` |
| `GET /api-keys/{keyId}` | Read a key | `200` with `apiKey` |
| `PATCH /api-keys/{keyId}` | Change a key | `200` with `apiKey` |
| `DELETE /api-keys/{keyId}` | Delete a key | `204` |

- A field that a `PATCH` leaves out stays as it is.
- The keys of a disabled account can still be changed and deleted.
- A refused request changes nothing.

#### Fields for the access

Accounts and users' keys have the same three fields:

| Field | Meaning |
| --- | --- |
| `role` | `viewer`, `operator`, `developer`, `manager` or `admin` |
| `workspaceAccess` | `{"all": true}` makes `role` server-wide. `{"all": false, "grants": [...]}` limits the access to the workspaces in `grants`, each as `{"workspace": "sales", "role": "operator"}`. |
| `namespaceGrants` | The roles in namespaces, each as `{"namespace": "payments", "role": "operator"}`. Dagu ignores this field while namespaces are off. |

- **Without `workspaceAccess`, `role` is server-wide.** This is also the case when the request has `namespaceGrants`. To
  limit the access to namespaces, send `"workspaceAccess": {"all": false, "grants": []}` too, as in the example.
- **With `"all": false`, `role` must be `viewer`.** At least one grant is then required, for a workspace or a namespace.
- **With `"all": true`, `grants` must be empty.**
- **A grant** cannot have the role `admin`. Each workspace and each namespace can appear only once.
- **Hidden namespaces.** Answers leave out grants in namespaces that the caller cannot see.
- **Old name.** Until v3.1, `projectGrants` works as [Spec 102](102-namespaces.md#old-names-from-before-the-rename)
  says.

#### Fields of an account

| Field | Can be set | Meaning |
| --- | --- | --- |
| `id` | No | Never changes |
| `name` | Yes | 1 to 64 characters, without spaces at the start and the end. Unique, ignoring case. |
| `description` | Yes | At most 500 characters |
| [Access](#fields-for-the-access) | Yes | The access of the account and of all its keys |
| `disabled` | With `PATCH` | `true` stops all keys of the account. A new account is enabled. |
| `managedBy` | No | `config` for an [account from the configuration](#accounts-from-the-configuration) |
| `keyCount` | No | The number of keys, with the expired ones |
| `lastUsedAt` | No | The last use of any of its keys |
| `createdAt`, `createdBy`, `updatedAt` | No | When and by whom the account was created, and the last change |

#### Fields of a key

| Field | Can be set | Meaning |
| --- | --- | --- |
| `id` | No | Never changes |
| `name` | Yes | 1 to 100 characters. Unique among all keys. |
| `description` | Yes | At most 500 characters |
| `allowedSurfaces` | Yes | At least one of `rest_api`, `mcp` and `a2a`, each only once |
| `expiresAt` | Yes | The [expiry](#in-time), such as `2027-12-31T23:59:59Z`. Without it, the key does not expire. |
| `expired` | No | `true` from `expiresAt` on |
| `attributionClass` | With `POST /api-keys` | The kind of owner: `user_owned` or `service_account` |
| `ownerUserId` | For a user's key | The ID of the user |
| `ownerUsername` | No | The name of the user |
| `serviceAccountId` | No | The ID of the account. It never changes. |
| `serviceAccountName` | Through `/api-keys` | The current name of the account |
| `serviceAccountManagedBy` | No | `config` for the key of an [account from the configuration](#accounts-from-the-configuration) |
| `migratedAsServiceAccount` | No | `true` for a key that [named no kind of owner](#upgrade-from-before-v229) before the upgrade |
| [Access](#fields-for-the-access) | For a user's key | The own access of a user's key. For an account key, that of its account. |
| `effectiveAccess` | No | For a user's key: what it can do now, after the [limit of its owner](#a-users-key). It has the three fields of an access. Absent while the user is disabled or deleted. |
| `keyPrefix` | No | The first 8 characters of the key |
| `lastUsedAt` | No | The [last use](#how-to-see-who-used-a-key) |
| `createdAt`, `createdBy`, `updatedAt` | No | When and by whom the key was created, and the last change |

**Setting `expiresAt`.** For a new key, the time must be in the future. A `PATCH` takes any time: one in the past ends
the key at once, and `null` removes the expiry. The year must be from 1 to 9999.

**Replacing a key.** To do what [Rotate](#how-to-replace-a-key) does, create a new key for the account, and then set
`expiresAt` of the old one with a `PATCH`.

#### The `/api-keys` requests

These requests work with the keys of users and of accounts.

**A user's key.** Send `"attributionClass": "user_owned"` and the `ownerUserId` of a user who is not disabled. An admin
can later change `ownerUserId`, to give the key to another user. While the user is disabled or deleted, you can only
delete the key or give it to another user.

**An account key.** Send `"attributionClass": "service_account"`. This always creates a new account too, with the access
from the request. Its name is `serviceAccountName`, or else the name of the key, cut to 64 characters. When the name is
taken, Dagu adds `-2`, `-3` and so on. For another key of the same account, use `POST /service-accounts/{id}/keys`.

A `PATCH` of an account key works like this:

| Changed field | Effect |
| --- | --- |
| `name`, `description`, `allowedSurfaces`, `expiresAt` | Changes the key |
| `role`, `workspaceAccess`, `namespaceGrants`, `serviceAccountName` | Changes the account, when this is its only key. Otherwise, the answer is `409`, and names the account. |
| `ownerUserId` | Ignored |

- `attributionClass` cannot change, for any key. The answer is `400`.
- A field with its current value is not a change.
- A `DELETE` deletes only the key. The account stays, also without a key.

#### Errors of the management requests

An error has a `code` and a `message`:

| Status | `code` | Cause |
| --- | --- | --- |
| `400` | `bad_request` | A name, a description, an access, a surface or an expiry is not valid |
| `400` | `bad_request` | A grant for a namespace that does not exist or that the caller cannot see, with the same answer for both. Also a grant for a namespace that is being deleted. |
| `400` | `bad_request` | The user in `ownerUserId` does not exist or is disabled. A `PATCH` also fails when this is true of the current user of the key. |
| `403` | `forbidden` | The caller cannot manage any keys |
| `403` | `forbidden` | The result would be an account or a key that the caller cannot manage |
| `403` | `forbidden` | The account comes from the [configuration](#accounts-from-the-configuration), and the request changes more than `disabled` |
| `403` | `forbidden` | The server does not use the built-in sign-in |
| `404` | `not_found` | The account or the key does not exist, belongs to another account, or cannot be managed by the caller |
| `409` | `already_exists` | Another account or another key has this name |
| `409` | `conflict` | The account already has 10 keys |
| `409` | `conflict` | A request to `/api-keys` would change an account that has other keys |

Dagu checks the lengths of the name and the description of a key, and repeated surfaces, only with
`strict_validation: true` in the configuration. With this setting, a request that does not match the tables above can
get `400` with a plain text instead of JSON.
