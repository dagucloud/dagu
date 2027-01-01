# RFC 036: Service Accounts

- **Status:** Implemented
- **Date:** 2026-12-05
- **Issue:** https://github.com/dagucloud/dagu/issues/4048
- **Affected areas:** `auth` (service accounts, key expiry, owner limits),
  `service/auth`, `persis/store` (service account store), `persis/file`
  (project delete), `service/frontend` (authentication, API), `api/v1`,
  `ui` (service accounts page), `specs`, and `docs`

## Summary

Make a service account an identity of its own that holds several API keys.
The account holds the role and grants. A key only proves that the caller is
the account, and limits where and until when it can be used. Rotating a key
keeps the account, its audit history, and the runs it owns.

The same rule applies to a user's keys: a key never has more access than
its owner has now.

```text
service account "ci-bot"            user "alice"
  id, role, grants, disabled          role, grants, disabled
   ├─ key "ci-bot-2026-11"             └─ key "alice-laptop"
   └─ key "ci-bot-2026-12"                  role and grants, limited by alice's

authentication: key -> expired? -> owner -> disabled? -> access of the owner
```

## Problem statement

- **A service account is one key.** A service-account key's account ID is
  derived from the key (`api_key:<key id>`, `internal/auth/apikey.go`), and
  every update derives it again (`internal/service/auth/service.go`). A
  new key is a new account, so rotating a key splits the audit history and
  loses anything owned by the old account. RFC 023 makes A2A tasks owned by
  the account, so a rotated key would lose its tasks.
- **Access lives on each key.** Two keys meant for the same system can drift
  apart, and an operator cannot tell what the system may do without reading
  every key.
- **A leak means finding every key.** There is no switch that stops all
  credentials of one system at once.
- **Keys never expire.** An operator rotating a key must remember to delete
  the old one.
- **A user's key keeps its own role.** The request takes the key's role and
  grants (`internal/service/frontend/auth/middleware.go`). Lowering the
  owner's role, or removing the owner's grant on a project, leaves the key
  as it was.

## Goals

1. A service account holds any number of keys up to a limit, and the same
   account ID across them.
2. The account holds the role and grants. Changing them changes every key
   of the account.
3. Disabling an account stops all of its keys at once.
4. A key can expire, and rotation can overlap the old and new key.
5. A key never has more access than the account or user that owns it.
6. Existing keys keep working with the same subject after the upgrade.
7. No idle cost, and at most one more small record read per request.

## Non-goals

- Signing in to the UI as a service account.
- Tokens exchanged for short-lived credentials, such as OIDC workload
  identity or OAuth client credentials. Service accounts are the identity
  such a feature would map to later.
- Keys with access narrower than their service account. A system that needs
  less access gets its own account.
- Service accounts as members of groups.
- A user who owns a service account. Roles decide who manages an account.

## Guarantees

Promised:

- **A key is never wider than its owner.** A service-account key has
  exactly its account's access. A user's key has, in each scope, the lower
  of its own role and its owner's current role.
- **Rotation keeps the subject.** Every key of an account authenticates as
  the same account ID, so audit entries, run ownership, and A2A tasks carry
  over.
- **Disabling stops every key.** The next request with any key of a disabled
  account fails.
- **An expired key fails.** It fails from its `expires_at` on, with no
  background job.
- **Upgrading keeps existing keys working.** Each service-account key keeps
  its subject ID and its access. A user's key keeps its access unless that
  access is wider than its owner's.

Not promised:

- **Limits after a downgrade.** An older binary ignores accounts, disabled
  flags, and expiry. See Compatibility.

## Design

### Service account

| Field | Meaning |
| --- | --- |
| `id` | Stable ID. A UUID for a new account. Never changes. |
| `name` | Unique, case-insensitive, at most 64 characters. Can be renamed. |
| `description` | Optional. |
| `role` | Server-wide role, as for an API key today. |
| `workspace_access` | As for an API key today. |
| `project_grants` | Roles in single projects, as for an API key today (Spec 102). |
| `disabled` | `true` refuses every key of the account. |
| `created_at`, `created_by`, `updated_at` | Bookkeeping. |

- The role and grants follow the rules keys follow today
  (`validateAPIKeyAccess`).
- An account holds at most 10 keys. That covers rotation overlap and one key
  per environment, and stops unused keys from piling up.
- Deleting an account deletes its keys. Runs, audit entries, and A2A tasks
  keep its ID. Audit entries keep the name they recorded.

### Keys

A key is owned by a user or by a service account, as `attribution_class`
says today. A key keeps its `name`, which stays unique across keys, and its
`description` and `allowed_surfaces`.

- **`service_account_id`** names the account of a service-account key. It is
  set when the key is created and never changes.
- **`expires_at`** is optional on any key. From that time on the key fails as
  an invalid key. An expired key stays listed, marked expired, until it is
  deleted.
- **Surfaces stay on the key.** A key deployed in one place can be limited to
  that place, such as `mcp` for an MCP client.
- **A service-account key holds no access of its own.** Its role and grants
  fields carry a copy of the account's, for older binaries only. Changing the
  account rewrites the copies on its keys. This binary ignores them.

### Authentication

```text
bearer key
  -> unknown or expired             401
  -> surface not allowed            403, as today
  -> service account
       -> account disabled          401
       -> access = the account's
  -> user
       -> owner missing or disabled 401, as today
       -> access = lower of key and owner, per scope
```

- The account is read by ID on each request, as the key record is today, so
  a change to the account applies to the next request. The owner user is
  already read on every request (`validateAPIKeyOwner`).
- **The request runs as the subject.** REST and MCP already replace the key
  with its subject before any handler runs (`restAuditSubjectMiddleware`,
  `mcpAuditSubjectMiddleware`): the owner user for a user's key, and the
  account for a service-account key, with type `service_account`, its ID,
  and its name. Permission checks, the run's trigger actor, and audit
  entries all see that subject. A2A uses the same one.
- **Only the subject's access changes.** Today the subject carries the key's
  role and grants. It carries the account's for a service-account key, and
  the key's limited by its owner for a user's key.
- Audit entries keep recording the key as the credential, so a request is
  traced to one key.

### A user's key follows its owner

For each scope, the server, each workspace, and each project, the key's role
is the lower of the role set on the key and the role its owner has there now.
Roles order as `viewer`, `operator`, `developer`, `manager`, `admin`.

- The owner's role in a project is the higher of the owner's server-wide
  role and the owner's grants on the project, including group grants, as
  Spec 102 defines it.
- The key's own settings do not change. Raising the owner's role later
  restores the key up to what it set.
- The UI shows a key's effective access next to its own when they differ.

### Rotation

1. Create a key on the account. Its secret is shown once.
2. Deploy it.
3. Delete the old key, or let it expire.

The UI has a Rotate action on a key. It creates a key with the same surfaces,
sets the old key's `expires_at` to 7 days later unless the operator changes
it, and shows the new secret. Both keys work until the old one expires.

### Management API

| Method and path | Purpose |
| --- | --- |
| `GET /service-accounts` | List accounts with key counts and last use. |
| `POST /service-accounts` | Create an account. |
| `GET /service-accounts/{id}` | Read an account with its keys. |
| `PATCH /service-accounts/{id}` | Rename, change access, disable, or enable. |
| `DELETE /service-accounts/{id}` | Delete the account and its keys. |
| `POST /service-accounts/{id}/keys` | Create a key. The answer carries its secret once. |
| `PATCH /service-accounts/{id}/keys/{keyId}` | Change name, description, surfaces, or expiry. |
| `DELETE /service-accounts/{id}/keys/{keyId}` | Delete a key. |

- Who may manage an account follows the rule keys follow today (Spec 102):
  an admin manages every account, and a project manager manages an account
  whose only roles are grants on projects in which the caller is `manager`,
  up to `manager`. Managing an account includes its keys.
- `/api-keys` stays:
  - It lists every key, with `serviceAccountId` and `expiresAt`.
  - Creating a service-account key there creates a one-key account named by
    `serviceAccountName`, or by the key name.
  - Changing the role or grants of a service-account key there changes its
    account when the account has one key, and returns `409` otherwise,
    naming the account.
- Every change writes an audit entry: account create, update, disable,
  enable, and delete, and key create, update, and delete.

### UI

- A Service accounts page lists accounts with their access, key count, last
  use, and state. An account's page shows its access and its keys, with
  Create key, Rotate, Delete, and Disable account.
- The API keys page keeps users' keys. A service-account key there links to
  its account.

### Project delete

Deleting a project removes its grants from accounts as it does from keys,
and then deletes each account left with no role, with its keys. A user's key
left with no role is deleted as today.

### Migration

On start, each service-account key whose `service_account_id` names no
account gets one:

- **ID:** the key's current subject ID, `api_key:<key id>` for keys created
  before this change, so audit entries and run owners keep matching.
- **Name:** the key's `service_account_name`. A name already taken gets a
  numeric suffix.
- **Access:** the key's role and grants.

Legacy keys with no attribution class are service-account keys today
(`MigratedAsServiceAccount`) and migrate the same way. Creating an account
that exists is refused by the store, so processes that start together create
each account once. The migration reads only the key collection.

## Failure behavior

| Case | Answer |
| --- | --- |
| Expired key | HTTP 401, as an invalid key |
| Key of a disabled account | HTTP 401 |
| 11th key on an account | HTTP 409 |
| Account name taken | HTTP 409 |
| Changing a multi-key account's access through `/api-keys` | HTTP 409, naming the account |
| Account or key the caller may not manage | HTTP 404 |

## Performance

- **Request path.** A request with a service-account key reads one more
  record, the account by ID, under 1 KB like the key record it already
  reads. A user's key already reads its owner on every request, and the
  limit is computed from that read. Neither grows with DAGs or runs.
- **Storage.** One record per account, under 1 KB. A key gains
  `expires_at`.
- **Account changes** rewrite at most 10 key records for the copies.
- **Migration.** Once, one account record per service-account key. Its cost
  grows with the number of keys, not DAGs or runs.
- **Idle cost.** None. Expiry is checked when a key is used.

## Compatibility and rollout

- **Subjects.** Every existing service-account key keeps its subject ID.
  Runs, audit entries, and A2A tasks recorded under it still match.
- **Users' keys.** After the upgrade, a key whose role or grants exceed
  its owner's current ones is limited, in each scope, to the lower of its
  own role and its owner's. The release notes say so, and the UI marks
  such keys.
- **API.** `/api-keys` keeps its shape and gains fields. The new refusals
  are a change of access on a key whose account has other keys, and a
  change of a key's `attributionClass`.
- **Older binaries.** An older binary reads keys with their copied access and
  their subject ID, so they keep working. It ignores `disabled` and
  `expires_at`, so a downgrade revives keys of a disabled account and
  expired keys. Delete those keys before downgrading. An older binary that
  edits a service-account key derives its ID again and detaches it from its
  account.
- **Storage backends.** The account store is a collection, as the key store
  is, so the file and PostgreSQL backends both hold it.

Order:

1. Service accounts, the store, migration, and authentication through the
   account.
2. Key expiry and the Rotate action.
3. The management API and the Service accounts page.
4. A user's key limited by its owner.
5. Docs and the new spec.

The behavior goes into a new spec for API keys and service accounts. Spec
102's rules for API keys then point to it.

## Security

- A key carries no access beyond its owner's.
- Disabling an account stops all of its keys on the next request.
- A secret is shown once and stored as a hash, as today.
- Who manages accounts follows the rule that applies to keys today.
- Audit entries name the account as subject and the key as credential, so a
  request can be traced to one key.

## Verification and acceptance criteria

- Two keys of one account authenticate with the same subject ID. Audit
  entries of both name the account, and each names its own key. Runs started
  with either key show the account as their trigger actor.
- Changing an account's role changes what each of its keys may do on the
  next request.
- Disabling an account fails every key of it with 401, and enabling it
  restores them.
- A key fails with 401 from its `expires_at` on and is listed as expired.
- Rotate creates a key with the same surfaces, sets the old key to expire in
  7 days, and both work until then.
- An account refuses an 11th key.
- A user's key set to `developer`, whose owner is `viewer`, can read and not
  run. Raising the owner to `developer` lets it run. The same holds per
  project grant.
- After the upgrade, each service-account key belongs to an account whose ID
  is its former subject ID, and has the same access. Two processes that
  start together create each account once.
- Deleting a project deletes each account left with no role and its keys.
- A project manager manages accounts whose grants are all on projects the
  manager manages, and gets 404 for any other.
- `/api-keys` creates a one-key account for a service-account key, and
  refuses a change of access on a key whose account has two keys.
- A2A: a task created with one key of an account is read and canceled with
  another key of the same account (RFC 023).

## Alternatives considered

- **Keys that share an account ID, with no account record.** Access would
  stay on each key and drift between keys of one account. Nothing could
  disable all keys at once, and deleting the last key would leave an ID no
  one manages.
- **Keys narrower than their account.** It makes "what can this account do"
  depend on which key is used. A separate account says the same thing
  plainly.
- **Service accounts as users that cannot sign in.** Users are people across
  Dagu: sign-in, approval of human tasks, and notifications. Each of those
  paths would have to skip them.
- **Accounts created on first edit instead of a migration.** Every read path
  would handle two shapes of service-account key for good.
- **No limit on a user's key.** A key would keep access its owner lost.

## Open questions

1. **The key limit.** Whether 10 per account should be configurable.
2. **Default expiry.** Whether new keys should expire by default, and after
   how long.
3. **Rotate overlap.** Whether 7 days is the right default.
