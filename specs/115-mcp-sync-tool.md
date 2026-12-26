# Spec: MCP Sync Tool

Status: Implemented.

## Scope

This spec defines the `dagu_sync` MCP tool-call contract: input fields, item
revisions, publish, pull, and discard behavior, successful output, and
tool-level errors.

This spec does not define the MCP endpoint, authentication, API-key surfaces,
git sync settings, how a pull merges remote changes, the git sync page, the
`dagu_read` targets `sync` and `sync_item`, storage internals, or MCP SDK
internals.

Related specs: [020: MCP Server](020-mcp-server.md) defines the MCP endpoint
and authentication. [021: MCP Read Tool](021-mcp-read-tool.md) defines the
`sync` and `sync_item` targets that report item revisions.
[022: MCP Change Tool](022-mcp-change-tool.md) defines the `git` field that a
change returns. [102: Namespaces](102-namespaces.md) defines namespaces, each
with its own git sync.

## Goal

An MCP client that writes DAGs, Wiki pages, or skills can commit exactly the
changes it made, in one commit, without publishing edits it did not see and
without overwriting a change made after it read a file.

## Behavior

### Tool Identity

Rules:

- The tool name is `dagu_sync`.
- The tool writes: `publish` commits and pushes to the git sync repository,
  `pull` changes local files, and `discard` restores them. Its annotations
  mark it destructive and open-world.

### Items and Revisions

Rules:

- A git sync item is one file the repository tracks, named by its item ID,
  as the git sync page names it: a DAG by its name, a Wiki page by `wiki/`
  and its path, a skill file by `skills/`, the skill name, and the file's
  path.
- A revision is an opaque string that names an item's content, and for a
  file that keeps its execute bit, that bit. A missing item has the revision
  `deleted`. `dagu_change` returns revisions in `git.items`, and `dagu_read`
  targets `sync` and `sync_item` return them.
- A call lists items with the revision the client read. When an item's file
  no longer has that revision, the call fails with `stale_revision` and
  changes nothing.
- An item listed as `deleted` that neither a file nor git sync holds any
  longer counts as synced.
- A conflict stays a conflict when its file is deleted and written again.

### Input

Tool input is a JSON object. Fields outside this table fail with
`invalid_tool_input`.

| Field | Type | Required rule | Meaning |
| --- | --- | --- | --- |
| `action` | string | Required. One of `publish`, `pull`, `discard`. | What the call does. |
| `mode` | string | Optional. `preview` (default) or `apply`. | `preview` changes nothing. |
| `items` | array | Required for `publish` and `discard`, 1 through 500 entries; forbidden for `pull`. | Each entry has `id` and `revision` strings and, for `publish`, an optional `resolves` string. `status` and `kind` strings are ignored, so the items `dagu_change` and `dagu_read` return pass as they are. Other entry fields fail. |
| `message` | string | Required for `publish`; forbidden for `pull` and `discard`. | Commit message. |

Rules:

- `null` field values are treated as absent. String values are trimmed of
  leading and trailing whitespace.
- An item ID listed twice fails with `invalid_tool_input`.
- `message` may not hold a line whose key, before a colon, is `Dagu-Actor` or
  `Dagu-Via` in any case.

### Publish

Rules:

- `publish` with `mode: apply` commits every listed item in one commit and
  pushes it, or changes nothing. A `modified` or `untracked` item is written,
  a `missing` item is deleted, and a `synced` item is left as it is. When no
  listed item differs from the branch, no commit is made.
- Items the call does not list stay as they are, even when they changed too.
- The commit message is `message` followed by trailers: `Dagu-Actor`, which
  names the caller (a user name, or `service-account:` and the account's
  name), when the request is authenticated, and `Dagu-Via`, which names the
  surface and the MCP client, such as `mcp (claude-code)`. The trailers join
  a trailer block that `message` ends with. The commit author is the one the
  git sync settings name.
- An item in conflict publishes only when its entry has `resolves` equal to
  the remote commit of the conflict. Without it, or with another commit, the
  call fails with `conflict`. `resolves` on an item without a conflict fails
  with `invalid_tool_input`. A missing item whose deletion left a conflict
  counts as in conflict.
- A publish starts from the commit of the last pull or publish that
  finished. What a pull that failed fetched still counts as commits the
  clone lacks, and what an interrupted publish left in the clone is dropped.
- When the remote branch has commits the clone lacks, the push is refused,
  the clone is rolled back, and the call fails with `remote_ahead`. After a
  pull, the same call succeeds unless the pull turned a listed item into a
  conflict or changed its revision.
- After a publish, each written item is `synced` at the new commit, and each
  deleted item is gone from git sync.
- A publish reads each written file when it stages it, one at a time, and
  refuses the call with `stale_revision` when the file no longer has its
  revision; the clone is then rolled back.
- `publish` with `mode: preview` checks the call as an apply does, and
  returns the message with its trailers, the operation of each item, and a
  unified diff of the changed text items. An item larger than 256 KiB on
  either side is named with its sizes instead of diffed. It fetches the
  branch, which changes no local file, to report whether the remote moved.

### Pull

Rules:

- `pull` with `mode: apply` pulls the branch as the git sync page does. The
  clone follows the remote branch, also after its history was rewritten.
- While publishing is on, a pull keeps the local deletion of a tracked
  item, as it keeps a local edit: while the branch holds the version last
  synced, the item stays `missing`, and when the branch changed it since,
  in content or execute bit, the item becomes a deletion in conflict. A
  pull therefore keeps the listed deletions of a call refused with
  `remote_ahead`. While publishing is off, nothing could publish the
  deletion, so a pull writes the branch's file back, as `pull` preview
  lists it.
- A pull keeps a local deletion only while the item's local directory
  (the DAGs, Wiki, calendars, or A2A directory) is present: it, or an item
  directory that contains it, still holds, in it or below, the file of
  some tracked item of the git sync. The Wiki and A2A directories lie in
  the DAGs directory by default, so a deletion of the last page there
  stays pending while the DAGs directory holds tracked files. A directory
  that is not present was lost, as when it is absent or recreated empty
  beside a kept data directory, so a pull writes the branch's files back
  into it, as `pull` preview lists them, while publishing is on too.
  Deleting every tracked file of an outermost directory on purpose
  therefore needs a publish of the deletions before the next pull.
- A deletion in conflict keeps the status `missing`, and the status counts
  and summary count it as a conflict. `dagu_read` and `dagu_sync` report it
  with the status `conflict` and the revision `deleted`. The git sync page lists it with the
  conflicts and settles it with Discard, which restores the remote version,
  or with a forced Delete.
- `pull` with `mode: preview` fetches the branch and lists the items the
  remote changed since the clone's commit, each marked when the pull would
  keep it as a conflict: a local edit that differs from the remote version
  in content or execute bit, or that the remote deleted, and a local
  deletion of an item the remote changed. It also lists each file of the
  branch that no local item holds or deletes, which the pull writes though
  the branch did not change it. It changes no local file.
- Until a pull completes, a preview reports `firstPull: true` and lists no
  items: only a pull clones the branch, and a pull that cloned it and then
  failed synced nothing.
- With an inventory path, a preview reports `inventoriesChange: true` when
  the pull would change the node inventories to match the branch's
  inventory file, and fails as the pull would when that file is missing or
  invalid.

### Discard

Rules:

- `discard` with `mode: apply` restores each listed item from the branch: a
  `modified` item to the version synced last, a `conflict` to the remote
  version, and a `missing` item to its file. An item the remote deleted is
  removed. A `synced` item is left as it is.
- Every listed item is checked and read before any is written, and every
  listed revision is checked again while the listed DAG files are locked
  for the writes. A stale item fails the call with `stale_revision` and
  nothing is written. A write that fails after others names, in its
  error, the items restored before it.
- An `untracked` item has no version on the branch and fails with
  `invalid_tool_input`.
- `discard` with `mode: preview` returns what each item would become and
  changes nothing.

### Permissions and Audit

Rules:

- `publish` and `discard` need the access the git sync page needs to publish
  and discard: the right to write DAGs. `pull` needs the access to pull,
  which read-only mode does not take away.
- With the external authorization hook on, each action, preview or apply,
  also asks the policy for `sync.read` and `sync.write` on the namespace, and
  the git sync targets of `dagu_read` for `sync.read`, as the git sync REST
  operations do. An action asks for `sync.read` too because its results
  hold item content and revisions. The `mcp.use` that admits the request
  does not grant them.
- Each applied `publish`, `pull`, and `discard` records an audit entry in the
  git sync category, with the item IDs, and for a publish the message and
  the commit.

## Output

A successful result has a text content item that summarizes the result and
says what to do next.

Structured output:

| Field | When | Meaning |
| --- | --- | --- |
| `action`, `mode` | Always. | The effective action and mode. |
| `applied` | Always. | `true` for `mode: apply`. |
| `repository`, `branch` | `publish`, and `pull` preview. | The repository as the git sync page displays it, and the branch. |
| `items` | `publish`, `discard`, and `pull` preview. | For `publish` and `discard`, each listed item with `id`, `kind`, `status`, `revision`, and `operation` (`write`, `delete`, `unchanged`, or `restore`), and, in a preview, `binary` `true` when the content on either side is not text, which the preview then shows no diff of. For `pull` preview, each incoming item with `id` and `conflict` boolean. |
| `message` | `publish` preview. | The commit message with its trailers. |
| `diff` | `publish` and `discard` preview. | Unified diff of the changed text items, at most 64 KiB; `diffTruncated` is `true` when cut. An item larger than 256 KiB on either side has a line with its sizes instead. |
| `remote` | `publish` preview, when the remote could be read. | `commit`, the commit the remote branch points at, `behind` boolean, whether the clone lacks it, and `changedItems`, the listed items that those commits change. |
| `remoteError` | `publish` preview, when the remote could not be read. | Why. |
| `committed` | `publish` apply. | Boolean. |
| `commit`, `commitUrl` | `publish` apply that committed. | The commit, and its page for a repository on `github.com`. |
| `headCommit`, `remoteCommit` | `pull` preview after the first pull. | The clone's commit and the remote branch's. |
| `firstPull` | `pull` preview before a pull completed. | `true`. |
| `inventoriesChange` | `pull` preview that would change the node inventories. | `true`. |
| `synced`, `deleted`, `conflicts` | `pull` apply. | Arrays of item IDs. |
| `suspended` | `pull` apply that found a suspended DAG renamed. | The IDs of the new DAGs, which it suspended. |
| `notSuspended` | `pull` apply that found a suspended DAG renamed to a name that another DAG in the DAG directory has. | The IDs of the new DAGs, which are not suspended, since the other DAG would be suspended too. |
| `leftWebhooks` | `pull` apply that found a DAG with a webhook renamed. | Objects with the item IDs `from`, the old DAG, which the webhook still points to, and `to`, the new one. |
| `namespace` | While namespaces are on and the call names one. | The namespace. |

Implementations may add fields. Conformance tests must not require absence of
additional fields.

## Namespaces

While `experimental_namespaces` is on ([Spec 102](102-namespaces.md)), the
input takes the optional string `namespace`, a namespace name matched without
regard to case, defaulting to `default`. The call addresses that namespace's
git sync with the caller's role in it. A namespace the caller cannot see
fails with `resource_not_found`, as one that does not exist.

While `experimental_namespaces` is off, `namespace` is an unknown field.

## Errors

Failed tool calls return an MCP tool result with `isError=true`. The
structured output has `code` and `message`, and `action`, `mode`, `field`,
and `details` when they apply. Clients must branch on `code`, not parse
`message`.

| Condition | Code |
| --- | --- |
| Input is malformed, has an unknown field, lacks a required field, lists an item twice, or puts `resolves` where it does not apply; `message` holds a server trailer; a `discard` lists an untracked item. | `invalid_tool_input` |
| Git sync is off for the namespace. | `sync_off` |
| `publish` while push is off in the git sync settings. | `push_off` |
| No pull has finished yet, or the configured sync path changed and no pull of it has finished. | `pull_pending` |
| A listed item's file no longer has the listed revision. `details.items` holds each such item's `id`, `status`, and current `revision`. | `stale_revision` |
| An item in conflict is published without `resolves` equal to its remote commit. `details` has `item`, `remoteCommit`, `remoteAuthor`, and `remoteMessage`. | `conflict` |
| The remote branch has commits the clone lacks. `details.remoteCommit` names its commit. | `remote_ahead` |
| The remote refused the push for another reason, such as branch protection. | `push_rejected` |
| An item ID names no item. | `resource_not_found` |
| The remote cannot be reached or refuses the credentials. | `resource_unavailable` |
| The request has no valid authentication. | `unauthenticated` |
| The caller lacks the access the action needs. | `unauthorized` |
| Any other failure. | `internal_error` |

A call that fails a check of its input, a revision, a conflict, or the
remote changes no local file, state, or remote branch.

## Examples

Publish a DAG that `dagu_change` wrote:

```json
{
  "action": "publish",
  "mode": "apply",
  "items": [{"id": "etl", "revision": "3f2a9c41d0b7e2a8"}],
  "message": "Retry the extract step on timeouts"
}
```

Publish a rename and a merged conflict in one commit:

```json
{
  "action": "publish",
  "mode": "apply",
  "items": [
    {"id": "wiki/runbook", "revision": "deleted"},
    {"id": "wiki/ops/runbook", "revision": "77c0e1a95b3d4f20"},
    {"id": "etl", "revision": "a1b2c3d4e5f60718", "resolves": "9d8c7b6a5f4e3d2c1b0a99887766554433221100"}
  ],
  "message": "Move the runbook under ops and merge the etl change"
}
```

Commit message of the first call, made by a service account through Claude
Code:

```text
Retry the extract step on timeouts

Dagu-Actor: service-account:release-bot
Dagu-Via: mcp (claude-code)
```
