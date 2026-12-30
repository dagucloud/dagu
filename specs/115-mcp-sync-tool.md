# Spec 115: MCP Sync Tool

`dagu_sync` is the MCP tool with which an AI client puts its changes into a Git repository. It can also bring
changes from the repository into Dagu, and undo edits that are not in the repository.

## Scope

This spec defines, for each action of the tool:

- what it does to the files in Dagu and to the repository
- who can use it
- its fields, its result and its errors

It also defines what a pull does with a file that was deleted in Dagu.

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint and sign-in | [Spec 020](020-mcp-server.md) |
| `dagu_read`, whose targets `sync` and `sync_item` show the state of Git sync | [Spec 021](021-mcp-read-tool.md#git-sync) |
| `dagu_change`, which changes DAGs, Wiki pages, skills and other files, and returns the changed files in `git` | [Spec 022](022-mcp-change-tool.md#git-items) |
| `dagu_execute`, which starts, stops and retries runs | [Spec 036](036-mcp-execute-tool.md) |
| The settings of Git sync, and which files a pull changes | [Spec 102](102-namespaces.md#git-sync) |
| Node inventories that come from the repository | [Spec 088](088-node-inventory.md#git-sync) |
| What a DAG keeps when a pull renames it | [Spec 086](086-backfill.md#renamed-dags) |

## Goal

When an agent changes a DAG, a Wiki page, a skill or another file with `dagu_change`, only the file in Dagu
changes. With `dagu_sync`, the agent commits exactly the files that it changed, in one commit. It cannot publish an
edit that it has not seen, or overwrite a change that somebody made after it read the file.

### Example: change a DAG and publish it

**1. Change the DAG.** The agent calls `dagu_change`:

```json
{
  "type": "upsert_dag",
  "mode": "apply",
  "name": "etl",
  "spec": "steps:\n  - id: extract\n    run: ./extract.sh\n    retry_policy:\n      limit: 3\n      interval_sec: 60\n"
}
```

Among other fields, the result has `git`. It lists the changed file with a revision, which stands for the
content that the agent wrote:

```json
{
  "git": {
    "items": [
      {
        "id": "etl",
        "revision": "sha256:40622319357993844358d4f22df14597a7e96bc200d7101fc26dca0ab1ca5882",
        "status": "modified"
      }
    ]
  }
}
```

**2. Look at the commit first.** The agent passes the items on as they are, and adds a commit message:

```json
{
  "action": "publish",
  "mode": "preview",
  "items": [
    {
      "id": "etl",
      "revision": "sha256:40622319357993844358d4f22df14597a7e96bc200d7101fc26dca0ab1ca5882",
      "status": "modified"
    }
  ],
  "message": "Retry the extract step"
}
```

Nothing changes. The result shows what the commit would be:

```json
{
  "action": "publish",
  "mode": "preview",
  "applied": false,
  "repository": "https://github.com/acme/workflows",
  "branch": "main",
  "message": "Retry the extract step\n\nDagu-Actor: service-account:release-bot\nDagu-Via: mcp (claude-code)\n",
  "items": [
    {
      "id": "etl",
      "kind": "dag",
      "status": "modified",
      "revision": "sha256:40622319357993844358d4f22df14597a7e96bc200d7101fc26dca0ab1ca5882",
      "operation": "write"
    }
  ],
  "diff": "--- a/etl\n+++ b/etl\n@@ -1,3 +1,6 @@\n steps:\n   - id: extract\n     run: ./extract.sh\n+    retry_policy:\n+      limit: 3\n+      interval_sec: 60\n",
  "remote": {
    "commit": "981b9d1c2d27326563ab5216974747b8d87e753a",
    "behind": false,
    "changedItems": []
  }
}
```

**3. Publish.** The agent sends the same call with `"mode": "apply"`. Dagu commits the file and pushes the
commit:

```json
{
  "action": "publish",
  "mode": "apply",
  "applied": true,
  "repository": "https://github.com/acme/workflows",
  "branch": "main",
  "committed": true,
  "commit": "8e4fa8eb41c765961ff83b265c1a919c97713456",
  "commitUrl": "https://github.com/acme/workflows/commit/8e4fa8eb41c765961ff83b265c1a919c97713456",
  "items": [
    {
      "id": "etl",
      "kind": "dag",
      "status": "modified",
      "revision": "sha256:40622319357993844358d4f22df14597a7e96bc200d7101fc26dca0ab1ca5882",
      "operation": "write"
    }
  ]
}
```

## Terms

- **MCP**: the Model Context Protocol, through which an AI client, such as Claude Code, calls the tools of a
  server.
- **DAG**: a workflow, written in a YAML file.
- **Git sync**: the feature that keeps the files of Dagu and a branch of a Git repository in step.
- **The branch**: the branch of the repository that the settings of Git sync name.
- **Last sync**: the last pull or publish that finished.
- **Publishing**: the setting that lets Dagu change the branch. While it is off, the DAGs are
  [read-only](102-namespaces.md#settings-of-a-git-sync) and change only with a pull.

## What the tool can do

| Action | Files in Dagu | The branch |
| --- | --- | --- |
| `publish` | Stay as they are | Gets the listed files in one commit |
| `pull` | Get what is new on the branch | Stays as it is |
| `discard` | The listed files go back to the version of the branch | Stays as it is |

Each action has two modes. `preview`, the default, shows what would happen and changes nothing. `apply` does it.

The tool cannot turn Git sync on or change its settings. It also has no way to force a push.

## Who can use it

Git sync must be on, which is the work of an admin ([Spec 102](102-namespaces.md#settings-of-a-git-sync)). The
caller then needs the right to edit DAGs, which the role `developer` and every higher role has. A preview needs
the same right as an apply.

While publishing is off, only `pull` works:

| Action | While publishing is off |
| --- | --- |
| `publish` | Fails with `push_off` |
| `pull` | Works |
| `discard` | Fails with `unauthorized` |

- **Namespaces.** The role of the caller in the [namespace](102-namespaces.md) counts.
- **External authorization.** A server can ask an external service what a caller may do. That service must then
  allow both `sync.read` and `sync.write` on the namespace, also for a preview. The permission to use MCP is not
  enough. The targets `sync` and `sync_item` of `dagu_read` need `sync.read`. To show the text
  of a base config, `sync_item` and a preview also need `base_config.read`. To show the text of a file that
  was never synced, such as a [new file](102-namespaces.md#new-files), they also need `workflows.write`.
- **Approval in the client.** The tool is marked as one that can destroy data and that acts outside Dagu. A
  client can use this mark to ask a person before each call.
- **Audit log.** Each successful `publish`, `pull` and `discard` with `mode: apply` adds an entry with the item
  IDs. The entry of a publish also has the message and the commit.

## What can happen to your files

- **A change is live before it is published.** `dagu_change` changes the file in Dagu at once. A publish only
  brings it to the repository.
- **A publish reaches other servers.** Every server that pulls the branch gets the change.
- **Other edits stay out of the commit.** A publish leaves every file that the call does not list as it is, also
  when somebody has edited it.
- **A pull can change any file.** It brings everything that is new on the branch, not only the files that the
  agent works on. A file that was edited in Dagu keeps its edit. If the branch changed it too, it becomes a
  [conflict](#conflicts).
- **A discard is final.** The edit was never in the repository, so Git sync cannot bring it back.

## Items and revisions

Git sync calls each file that it keeps an **item**. The ID of an item is the path of its file in the synced
folder. Only the kinds `doc-asset`, `skill` and `file` keep the file extension in it.

| File | `kind` | Example of an ID |
| --- | --- | --- |
| DAG | `dag` | `etl` |
| Base config of a namespace other than the default one | `base-config` | `base` |
| Wiki page | `doc` | `wiki/ops/runbook` |
| Attachment of a Wiki page | `doc-asset` | `wiki/.attachments/ops/runbook/plan.png` |
| File of a skill | `skill` | `skills/review/SKILL.md` |
| Business calendar | `calendar` | `calendars/holidays` |
| Publishing file of an A2A agent | `a2a-publishing` | `a2a/support` |
| Any other file of the DAG directory | `file` | `scripts/extract.sh` |

Git sync decides the same way, at that moment, whether it lists a [new file](102-namespaces.md#new-files) for the
status, for the items that a change returns, and for each publish. A publish that names a new file that Git sync
does not list fails and says why.

A **revision** is a text that stands for the content of an item at one moment. When the content changes, the
revision changes. For the kinds `skill` and `file`, it also covers whether the file is executable. A file that
was deleted in Dagu has the revision `deleted`.

A client passes a revision on exactly as it got it, and never builds or parses one. It gets revisions from:

- `git.items` in the result of `dagu_change`
- `dagu_read` with the target `sync` or `sync_item`
- the error `stale_revision`

### When to send a revision

Every item in a `publish` or a `discard` needs the revision that the client has read. `pull` takes no items.

When the file has another revision by then, the call fails with `stale_revision` and changes nothing. This also
holds when somebody changes the file during the call. So a call only acts on content that the client knows. The
client then reads the item again and decides again.

### Status of an item

The status tells how the file in Dagu differs from the branch at the last sync. It decides what an action does:

| Status | Meaning | `publish` | `discard` |
| --- | --- | --- | --- |
| `synced` | The file is the same. | Does nothing | Does nothing |
| `modified` | The file was edited in Dagu. | Writes the file to the branch | Restores the version of the last sync |
| `untracked` | The file is new in Dagu. | Writes the file to the branch | Fails with `invalid_tool_input`, since the branch has no version |
| `missing` | The file was deleted in Dagu. | Deletes the file on the branch | Restores the file |
| `conflict` | The file changed in Dagu and on the branch. | Fails, unless the call [resolves the conflict](#conflicts) | Takes the version of the branch. If the branch deleted the file, Dagu deletes it too. |

An item with the revision `deleted` that neither Dagu nor Git sync has any more counts as `synced`.

A file is `missing` only when it does not exist, also when a file has taken the place of its folder. When Dagu
cannot read a file, such as one in a folder without permission, reading its item fails, and the item keeps the
status it had.

## Calling the tool

The input is a JSON object:

| Field | Type | Meaning |
| --- | --- | --- |
| `action` | string | Required. `publish`, `pull` or `discard` |
| `mode` | string | `preview` or `apply`. The default is `preview`. |
| `items` | list | Required for `publish` and `discard`: 1 to 500 items. `pull` does not take it. |
| `message` | string | Required for `publish`: the [commit message](#commit-message). `pull` and `discard` do not take it. |
| `namespace` | string | The [namespace](#namespaces) |

Each entry of `items` is an object:

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | Required. The ID of the item. An ID can appear only once. |
| `revision` | string | Required. The revision that the client has read |
| `resolves` | string | Only for `publish` of an item in [conflict](#conflicts) |
| `status`, `kind` | string | Ignored. So a client can pass on the items of `dagu_change` and `dagu_read` as they are. |

- A field that the tool does not know, or that the action does not take, is an error.
- `null` counts as not given. Spaces around a string are removed.

## Publish

`publish` puts the listed items on the branch in one commit. Either all of them get there, or nothing changes.

Afterwards, each written item is `synced`, and a deleted one is no longer an item. When every listed item is
already `synced`, Dagu makes no commit and returns `committed: false`. So the same publish, sent twice, makes
only one commit.

**Renames.** A renamed file is two items: the old one with the revision `deleted`, and the new one. This call
publishes both in one commit:

```json
{
  "action": "publish",
  "mode": "apply",
  "items": [
    {"id": "wiki/runbook", "revision": "deleted"},
    {
      "id": "wiki/ops/runbook",
      "revision": "sha256:a0bd8567ec5da5c4c78ef8370994af0b34e5c83c1ebdd28359d297096f8efa75"
    }
  ],
  "message": "Move the runbook under ops"
}
```

### Preview of a publish

A preview checks the items and the message like an apply, and fails in the same cases. It then returns the
operation for each item, the whole commit message and a diff.

It also asks the repository whether the branch has new commits. The answer is in `remote`, or the reason why
there is none is in `remoteError`. The preview succeeds in both cases, but an apply can then fail with
[`remote_ahead`](#when-the-branch-has-new-commits) or `resource_unavailable`. A preview also cannot tell whether
the repository will accept the push.

### Commit message

Dagu adds two lines to `message`, which tell who made the commit:

```text
Retry the extract step

Dagu-Actor: service-account:release-bot
Dagu-Via: mcp (claude-code)
```

- `Dagu-Actor` is the caller: the name of a user, or `service-account:` and the name of the service account. On
  a server without a sign-in, it is `admin`.
- `Dagu-Via` is `mcp`, with the name of the MCP client in parentheses when it is known.
- When `message` already ends with such lines, for example `Co-authored-by`, the two lines join them.
- `message` must not have a line that starts with one of the two names and a colon. Upper and lower case make no
  difference. The call fails with `invalid_tool_input`.

The author of the commit is the one that the settings of Git sync name, not the caller.

### When the branch has new commits

A publish builds on the last sync. When the branch has commits that Dagu has not pulled, the publish fails with
`remote_ahead` and changes nothing. The client then does this:

1. It calls `pull` with `mode: apply`.
2. It sends the same publish again.

The second publish succeeds, unless the pull changed a listed item or found a conflict in it. A pull that failed
does not count.

`publish` does not pull on its own, because a pull can change files that the call does not name.

## Conflicts

An item is in conflict when it changed both in Dagu and on the branch. A pull finds the conflict and leaves the
file in Dagu as it is. A client can end the conflict in two ways:

- **Take the version of the branch.** Call `discard` with the item.
- **Publish a merged version.** Merge both versions, and name the change on the branch in `resolves`.

A merge takes three calls:

1. `dagu_read` with the target `sync_item` returns both versions as `local` and `remote`, and the text that both
   started from as `base`, when it is known. It also returns `remoteCommit`, the commit of the version on the
   branch.
2. `dagu_change` writes the merged version, and returns the new revision.
3. `dagu_sync` publishes it with this revision, and with `remoteCommit` as `resolves`:

```json
{
  "action": "publish",
  "mode": "apply",
  "items": [
    {
      "id": "etl",
      "revision": "sha256:6f0c8cd17145a94aaf4bf9db3c40e5980647e306977dd26055abdd0295303f3d",
      "resolves": "190cccc25994ab74a5c06714919d6e69cb1beb75"
    }
  ],
  "message": "Merge the change of the extract step"
}
```

- Without `resolves`, or with another commit, the call fails with `conflict`. So a publish never overwrites a
  change on the branch that the client does not name.
- A later pull can bring a newer change of the same file. `remoteCommit` is then another one, and the client
  merges again.
- `resolves` on an item that is not in conflict fails with `invalid_tool_input`.
- A conflict does not end when the file is deleted and written again.

**Deleted files.** An item is also in conflict when the file was deleted in Dagu and changed on the branch. It
has the status `conflict` and the revision `deleted`. A publish with `resolves` deletes the file on the branch,
and a `discard` restores it with the version of the branch. A person can do the same on the Git sync page, with
a forced Delete or with Discard.

## Pull

`pull` brings the whole branch into Dagu, like a pull on the Git sync page. [Spec
102](102-namespaces.md#what-a-pull-does) defines which files change and which become conflicts. A pull also works
after somebody has rewritten the history of the branch.

### Preview of a pull

A preview asks the repository for new commits, and lists each item that a pull would change. An item that would
become a conflict has `conflict: true`. The list also has files of the branch that are gone in Dagu and that a
pull would restore.

- **First pull.** Until a pull has finished, the preview returns `firstPull: true` and no list. The first pull
  brings every file of the branch.
- **Node inventories.** `inventoriesChange: true` means that the pull would also change the [node
  inventories](088-node-inventory.md#git-sync). When the inventory file is missing or wrong, the preview fails as
  the pull would.

### Files deleted in Dagu

While publishing is on, a pull keeps a deletion like any other edit, so that a client can still publish it:

| Case | What the pull does |
| --- | --- |
| The branch still has the version of the last sync. | The file stays deleted, and its item stays `missing`. |
| The branch has changed the file. | The file stays deleted, and its item becomes a [conflict](#conflicts). |
| The branch has deleted the file too. | The item is gone. |
| Publishing is off. | The file comes back, since nobody could publish the deletion. |

**When all files are gone.** When the [DAG directory](102-namespaces.md#dag-directory) has none of the synced
files any more, a pull restores all of them, also while publishing is on. Dagu takes such a directory for lost,
for example after a new disk was mounted. The same holds for a directory of Wiki pages, calendars or A2A files
that lies outside the DAG directory.

To delete all files on purpose, publish the deletions before the next pull.

## Discard

`discard` undoes the changes to the listed files in Dagu. The table in [Status of an item](#status-of-an-item)
shows which version each file gets.

```json
{
  "action": "discard",
  "mode": "apply",
  "items": [
    {
      "id": "etl",
      "revision": "sha256:40622319357993844358d4f22df14597a7e96bc200d7101fc26dca0ab1ca5882"
    }
  ]
}
```

A new file has the status `untracked` and cannot be discarded. Delete it with `dagu_change` instead.

Dagu checks every item before it changes the first one. If it then fails to write a file, `message` of the error
names the items that it had already restored.

## Output

A successful result has the fields below, and a text that says what happened and what to do next. A client must
ignore fields that it does not know, since a later release can add some.

### Fields of every result

| Field | Type | Meaning |
| --- | --- | --- |
| `action`, `mode` | string | The action and the mode that Dagu used |
| `applied` | boolean | `true` for `mode: apply` |
| `namespace` | string | The namespace, when the call has one |

### Result of `publish`

| Field | Mode | Meaning |
| --- | --- | --- |
| `repository`, `branch` | Both | The repository, without credentials, and the branch |
| `items` | Both | The [listed items](#listed-items-in-a-result) |
| `message` | `preview` | The commit message with the lines that Dagu adds |
| `diff`, `diffTruncated` | `preview` | The changes as a [diff](#diff) |
| `remote` | `preview` | The state of the branch, when Dagu could read it |
| `remoteError` | `preview` | Why Dagu could not read the branch |
| `committed` | `apply` | Whether Dagu made a commit |
| `commit` | `apply` | The new commit, when there is one |
| `commitUrl` | `apply` | The web page of the new commit, for a repository on `github.com` |

`remote` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `commit` | string | The newest commit of the branch |
| `behind` | boolean | Whether the branch has commits that Dagu has not pulled |
| `changedItems` | list | The IDs of the listed items that these commits change |

### Result of `pull`

A preview returns:

| Field | Type | Meaning |
| --- | --- | --- |
| `repository`, `branch` | string | The repository, without credentials, and the branch |
| `firstPull` | boolean | `true` when no pull has finished. The fields below are then absent. |
| `headCommit` | string | The commit of the last sync |
| `remoteCommit` | string | The newest commit of the branch |
| `items` | list | The items that the pull would change, each with `id` and the boolean `conflict` |
| `inventoriesChange` | boolean | `true` when the pull would change the node inventories. Otherwise absent |

An apply returns:

| Field | Type | Meaning |
| --- | --- | --- |
| `synced` | list | The IDs of items that now match the branch. The list can include items that the pull did not have to change. |
| `deleted` | list | The IDs of items that the pull deleted in Dagu |
| `conflicts` | list | The IDs of the items in conflict |
| `inventoriesUpdated` | boolean | `true` when the pull changed the node inventories. Otherwise absent |

When the pull brings a DAG under a new name, the result can have more fields. [Spec
086](086-backfill.md#renamed-dags) tells what a renamed DAG keeps.

| Field | Type | Meaning |
| --- | --- | --- |
| `suspended` | list | The IDs of new DAGs that are suspended, because the old DAG was |
| `notSuspended` | list | The IDs of new DAGs that are not suspended although the old DAG was. Another DAG has the same name and would be suspended too. |
| `leftWebhooks` | list | Webhooks that still start the old DAG. Each entry has the item IDs `from`, the old DAG, and `to`, the new one. |

### Result of `discard`

| Field | Mode | Meaning |
| --- | --- | --- |
| `items` | Both | The [listed items](#listed-items-in-a-result) |
| `diff`, `diffTruncated` | `preview` | The changes as a [diff](#diff) |

### Listed items in a result

`publish` and `discard` return each item of the call with these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `id`, `kind` | string | The ID and the [kind](#items-and-revisions) of the item |
| `status`, `revision` | string | The status and the revision before the call. After a `discard`, read the item again to get the new revision. |
| `operation` | string | `write` or `delete` for a change of the branch, `restore` for a change in Dagu, or `unchanged` |
| `binary` | boolean | Only in a preview: `true` when the file is not text |

### Diff

`diff` is one text with a unified diff of each item that changes. Two kinds of files have a single line instead:

- a file that is not text
- a file that is larger than 256 KiB before or after the change. The line gives both sizes.

The whole text has at most 64 KiB. `diffTruncated: true` means that it leaves some items out.

## Namespaces

Each [namespace](102-namespaces.md) has its own Git sync. The field `namespace` names the one to use. Upper and
lower case make no difference, and the default is `default`.

- The role of the caller in the namespace decides what is allowed.
- A namespace that the caller cannot see fails with `resource_not_found`, like one that does not exist.

## Errors

A failed call returns an MCP tool result with `isError: true` and an error object:

```json
{
  "code": "stale_revision",
  "message": "these sync items changed since their revisions were read: etl. Nothing changed. Read each with dagu_read target=sync_item, check what changed, then call again with the current revisions.",
  "action": "publish",
  "mode": "apply",
  "details": {
    "items": [
      {
        "id": "etl",
        "status": "modified",
        "revision": "sha256:1527d2a64aa32dffb46f29136b776beba81b5c6dc405f55128db6748df87a903"
      }
    ]
  }
}
```

| Field | Meaning |
| --- | --- |
| `code` | Always present. A client decides by this field. |
| `message` | Always present. A text for the reader, which a client must not parse. |
| `action`, `mode` | The action and the mode of the call. They can be missing when the input is wrong. |
| `field` | The input field with the problem, when it is known |
| `details` | More data for some codes, listed below |

| Code | Cause | What to do |
| --- | --- | --- |
| `invalid_tool_input` | A field or an item breaks a rule of this spec. For `pull`, also: the settings of Git sync lack the token or the SSH key. | Correct the call, or ask an admin to complete the settings. |
| `sync_off` | Git sync is off for the namespace. | An admin turns it on. |
| `push_off` | `publish` while publishing is off | An admin turns publishing on. |
| `pull_pending` | No pull has finished, or the settings name [another folder](102-namespaces.md#what-a-pull-does) since the last pull. | Pull, then send the call again. |
| `stale_revision` | A file has another revision than the listed one. | Read the item again. |
| `conflict` | An item in conflict has no `resolves`, or one with another commit. | [End the conflict](#conflicts). |
| `remote_ahead` | The branch has commits that Dagu has not pulled. | [Pull, then publish again](#when-the-branch-has-new-commits). |
| `push_rejected` | The repository refused the push for another reason, such as a protected branch. | Change the rules of the repository, or bring the change there in another way. |
| `resource_not_found` | No item has the ID, or the namespace does not exist. | Read the items with `dagu_read`. |
| `resource_unavailable` | Dagu cannot reach the repository, or the repository refuses the credentials. Or the [settings conflict with another namespace](102-namespaces.md#refused-settings). | An admin checks the settings. |
| `unauthenticated` | The server needs a sign-in, and the call has none. | Sign in. |
| `unauthorized` | The caller lacks the [right for the action](#who-can-use-it). | Ask an admin for the right. |
| `internal_error` | Any other failure | Read `message`. |

`details` has these fields:

| Code | Fields |
| --- | --- |
| `stale_revision` | `items`: each outdated item with its `id`, its `status` and its current `revision` |
| `conflict` | `item`, the ID, and `remoteCommit`, `remoteAuthor` and `remoteMessage` of the change on the branch |
| `remote_ahead` | `remoteCommit`: the newest commit of the branch |

### What a failed call leaves behind

A call that fails because of its input, a revision, a conflict or a refused push has changed nothing, neither in
Dagu nor on the branch.

A `discard` or a `pull` that fails while it writes files can have changed some of them. Read the state with
`dagu_read` before you go on.
