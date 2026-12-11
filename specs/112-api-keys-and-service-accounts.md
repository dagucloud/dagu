# Spec 112: API Keys and Service Accounts

## Status

Not implemented.

Behavior lands in parts, tracked in #4900. Each part that implements a
section of this spec updates this status and adds conformance tests for
what it implements. Until a part lands, keys behave as they do without this
spec: a service-account key is its own account, with the subject ID
`api_key:<key id>`, and carries its own role and grants.

## Scope

This spec defines:

- service accounts: their fields, their keys, and the limit on keys
- the fields an API key gains: its service account and its expiry
- how a request with an API key authenticates, and the answers when it
  does not
- the subject a request with an API key runs as, and the access that
  subject carries
- the limit a user's key gets from its owner
- the service account management API and who may use it
- the rules `/api-keys` keeps and the ones it gains
- rotation in the user interface
- what a project delete removes from service accounts and keys
- the migration that gives each existing service-account key an account
- the audit entries of service accounts and keys

This spec does not define:

- the roles and what each may do, workspace access, project grants, and
  who sees a project: [Spec 102](102-projects.md) defines grants and
  project roles.
- the `a2a` surface and A2A tasks: [Spec 111](111-a2a-agents.md) defines
  them. A2A requests authenticate and run as the subject defined here.
- the number of keys a server without a license may hold. That limit counts
  every key, whichever API created it.
- sign-in to the UI as a service account, group membership of a service
  account, keys with less access than their service account, and tokens
  exchanged for short-lived credentials.

[RFC 036](../rfcs/036-service-accounts.md) holds the rationale.

## Goal

A system that calls Dagu has one identity, its service account, whatever
key it uses. Rotating a key keeps the subject that audit entries, runs, and
A2A tasks record. Changing or disabling the account applies to all of its
keys at once. No key has more access than the account or user that owns it.

## Related Specs

- Projects, roles, and grants: [Spec 102](102-projects.md)
- A2A agents (inbound): [Spec 111](111-a2a-agents.md)

## Terms

An API key is a secret with the prefix `dagu_` sent as
`Authorization: Bearer <key>`. API keys are accepted only with built-in
authentication.

A key is owned either by a user (a user's key, `attributionClass`
`user_owned`) or by a service account (a service-account key,
`attributionClass` `service_account`).

Access is a role, workspace access, and, while projects are on, project
grants, as [Spec 102](102-projects.md) defines them for users and API keys.

A scope is the server, a workspace, or a project. The role in a scope is
the role that applies there: the server-wide role for the server, the
workspace role for a workspace, and, for a project, the higher of the
server-wide role and the grants on that project, group grants included, as
[Spec 102](102-projects.md) defines it.

Roles order as `viewer`, `operator`, `developer`, `manager`, `admin`.
Having no role in a scope ranks below `viewer`.

The subject of a request is the identity the request runs as.

## Behavior

### Service Accounts

A service account has these fields, as the API shows them:

| Field | Meaning |
| --- | --- |
| `id` | Stable ID. A UUID for an account created through the API. It never changes. |
| `name` | Unique among accounts without regard to case. Leading and trailing spaces are removed, and the rest is 1 to 64 characters. It can be changed. |
| `description` | Optional. At most 500 characters. |
| `role` | Server-wide role. |
| `workspaceAccess` | Workspace access. |
| `projectGrants` | Roles in single projects, while projects are on. |
| `disabled` | `true` refuses every key of the account. A new account is enabled. |
| `createdAt`, `createdBy`, `updatedAt` | When and by whom the account was created, and when it last changed. |

Rules:

- The role, workspace access, and project grants of an account are
  validated as those of an API key: an invalid role, workspace access, or
  grant is refused with HTTP 400.
- An account holds at most 10 keys. Expired keys count until they are
  deleted.
- An account may hold no key.
- Deleting an account deletes its keys. Runs, audit entries, and A2A tasks
  keep the account's ID. Audit entries keep the name they recorded.
- A change to an account's access, `disabled`, or name applies to every
  request that starts after the change is written, with any of its keys.

### Keys

A key keeps the fields `/api-keys` shows today: `id`, `name`,
`description`, `role`, `workspaceAccess`, `projectGrants`,
`allowedSurfaces`, `attributionClass`, `ownerUserId`, `ownerUsername`,
`serviceAccountName`, `migratedAsServiceAccount`, `keyPrefix`,
`createdAt`, `updatedAt`, `createdBy`, and `lastUsedAt`. Key names stay
unique across all keys. These fields are new or change meaning:

| Field | Meaning |
| --- | --- |
| `serviceAccountId` | The account of a service-account key. Set when the key is created and never changed. Absent on a user's key. |
| `expiresAt` | Optional on any key. From this time on, the key fails as an unknown key. Absent means the key does not expire. |
| `effectiveAccess` | On a user's key only: the access the key has after the [owner limit](#a-users-key-follows-its-owner), in the shape of the key's own `role`, `workspaceAccess`, and `projectGrants`. |

Rules:

- A service-account key has no access of its own. The `role`,
  `workspaceAccess`, and `projectGrants` an API answer shows for it are its
  account's, and `serviceAccountName` is the account's current name.
- A user's key keeps the access set on it. `effectiveAccess` shows what it
  may do now.
- `allowedSurfaces` stays on the key, for both kinds of key.
- A key is never moved to another account, and never changes its kind of
  owner.
- An expired key stays listed, with its `expiresAt`, until it is deleted.
- New keys have no `expiresAt` unless the request sets one.
- `expiresAt` on create must be later than the server's current time, else
  HTTP 400. A change may set any time, which expires the key at once when
  that time has passed, or `null`, which removes the expiry.
- The secret of a key is returned once, in the answer that creates it.
- Project grants on projects the caller cannot see are left out of every
  answer, as on `/api-keys` today.

### Authentication

A request with an API key is checked in this order. The first check that
fails decides the answer.

| Order | Check | Answer when it fails |
| --- | --- | --- |
| 1 | The key exists. | HTTP 401 |
| 2 | The key has not expired: the server's current time is before `expiresAt`. | HTTP 401 |
| 3 | For a service-account key, its account exists and is not disabled. For a user's key, its owner exists and is not disabled. | HTTP 401 |
| 4 | The key allows the surface of the request. | HTTP 403 on the REST API and MCP; HTTP 401 on A2A ([Spec 111](111-a2a-agents.md)) |

- The answers of checks 1 to 3 are the same, so a caller cannot tell an
  expired key, a key of a disabled account, and an unknown key apart. Each
  is recorded as the denial of an unknown key is.
- Expiry is checked when a key is used. No background job runs.
- Enabling a disabled account restores each of its keys that has not
  expired.

### Subject

A request with a key that authenticates runs as its subject. The key is
never the subject.

| Key | Subject type | Subject ID | Subject name | Access |
| --- | --- | --- | --- | --- |
| Service-account key | `service_account` | the account's `id` | the account's current `name` | the account's |
| User's key | `user` | the owner's ID | the owner's username | the key's `effectiveAccess` |

- Permission checks on the REST API, MCP, and A2A use the subject and its
  access.
- A run started by the request records the subject as its trigger actor,
  and an A2A task records it as its `triggerSubject`.
- Every key of one account authenticates as the same subject, so audit
  entries, run ownership, and A2A tasks recorded with one key match the
  others.
- Each audit entry of the request records the subject and, as the
  credential, the key's ID and name, so a request is traced to one key.

### A User's Key Follows Its Owner

In each scope, a user's key has the lower of the role set on the key and
the role its owner has there now. Where either has no role, the key has
none.

- The owner's role is read on each request, so a change to the owner
  applies to the next request.
- The access set on the key does not change. Raising the owner's role
  later restores the key up to the access set on it.
- An admin key whose owner is a `developer` has `developer` access. A
  `developer` key whose owner is a `viewer` can read and cannot run.

### Service Account Management API

All paths are under the API base path.

| Method and path | Body | Answer |
| --- | --- | --- |
| `GET /service-accounts` | | 200, `{"serviceAccounts": [...]}`. Each entry is an account with `keyCount` and `lastUsedAt`, the latest `lastUsedAt` of its keys, absent when none was used. |
| `POST /service-accounts` | `name` and `role` required; `description`, `workspaceAccess`, `projectGrants` | 201, `{"serviceAccount": {...}}` |
| `GET /service-accounts/{id}` | | 200, `{"serviceAccount": {...}}` with `keys`, the account's keys as `/api-keys` shows them |
| `PATCH /service-accounts/{id}` | any of `name`, `description`, `role`, `workspaceAccess`, `projectGrants`, `disabled` | 200, `{"serviceAccount": {...}}` |
| `DELETE /service-accounts/{id}` | | 204. The account and its keys are deleted. |
| `POST /service-accounts/{id}/keys` | `name` and `allowedSurfaces` (at least one) required; `description`, `expiresAt` | 201, `{"apiKey": {...}, "key": "<secret>"}` |
| `PATCH /service-accounts/{id}/keys/{keyId}` | any of `name`, `description`, `allowedSurfaces`, `expiresAt` | 200, `{"apiKey": {...}}` |
| `DELETE /service-accounts/{id}/keys/{keyId}` | | 204 |

Rules:

- Accounts are listed by name. Keys of an account are listed by creation
  time.
- A field left out of a `PATCH` body is unchanged.
- A key ID that names a key of another account, or a user's key, is not
  found.
- The keys of a disabled account can be created, changed, and deleted.
  They fail authentication while the account is disabled.

#### Who May Manage an Account

- An admin manages every account.
- While projects are on, a user who is `manager` in a project also manages
  each account whose only roles are grants on projects in which that user
  is `manager`. An account with a server-wide role, a workspace grant, or
  a grant on another project needs an admin.
- While projects are off, only admins manage accounts.
- Managing an account includes managing its keys.
- A caller who manages no account at all, a user who is neither an admin
  nor `manager` in a project, gets HTTP 403 on every path.
- An account the caller does not manage is left out of the list, and its
  paths, and those of its keys, answer HTTP 404 as for an account that does
  not exist.
- A create or change that would give an account access the caller may not
  give, so that the caller would not manage the result, is refused with
  HTTP 403 and changes nothing.

### `/api-keys`

`/api-keys` keeps its paths, request bodies, and answer shape. Answers gain
the [key fields](#keys). Create and change bodies accept `expiresAt`.

- **List.** `GET /api-keys` lists every key the caller manages, both kinds.
  The caller manages a service-account key when it manages its account, and
  a user's key as [Spec 102](102-projects.md) says today.
- **Create a service-account key.** `POST /api-keys` with
  `attributionClass: service_account` creates an account and the key in it,
  as one change. The account is named by `serviceAccountName`, or by the key
  name when that is absent, and gets the `role`, `workspaceAccess`, and
  `projectGrants` of the request. When the account cannot be created, as
  when its name is taken or longer than 64 characters, nothing is created.
- **Create a user's key.** As today.
- **Change a service-account key.** `name`, `description`,
  `allowedSurfaces`, and `expiresAt` change the key. `role`,
  `workspaceAccess`, `projectGrants`, and `serviceAccountName` change its
  account when the account has exactly one key. When the account has other
  keys, a change to any of them is refused with HTTP 409, whose message
  names the account by name and ID, and nothing is changed.
- A field whose value equals the current one is no change, so a body that
  resends the current access of a key whose account has several keys is
  accepted.
- `ownerUserId` on a service-account key is ignored, as today.
- An `attributionClass` other than the key's own is refused with HTTP 400.
- **Delete.** `DELETE /api-keys/{keyId}` deletes the key. Its account
  stays, also when it holds no key after the delete.

### Rotation

To rotate a key, create a key on the account, deploy it, then delete the
old key or let it expire.

The account page of the UI has a Rotate action on each key. Rotate:

1. creates a key on the same account with the old key's `allowedSurfaces`
   and the name the operator gives,
2. sets the old key's `expiresAt` to 7 days after the rotation, or to the
   time the operator gives instead, and never later than its current
   `expiresAt`,
3. shows the new key's secret once.

Both keys authenticate as the account until the old key expires. Rotate on
an account that holds 10 keys fails as the 11th key does, and changes
nothing.

### Audit

Each change through either API records one audit entry, category
`api_key`, with the account's ID and name, and the key's ID and name for a
key:

| Change | Action |
| --- | --- |
| Account created, through either API | `service_account_create` |
| Account name, description, or access changed | `service_account_update` |
| Account disabled | `service_account_disable` |
| Account enabled | `service_account_enable` |
| Account deleted | `service_account_delete` |
| Key created | `api_key_create` |
| Key changed | `api_key_update` |
| Key deleted | `api_key_delete` |

- A `PATCH` that changes `disabled` and other fields records both entries.
- Deleting an account records `service_account_delete` only.
- Creating a service-account key through `/api-keys` records
  `service_account_create` and `api_key_create`. A change through
  `/api-keys` that changes the account records `service_account_update`.
- Entries hold no secret.

### Project Delete

Deleting a project ([Spec 102](102-projects.md)) removes the project's
grants from service accounts as it does from users and keys. Then it
deletes each service account left with no role, with its keys, and each
user's key left with no role. A service-account key is never deleted for
its own access, since it has none.

### Migration

Each process that authenticates API keys runs the migration when it
starts, before it authenticates a key. Each service-account key whose
`serviceAccountId` names no account gets one:

| Field | Value |
| --- | --- |
| `id` | The key's current `serviceAccountId`: `api_key:<key id>` for a key created before this spec. |
| `name` | The key's `serviceAccountName`, or its name when that is empty, cut to 64 characters. A name another account has, without regard to case, gets the suffix `-2`, `-3`, and so on, the lowest one free, with the name cut so the result fits in 64 characters. |
| Access | The key's `role`, `workspaceAccess`, and `projectGrants`. |
| `disabled` | `false` |
| `createdAt`, `createdBy` | The key's. |

Rules:

- A key with no `attributionClass` is a service-account key and migrates
  the same way. It keeps `migratedAsServiceAccount: true`.
- Keys are migrated in order of `createdAt`, then `id`, so the oldest key
  keeps a name that two keys share.
- After the migration, each such key authenticates with the subject ID it
  had before and the access it had before.
- The migration is idempotent. Processes that start together create each
  account once.
- The migration reads keys and accounts only.
- A key whose account cannot be created is logged by name and answers
  HTTP 401 until a later start creates its account. The process still
  starts.
- A user's key is not migrated. After the upgrade it has its
  `effectiveAccess`, which is narrower than before when its access exceeds
  its owner's.

### Downgrade

- The stored record of each service-account key keeps a copy of its
  account's role, workspace access, project grants, and name, rewritten on
  each change of the account. A binary without this spec reads the key with
  that access and its subject ID.
- Such a binary ignores `disabled` and `expiresAt`: keys of a disabled
  account and expired keys authenticate again. They must be deleted before
  a downgrade.
- Such a binary that changes a service-account key gives it the subject ID
  `api_key:<key id>`. On the next start with this spec, the migration gives
  that key an account of that ID when none exists.

### User Interface

- A Service accounts page lists the accounts the user manages, with their
  access, key count, last use, and whether they are disabled.
- An account's page shows its access and its keys, each with its surfaces,
  last use, and expiry, an expired key marked as expired. It offers Create
  key, Rotate, Delete on a key, Disable or Enable, and Delete account.
- The API keys page lists users' keys. A service-account key there links to
  its account's page.
- A user's key whose `effectiveAccess` differs from its own access is
  marked, and shows its effective access next to its own.

## Errors

| Case | Answer |
| --- | --- |
| Unknown, malformed, or expired key | HTTP 401 |
| Key of a missing or disabled account | HTTP 401 |
| User's key whose owner is missing or disabled | HTTP 401 |
| Key without the surface of the request | HTTP 403 on the REST API and MCP; HTTP 401 on A2A |
| Account name empty or longer than 64 characters | HTTP 400 |
| Invalid role, workspace access, project grant, or surface | HTTP 400 |
| `expiresAt` on create not later than now | HTTP 400 |
| `attributionClass` change through `/api-keys` | HTTP 400 |
| Account name taken, without regard to case | HTTP 409 |
| Key name taken | HTTP 409 |
| 11th key on an account | HTTP 409 |
| Change of access or account name through `/api-keys` on a key whose account has other keys | HTTP 409, naming the account |
| Caller who manages no account | HTTP 403 |
| Create or change that gives access the caller may not give | HTTP 403 |
| Account or key that does not exist, or that the caller does not manage | HTTP 404 |

A refused request changes nothing.

## Examples

### Two Keys, One Subject

An admin creates account `ci-bot` with role `operator`, then keys
`ci-bot-1` and `ci-bot-2` on it.

- A run enqueued with `ci-bot-1` and one enqueued with `ci-bot-2` both
  record `ci-bot` as their trigger actor. Their audit entries name subject
  type `service_account` with the account's ID, and credentials
  `ci-bot-1` and `ci-bot-2`.
- An A2A task created with `ci-bot-1` is read and canceled with
  `ci-bot-2`.
- `PATCH /service-accounts/{id}` with `{"role": "viewer"}`: the next
  enqueue with either key is refused, and reads still succeed.
- `PATCH /service-accounts/{id}` with `{"disabled": true}`: the next
  request with either key answers 401. `{"disabled": false}` restores both.

### Expiry and Rotation

- A key created with `expiresAt` one minute ahead authenticates now and
  answers 401 from that minute on. `GET /service-accounts/{id}` still lists
  it.
- Rotate on `ci-bot-1` creates `ci-bot-3` with the same surfaces and sets
  `ci-bot-1` to expire 7 days later. Both authenticate as `ci-bot` until
  then.
- With 10 keys on `ci-bot`, `POST /service-accounts/{id}/keys` answers 409.

### A User's Key

User `alice` is `viewer` and owns key `alice-laptop` set to `developer`.

- With `alice-laptop`, listing DAGs succeeds and starting a run is refused.
  `effectiveAccess.role` is `viewer`.
- An admin raises `alice` to `developer`. The next start with
  `alice-laptop` succeeds.
- With projects on, a key with a `developer` grant on project `billing`
  whose owner has `viewer` there can read `billing` and not run there.

### `/api-keys`

- `POST /api-keys` with `name: deploy`, `attributionClass:
  service_account`, and role `operator` creates account `deploy` with that
  role and the key in it.
- `PATCH /api-keys/{id}` with `{"role": "developer"}` on that key changes
  the account's role.
- After a second key is created on account `deploy`, the same `PATCH`
  answers 409 naming `deploy`, and a `PATCH` that resends `role: developer`
  with a new `description` succeeds.

### Migration

Before the upgrade, key `7f3c...` named `nightly` is a service-account key
with subject ID `api_key:7f3c...`, `serviceAccountName` `nightly`, and role
`operator`. After the upgrade:

- `GET /service-accounts/api_key:7f3c...` answers account `nightly` with
  role `operator` and the key.
- Runs, audit entries, and A2A tasks recorded under `api_key:7f3c...`
  before the upgrade carry the account's ID.

### Project Manager

With projects on, `bob` is `manager` in `billing` only.

- `bob` creates account `billing-sync` with a `developer` grant on
  `billing` and no server-wide role, and manages it.
- `bob` creating an account with a grant on `payroll`, or with a
  server-wide role, gets 403.
- `GET /service-accounts/{id}` for an account with a server-wide role
  answers 404 for `bob`.
- Deleting `billing` deletes `billing-sync` and its keys.
