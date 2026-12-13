# Spec 112: API Keys and Service Accounts

## Status

Partially implemented. Implemented:

- A service-account key runs as its account: the checks of
  [Authentication](#authentication), and the service-account row of
  [Subject](#subject).
- The [Migration](#migration) of service-account keys, and the key copies
  of [Downgrade](#downgrade).
- Through [`/api-keys`](#api-keys): creating a service-account key creates
  its account, a change of the key's access or `serviceAccountName`
  changes the account or answers 409 when the account has other keys,
  deleting a key keeps the account, and a change of `attributionClass`
  answers 400.
- [Project Delete](#project-delete), and the conversion of an account's
  access by Spec 102.
- The [Management API](#management-api), with who may manage an account
  and the 10-key limit, and the entries of [Audit](#audit) for these paths
  and `/api-keys`.
- `expiresAt` and `expired` on every key, through the Management API and
  `/api-keys`.
- [A User's Key Follows Its Owner](#a-users-key-follows-its-owner):
  requests with a user's key on REST, MCP, and A2A run with its
  `effectiveAccess`, which `/api-keys` answers.
- The [User Interface](#user-interface): the Service accounts page, an
  account's page, and on the API keys page, keys of users and of service
  accounts, the link from a service-account key to its account, and the
  mark of a user's key whose `effectiveAccess` differs from its own access.
- [Rotation](#rotation) and its Rotate action on both pages, and each
  key's expiry on both pages.

Not implemented: the audit entry of an account that a
[Project Delete](#project-delete) deletes.

## Scope

This spec defines service accounts, the API keys they and users hold, how a
request with a key authenticates, the subject it runs as, the management
API, `/api-keys` compatibility, project delete, and the migration of
existing keys. [RFC 036](../rfcs/036-service-accounts.md) holds the
rationale.

It does not define roles, workspace access, or project grants
([Spec 102](102-projects.md)), the `a2a` surface and A2A tasks
([Spec 111](111-a2a-agents.md)), or the key limit of a server without a
license. That limit counts every key, whichever API created it.

## Behavior

```text
service account "ci-bot"            user "alice"
  id, role, grants, disabled          role, grants, disabled
   ├─ key "ci-bot-1"                   └─ key "alice-laptop"
   └─ key "ci-bot-2"                        own role and grants,
                                            capped by alice's

request: key -> expired? -> owner -> disabled? -> access of the owner
```

A key is owned by a service account or by a user. A service account holds
the role and grants; its keys only prove the caller is the account. Every
key of an account runs as the same account, so rotating a key keeps the
subject. A user's key keeps its own role and grants, but never gets more
than its owner has now.

"Access" below means a role, workspace access, and, while projects are on,
project grants, as Spec 102 defines them.

### Service Accounts

An account is an identity with access and keys. It never signs in to the UI.

| Field | Meaning |
| --- | --- |
| `id` | A UUID for a new account. Never changes. |
| `name` | 1 to 64 characters after trimming spaces. Unique, ignoring case. Can be renamed. |
| `description` | Optional, at most 500 characters. |
| `role`, `workspaceAccess`, `projectGrants` | The account's access, checked as a key's access is. An invalid value answers 400. As in Spec 102, `role` is server-wide only while `workspaceAccess.all` is true. |
| `disabled` | `true` stops every key of the account. New accounts are enabled. |
| `createdAt`, `createdBy`, `updatedAt` | Bookkeeping. |

- An account holds 0 to 10 keys. Expired keys count until deleted. An 11th
  key answers 409, before the key limit of a server without a license is
  checked. Creates that race, also from several processes, never leave
  more than 10.
- An account named from a key takes the key's `serviceAccountName`, else
  its name, else its ID, cut to 64 characters. A taken name gets `-2`,
  `-3`, and so on, within 64 characters.
- Deleting an account deletes its keys. Runs, audit entries, and A2A tasks
  keep its ID. Audit entries keep the name they recorded. A key created
  while its account is deleted is deleted with it, or answers 404.
- A change to an account applies to the next request with any of its keys.

### Keys

A key keeps every field `/api-keys` shows today. Key names stay unique
across all keys. These fields are new or change meaning:

| Field | Meaning |
| --- | --- |
| `serviceAccountId` | The key's account. Set at creation, never changed. Absent on a user's key. |
| `expiresAt` | Optional on any key. The key fails from this time on. Absent means no expiry. |
| `expired` | In answers only: `true` from `expiresAt` on, so clients need not compare clocks. |
| `effectiveAccess` | User's keys only: the key's access after the [owner cap](#a-users-key-follows-its-owner), in the shape of `role`, `workspaceAccess`, and `projectGrants`. Absent while the owner is missing, disabled, or cannot be read, since the key then fails. |

- A service-account key has no access of its own. Answers show its
  account's access, and `serviceAccountName` shows the account's current
  name.
- `allowedSurfaces` stays on the key.
- A key never moves to another account or changes its kind of owner.
- On create, `expiresAt` must be in the future, else 400. A change may set
  any time. A past time expires the key at once. `null` removes the expiry.
  On create and on change, a time whose UTC year is outside 1 through
  9999 answers 400.
- An expired key stays listed, with `expired: true`, until it is deleted.
- The secret is returned once, when the key is created.
- Grants on projects the caller cannot see are left out of every answer.

### Authentication

API keys work only with built-in authentication. Checks run in this order,
and the first failure decides the answer:

| Order | Check | On failure |
| --- | --- | --- |
| 1 | The key exists. | 401 |
| 2 | The key has not expired. | 401 |
| 3 | Its account exists and is enabled, or its owner user exists and is enabled. | 401 |
| 4 | The key allows the request's surface. | 403 on REST and MCP, 401 on A2A |

- Checks 1 to 3 give the same answer. A caller cannot tell an expired key
  or a disabled account from an unknown key. The audit log records all
  three as an unknown key.
- Expiry is checked on use. No background job runs.
- Enabling an account restores its keys that have not expired.

### Subject

A request runs as the key's owner, never as the key.

| Key | Subject type | Subject ID and name | Access |
| --- | --- | --- | --- |
| Service-account key | `service_account` | the account's ID and current name | the account's |
| User's key | `user` | the owner's ID and username | the key's `effectiveAccess` |

- REST, MCP, and A2A check permissions against the subject.
- A run started by the request records the subject as its trigger actor.
  An A2A task records it as its `triggerSubject`.
- Audit entries record the subject, and the key's ID and name as the
  credential.

Example: runs started with `ci-bot-1` and with `ci-bot-2` both show
`ci-bot`. An A2A task created with one key can be read and canceled with
the other.

### A User's Key Follows Its Owner

A user's key never has more access than its owner has now. A scope is the
server, a workspace, or a project. In each scope, the first rule that
applies gives the key's role there:

1. If the key or its owner has no role there, the key has none.
2. If either role comes only from a fallback grant (Spec 102), the key has
   a fallback grant, which `effectiveAccess` shows as a `viewer` grant.
3. Otherwise the key has the lower of the two roles, ranked `viewer` <
   `operator` < `developer` < `manager` < `admin`.

- The owner's role in a project is the higher of the owner's server-wide
  role and the owner's grants there, group grants included.
- The owner is read on every request, so a change applies at once.
- The key's own access never changes. Raising the owner restores the key
  up to its own access.

Example: alice is `viewer` and her key is `developer`. The key can read and
cannot run. After alice becomes `developer`, the key can run.

### Management API

| Method and path | Purpose |
| --- | --- |
| `GET /service-accounts` | List accounts by name, each with `keyCount` and `lastUsedAt` (latest use of any key). |
| `POST /service-accounts` | Create an account. `name` and `role` are required. |
| `GET /service-accounts/{id}` | Read an account with its keys, oldest first. |
| `PATCH /service-accounts/{id}` | Change `name`, `description`, access, or `disabled`. |
| `DELETE /service-accounts/{id}` | Delete the account and its keys. |
| `POST /service-accounts/{id}/keys` | Create a key. `name` and at least one of `allowedSurfaces` are required. The answer holds the secret. |
| `PATCH /service-accounts/{id}/keys/{keyId}` | Change `name`, `description`, `allowedSurfaces`, or `expiresAt`. |
| `DELETE /service-accounts/{id}/keys/{keyId}` | Delete a key. |

Fields left out of a `PATCH` stay as they are. A `keyId` that names a
user's key or another account's key is not found. A disabled account's
keys can still be managed.

Who may manage an account, and its keys:

- An admin manages every account.
- While projects are on, a user who is `manager` in a project manages an
  account whose only roles are grants on projects where that user is
  `manager`. An account with a server-wide role or a workspace grant needs
  an admin.
- While projects are off, only admins manage accounts.
- A caller who is neither an admin nor, while projects are on, `manager`
  in some project gets 403 on every path.
- An account the caller cannot manage is not listed, and its paths answer
  404.
- A grant on a project the caller cannot see gets the same answer, status
  and body, as a project that does not exist: 400.
- Any other create or change that would leave an account the caller
  cannot manage answers 403.

### `/api-keys`

`/api-keys` keeps its paths and shapes. Answers gain the new key fields,
and create and change accept `expiresAt`.

- The list shows every key the caller manages. A caller manages a
  service-account key when it manages the account. A user's key is
  managed by an admin, or by its owner under the same project-manager
  rule as an account.
- Creating a service-account key also creates its account, named from
  the key, with the request's access. If the account cannot be created,
  the request creates nothing.
- A change to a service-account key's `name`, `description`,
  `allowedSurfaces`, or `expiresAt` changes the key.
- A change to its `role`, `workspaceAccess`, `projectGrants`, or
  `serviceAccountName` changes the account, if the account has one key.
  A new name follows the same naming rule. `/api-keys` never refuses a
  request because of the account's name.
- Resending a field's current value is not a change.
- `ownerUserId` on a service-account key is ignored, as today.
- Deleting a key deletes only that key. The account stays, also when it
  has no key left.

`/api-keys` refuses two requests it accepted before:

| Request | Answer |
| --- | --- |
| Change the access or `serviceAccountName` of a key whose account has other keys | 409, naming the account |
| Change a key's `attributionClass` | 400 |

### Rotation

```text
Rotate "ci-bot-1"
  1. GET   /service-accounts/{id}                ci-bot-1 as stored now
  2. POST  /service-accounts/{id}/keys          new key, same surfaces
  3. PATCH /service-accounts/{id}/keys/{keyId}  ci-bot-1 expires in 7 days
  4. show the new secret once
```

A service-account key that has not expired has a Rotate action, on its
account's page and on the API keys page. A user's key has none, nor has a
key whose answer names no account.

Rotate creates a key on the same account with the old key's surfaces and
description, and a name the operator gives. It then sets the old key to
expire in 7 days, or at a time the operator gives, but never later than its
current expiry. It shows the new secret once. While the account is enabled,
both keys work until the old one expires.

- When the account already holds 10 keys, the create answers 409, the UI
  shows the refusal, and nothing changes.
- A time that is not in the future, or is later than the old key's current
  expiry, is refused in the form, before any request. Rotate then reads the
  old key as stored, and refuses before either write when it has expired
  or now expires sooner than the time given.
- If the new key is created but the old key's expiry cannot be set, the new
  key stays created, the old key keeps its previous expiry, and the UI
  shows the new secret and says the old key was not set to expire. When no
  answer comes, or the server or a proxy fails, the UI shows the new secret
  and says the old key's expiry is not known.

### Audit

Every change writes an audit entry in category `api_key`. The entry names
the account and, for a key change, the key. No entry holds a secret.

| Change | Action |
| --- | --- |
| Account create, update, delete | `service_account_create`, `service_account_update`, `service_account_delete` |
| Account disable, enable | `service_account_disable`, `service_account_enable` |
| Key create, update, delete | `api_key_create`, `api_key_update`, `api_key_delete` |

- A `PATCH` that changes `disabled` and other fields writes two entries.
- Deleting an account writes only `service_account_delete`.
- Through `/api-keys`, creating a service-account key also writes
  `service_account_create`, and changing its account writes
  `service_account_update`.

### Project Delete

Deleting a project removes its grants from accounts, as from users and
keys. It then deletes each account left with no role, with its keys, and
each user's key left with no role.

### Migration

On start, before it checks any key, each process that checks API keys gives
an account to every service-account key that has none:

| Account field | Value |
| --- | --- |
| `id` | The key's current subject ID. For keys made before this spec, `api_key:<key id>`. |
| `name` | Named from the key, as in [Service Accounts](#service-accounts). |
| Access | The key's role and grants. The account is enabled. |
| `createdAt`, `createdBy` | The key's. |

- Keys with no `attributionClass` are service-account keys and migrate the
  same way. They keep `migratedAsServiceAccount: true`.
- Keys migrate oldest first, by `createdAt` then `id`, so the oldest key
  keeps a shared name.
- Each migrated key keeps its subject ID and its access. Runs, audit
  entries, and A2A tasks under that ID still match.
- Running the migration again changes nothing. Processes that start
  together create each account once.
- The migration reads only keys and accounts.
- If the accounts cannot be stored, the process logs the error and does
  not start, so no working key turns into a 401.
- A key whose stored access is invalid gets no account. The process logs
  the key's name and ID, and the key fails as an unknown key.
- Users' keys do not migrate. After the upgrade, a user's key has its
  `effectiveAccess`.
- Where Spec 102 converts or removes a key's workspace access or grants,
  as when projects are turned on, it does so on a service-account key's
  account, fallback grant included.

### Downgrade

- Each service-account key stores a copy of its account's access and name.
  Every account change rewrites the copies. An older binary reads keys with
  that access and their subject ID.
- An older binary ignores the owner limit, `disabled`, and `expiresAt`. A
  capped user's key regains its own access, and keys of disabled accounts
  and expired keys work again. Before downgrading, delete those keys, and
  set each capped user's key to its `effectiveAccess`, keeping a fallback
  grant a fallback grant, or delete it when that leaves it no role.
- A change an older binary makes to a service-account key's access is not
  carried to its account. After upgrading again, the account's access
  applies, and each start rewrites a copy that differs from its account.
- An older binary that edits a service-account key sets its subject ID to
  `api_key:<key id>`. The next start with this spec gives that key an
  account of that ID if none exists.

### User Interface

- A Service accounts page lists accounts with their access, key count,
  last use, and state. An account's page shows its access and keys, with
  Create key, Rotate, Delete, and Disable or Enable.
- The API keys page lists every key, a user's and a service account's.
  Create asks who owns the key. For a service account it asks which
  account, and can create one there; the key takes the account's access,
  so the form has no access fields.
- A service-account key on the API keys page links to its account.
  Editing it there changes its name, description, and surfaces. Rotate
  there works as on its account's page.
- Both pages show when each key expires, and mark an expired key.
- No page changes whom a key belongs to.
- A user's key whose `effectiveAccess` differs from its own access is
  marked and shows both.

## Errors

A refused request changes nothing.

| Case | Answer |
| --- | --- |
| Unknown or expired key | 401 |
| Key of a missing or disabled account, or of a missing or disabled owner | 401 |
| Key without the request's surface | 403 on REST and MCP, 401 on A2A |
| Account name empty or over 64 characters, on `/service-accounts` | 400 |
| Invalid role, workspace access, grant, or surface, or a grant on a project the caller cannot see | 400 |
| `expiresAt` on create that is not in the future, or any `expiresAt` whose UTC year is outside 1 through 9999 | 400 |
| `attributionClass` change through `/api-keys` | 400 |
| Account name taken, ignoring case, on `/service-accounts` | 409 |
| Key name taken | 409 |
| 11th key on an account | 409 |
| Access or account name change through `/api-keys` on an account with other keys | 409, naming the account |
| Caller who is neither an admin nor a project `manager` | 403 |
| Create or change the caller may not make | 403 |
| Account or key that does not exist or that the caller cannot manage | 404 |
