# RFC 042: Git Sync over MCP

- **Status:** Implemented. With publishing off, `publish` fails with
  `unauthorized`. An AI step whose `unattended` does not list the tool is
  refused and does not wait for a person
- **Date:** 2026-12-20
- **Builds on:** Spec 021 (`dagu_read`), Spec 022 (`dagu_change`), Spec 102
  (git sync per project), [RFC 026](026-mcp-tools-for-ai-steps.md) (write
  tools wait for a person), and [RFC 036](036-service-accounts.md) (service
  accounts)
- **Affected areas:** `gitsync` (change-set publish, revisions, base
  content), `service/frontend/api/v1` (methods the MCP tools call),
  `service/mcp` (`dagu_sync`, two read targets, the `git` field of
  `dagu_change`), `specs`, `conformance`, and `docs`

## Summary

An agent that changes DAGs, Wiki pages, or skills over MCP cannot put the
change in git. A person must open the git sync page and publish it. This RFC
adds a `dagu_sync` tool that publishes, pulls, and discards, and makes each
publish safe to hand to an agent:

- A publish commits the files the agent names, at the versions it names, as
  one commit, or commits nothing.
- A file that changed after the agent read it is refused, so the commit
  holds what the agent wrote and tested.
- A rename or a delete goes in the same commit as the writes around it.
- A conflict is settled by naming the remote commit the agent merged, never
  by a blind force.
- Each commit names the caller and the MCP client.

```text
dagu_change apply ---> file on disk ---> git.items [{id, revision}]
                                                |
dagu_sync publish items=[{id, revision}] -------+
   |  each revision matches the file on disk
   |  each conflict names its remote commit in resolves
   v
one commit: writes + deletes ---push---> branch ---pull---> other servers
```

## Problem statement

- **No git sync over MCP.** `dagu_read`, `dagu_change`, `dagu_execute`, and
  `dagu_watch` offer no git sync operation. A change an agent applies stays
  `modified` or `untracked` until a person publishes it.
- **Publish all takes other people's edits.** `POST /sync/publish-all`
  without `itemIds` publishes every modified and untracked item
  (`SyncPublishAll`), including a person's unpublished work.
- **A publish commits whatever is on disk.** Nothing ties it to the version
  the caller saw, wrote, or tested.
- **Renames and deletes split into several commits.** After `rename_dag` or
  `delete_dag`, the old file is `missing`, and publish refuses missing items
  (`resolvePublishTargets`). Delete and move each make a commit of their
  own, so one task becomes two or three commits.
- **A conflict can only be forced.** A conflicting item publishes only with
  `force`, which overwrites any remote version, even one newer than the
  conflict the caller saw (`validatePublishable`).
- **Commits do not say who made them.** Every commit has the author that
  the git sync settings name (`CommitStaged`). Dagu users have no email, so
  an agent's commit looks like any other.
- **A push reaches other servers.** Every server that pulls the branch runs
  the change. `dagu_change` is marked `openWorldHint: false`, and its
  approval in a client covers local edits only.

## Goals

1. An MCP client publishes, pulls, and discards git sync changes of the
   project it addresses.
2. A publish commits exactly the items and versions the caller names, or
   nothing.
3. A change set of writes, renames, and deletes becomes one commit.
4. No MCP call overwrites a remote change the caller has not seen.
5. A client, or an AI step under RFC 026, can let an agent edit without a
   person while publishing still waits for one.
6. The commit says which user or service account made it, and through which
   MCP client.

## Non-goals

- Publishing through pull requests. [RFC 037](037-github-connections.md)
  leaves them out, and a local edit is live before any merge. See
  [Open questions](#open-questions).
- Changes to the git sync REST API or the UI.
- Git operations on paths that git sync does not track.
- Changes to who may pull and push (Spec 102).

## Guarantees

- **G1.** A publish commits the listed items at the listed revisions in one
  commit and one push, or changes nothing, locally or remotely.
- **G2.** No MCP call overwrites a remote version of an item unless the call
  names that version's commit in `resolves`.
- **G3.** A preview writes no file, makes no commit, and pushes nothing. It
  may fetch.
- **G4.** Every commit made through MCP carries trailers that name the
  caller and the client, and the caller cannot write them.

## Design

### In short

- `dagu_change` apply returns `git.items`, the ID, revision, and status of
  each synced file it wrote or removed.
- `dagu_read` gains `target=sync`, the pending items of a project, and
  `target=sync_item`, one item's base, local, and remote versions.
- A new tool, `dagu_sync`, takes `action` `publish`, `pull`, or `discard`,
  and `mode` `preview` or `apply`, with `preview` the default.
- `publish` takes `items` of `{id, revision, resolves}` and a `message`.

### Revisions

An item's revision is the SHA-256 of its content, as git sync's state
already records it (`ComputeContentHash`). For a skill or supporting file,
which keeps its execute bit, the revision covers the bit too. An item
missing from disk has the revision `deleted`.

A call that shows an item returns its revision: the `git` field of
`dagu_change`, `target=sync`, and `target=sync_item`. A call that changes an
item takes it, and refuses the call when the file on disk no longer matches.
The server keeps no record of what a caller saw, so this works without an
MCP session. `dagu_execute` uses the same pattern with `attemptId`.

### The `git` field of `dagu_change`

When the project's git sync is on, an apply that writes or removes a synced
file adds:

```json
{
  "git": {
    "items": [
      { "id": "etl/nightly", "revision": "9b1c…", "status": "modified" }
    ]
  }
}
```

- `upsert_dag`, `upsert_wiki_page`, `upsert_skill`, and `upsert_skill_file`
  list the file they wrote.
- `rename_dag` and `rename_wiki_page` list the old item as `deleted` and the
  new one, and every page of a renamed Wiki directory.
- `delete_dag`, `delete_wiki_page`, `delete_skill`, and `delete_skill_file`
  list each removed file as `deleted`.
- A change that touches no synced file, such as `set_dag_profile`, adds no
  `git` field. Neither does a preview.
- The text content gains one sentence: the change is not in git until
  `dagu_sync` publishes it.

### `dagu_read` targets

- `target=sync` returns the project's git sync state: `enabled`, the
  repository as git sync displays it, `branch`, `lastSyncAt`,
  `lastSyncCommit`, and the items that are not `synced`, each with `id`,
  `kind`, `status`, and `revision`. It pages with `cursor` and `limit`, as
  other list targets do.
- `target=sync_item` with `item=<id>` returns the item's `status`,
  `revision`, `local`, and `remote`, the branch's version: the version last
  synced, or for a conflict the remote's, with `remoteCommit`,
  `remoteAuthor`, and `remoteMessage`. A conflict also has `base`, the
  version both sides started from, read at the item's base commit and left
  out when the clone lacks it. A binary item gives sizes instead of
  content. An untracked item has no branch version, so it has no
  `remote`, and neither has an item the remote deleted.

### `dagu_sync`

Input fields, besides `project` while projects are on:

| Field | Type | Rule | Meaning |
| --- | --- | --- | --- |
| `action` | string | Required | `publish`, `pull`, or `discard` |
| `mode` | string | Optional, default `preview` | `preview` or `apply` |
| `items` | array | Required for `publish` and `discard`; 1 to 500 | `{id, revision, resolves}` |
| `message` | string | Required for `publish` | Commit message; not empty after trimming |

- `id` and `revision` are required in each item. `resolves` is a commit hash
  and only `publish` takes it. An ID listed twice is refused.
- The input schema stays flat, without root-level `oneOf`, as Spec 022
  requires of `dagu_change`.
- Annotations: `destructiveHint: true`, `openWorldHint: true`,
  `readOnlyHint: false`. Under RFC 026 it is a write tool, so an AI step
  calls it only with a person's approval unless the DAG lists it in
  `unattended`. A DAG can list `dagu_change` there and leave `dagu_sync` out.
- The tool exists on every server. A project whose git sync is off answers
  `sync_off`.

#### `publish`

Apply runs under git sync's lock, after any pull in progress, as every sync
operation does:

1. Refuse unless git sync is on, push is on, and no pull of a new path is
   pending (Spec 102).
2. For each item, read the file on disk and compare its revision with the
   listed one. Any difference refuses the call with `stale_revision`, which
   gives each item's current revision.
3. Refresh each item's state from disk, so a file git sync has not
   scanned yet counts, and decide its operation:

   | State | Operation |
   | --- | --- |
   | `modified` or `untracked` | Write |
   | `missing`, listed as `deleted` | Delete |
   | `synced` | None; reported as `unchanged` |
   | `conflict`, with `resolves` equal to its remote commit | Write |
   | `conflict`, without `resolves` or with another commit | Refuse with `conflict` |

4. Write and delete every item in the clone, and make one commit with the
   message and the trailers. A rename is a delete and a write in the same
   commit, which git shows as a rename.
5. Push. Any failure rolls the clone back, as `commitAndPush` does today,
   and leaves the local files and the sync state as they were.
6. Mark the written items `synced` at the new commit, and drop the deleted
   ones from the state.

When every item is `unchanged`, apply makes no commit and returns
`committed: false`.

The commit keeps the author that the git sync settings name. The server
appends:

```text
Dagu-Actor: alice
Dagu-Via: mcp (claude-code)
```

`Dagu-Actor` names the user, or the service account of RFC 036, as the
audit log names it. `Dagu-Via` names the MCP client as the MCP audit already
reads it: the client info of the session, or else the `User-Agent` header. A
message that holds a line starting with `Dagu-Actor:` or `Dagu-Via:` is
refused, so a caller cannot write them.

Preview runs steps 1 to 3 and fetches the branch. It returns the operation
of each item, a unified diff of each item cut at 64 KiB in all, the message
with its trailers, the branch, and `remote`: the remote's commit, `behind`,
whether the clone lacks it, and which listed items the commits it lacks
change. The clone is shallow, so `behind` does not count commits. It
writes nothing.

Apply returns `committed`, `commit`, `branch`, the operation of each item,
and `commitUrl` for a repository on github.com.

#### When the remote moved

A push that the remote refuses because it is not a fast-forward fails with
`remote_ahead`. The caller pulls, then sends the same call. A pull leaves an
item the remote did not change as it was, so its revision still matches. An
item the remote changed becomes a `conflict`. Publish does not pull on its
own, since a pull changes live DAGs that the caller did not name.

#### Conflicts

A conflict is settled in one of two ways:

- **Merge.** Read `target=sync_item`, merge `base`, `local`, and `remote`,
  and write the result with `dagu_change`, which validates it. Then publish
  the item with its new revision and `resolves` set to `remoteCommit`. If
  another pull has moved the item's remote commit since, the publish is
  refused again.
- **Take the remote version.** `discard` the item.

The MCP tool has no `force`.

#### `pull`

Preview fetches and returns the items that the new remote commits change,
and which of them would become conflicts. Apply pulls, as the git sync page
does, and returns the items synced, deleted, and in conflict. A pull keeps a
local deletion as it keeps a local edit: the file is not written back, and a
remote change to it makes a conflict, so a publish refused with
`remote_ahead` keeps its deletions through the pull. A pull is
allowed in a read-only project, as Spec 102 allows it.

#### `discard`

Each item restores its content from the branch: the remote version for a
conflict, and the last synced version otherwise. An item whose revision no
longer matches is refused with `stale_revision`. An `untracked` item has no
version on the branch and is refused. Preview returns what each item would
become.

### Layers

The MCP tools call the frontend API, as the other tools do. The frontend API
gains methods for the change-set publish, the item revision, and the item's
base content. They check the same permission as the REST sync paths, which
Spec 102 states, and write the audit entries. The REST API and OpenAPI do not
change.

`gitsync` gains the change-set publish on top of `commitAndPush`, with one
stage function for its writes and deletes. Publish, publish all, delete, and
move stay as they are.

## Failure behavior

| Event | Result |
| --- | --- |
| Git sync off for the project | `sync_off` |
| Push off, for `publish` | `push_off`; the message names the git sync settings |
| A new path whose pull has not finished | `pull_pending`, as the REST paths answer `409` |
| A file changed since its revision was read | `stale_revision` with each item's current revision; nothing changes |
| A conflict without a matching `resolves` | `conflict` with `remoteCommit`, `remoteAuthor`, and `remoteMessage` |
| An ID git sync does not track and no file on disk | `resource_not_found` |
| The remote has commits the clone lacks | `remote_ahead`; the clone rolls back |
| The remote refuses the push for another reason, such as branch protection | `push_rejected` with the remote's reason |
| The remote is unreachable, or its credentials fail | `resource_unavailable`; the message names the settings page |
| A message that holds a `Dagu-Actor:` or `Dagu-Via:` line | `invalid_tool_input` |
| A caller who may not edit the project's DAGs | `unauthorized` |

## Performance

- **`dagu_change` apply.** With git sync on, one read and one hash of each
  file the change wrote. No status scan.
- **`target=sync`.** One status scan of the project's synced files, as the
  git sync page's status call makes today. It runs only on request, and the
  answer lists pending items only, by page.
- **`publish` and `discard`.** They read only the listed files. `publish`
  makes one commit and one push. Its preview makes one fetch.
- **Bytes stored.** None beyond the commit and one audit entry per call. No
  field is added to the sync state.
- **Nothing periodic.** No ticker, watcher, or polling. No index change and
  no migration.

## Compatibility and rollout

- `dagu_sync` and the two read targets are new. The `git` field is a new
  field of `dagu_change`'s output, which Spec 022 allows. Existing callers
  see no other change.
- The REST API, the UI, and the sync state format do not change. A
  downgrade loses the tool and nothing else.
- Coordinators and workers are not involved.

Phases:

1. The `git` field and the `sync` and `sync_item` read targets.
2. `dagu_sync` with `publish`, `pull`, and `discard`.

## Security

- `dagu_sync` checks the permission the git sync page checks: users who may
  edit the project's DAGs pull and push (Spec 102). No new role.
- A push reaches every server that pulls the branch. As a tool of its own,
  a client's tool approval and RFC 026's `unattended` can require a person
  for it while edits run without one.
- No call forces a push. `resolves` overwrites only the remote version the
  caller read.
- The trailers come from the server, and a message cannot hold them, so a
  commit names its caller truthfully. A service account per agent (RFC 036)
  separates agents from people in `git log`.
- No output carries credentials. The repository appears as git sync
  displays it, without them.
- Calls through Dagu Cloud may publish. `dagu_change` there can already
  rewrite a DAG that runs commands on the server, which reaches further than
  a push.

## Verification and acceptance criteria

- An agent upserts a DAG and publishes it with the revision from the
  `git` field. The commit holds that file alone, and another modified item
  stays `modified`.
- An item changed after its revision was read refuses the publish with
  `stale_revision`. The remote, the local files, and the sync state are
  unchanged.
- `rename_dag` followed by a publish of both items makes one commit that
  removes the old file and adds the new one.
- `delete_skill` followed by a publish of the listed items makes one commit
  that removes the skill's files.
- With a remote commit on another file, apply fails with `remote_ahead`.
  After `pull`, the same call succeeds.
- A conflict refuses a publish without `resolves` and one with an older
  remote commit, and publishes the local content with the current one.
- `discard` of a conflict restores the remote version.
- The commit's trailers name the caller and the client. A message with a
  `Dagu-Actor:` line is refused.
- A publish with push off fails with `push_off`. A preview writes nothing
  and makes no commit.
- `tools/list` shows `dagu_sync` with `destructiveHint` and `openWorldHint`
  true. An AI step that does not list it in `unattended` waits for a person
  before it runs.

## Alternatives considered

- **A `publish` flag on `dagu_change` apply.** One call, but it commits
  before the agent tests the change, makes one commit per file, and puts the
  edit and the push under one approval.
- **Publish every pending item.** Takes a person's unpublished edits.
- **The server tracks what each caller changed.** Needs a session, which
  MCP clients on revision 2026-07-28 do not keep, and breaks when one task
  uses two clients.
- **A required preview token instead of revisions.** Also refuses a stale
  publish, but needs a preview before every publish, and does not tie the
  commit to what the agent wrote.
- **Publish pulls first when the remote moved.** Saves one call, but changes
  live DAGs that the caller did not name.
- **`force` for conflicts.** Overwrites a remote change newer than the one
  the caller read.
- **Raw git operations.** Bypass git sync's items, path checks, and state.

## Consequences

- Git sync gains another way to publish, next to publish, publish all,
  delete, and move. The UI can move to change sets later.
- An agent must keep revisions between calls. One that loses them reads
  `target=sync` again.
- Each `dagu_change` apply grows by one small field while git sync is on.

## Open questions

1. Whether commits from the git sync page carry the same trailers. That
   makes attribution uniform, and changes the UI's commit messages.
2. Publishing through a pull request, as `to: pull_request` on `publish`,
   once a change can wait as a draft without going live.
3. Whether the limits of 500 items per call and 64 KiB of preview diff fit
   large skills and Wiki directories.
