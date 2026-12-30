# Spec 022: MCP Change Tool

`dagu_change` is the MCP tool with which an AI client changes the workflows, the Wiki pages, the skills and the
other files, such as scripts, of a Dagu server. It can first check a change without writing anything.

## Scope

This spec defines, for each kind of change:

- the fields that a client passes, and the fields that it gets back
- who can make the change
- what a preview checks, and what an apply does
- the errors

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint, sign-in, and the format of `dagu://` URIs | [Spec 020](020-mcp-server.md) |
| `dagu_read`, which reads what this tool changes | [Spec 021](021-mcp-read-tool.md) |
| `dagu_execute`, which starts, stops and retries runs | [Spec 036](036-mcp-execute-tool.md) |
| `dagu_sync`, which brings changes into a Git repository | [Spec 115](115-mcp-sync-tool.md) |
| The YAML of a DAG, and the checks of `dagu validate` | [Spec 002](002-yaml-schema.md) |
| What a DAG keeps when it gets another name | [Spec 086](086-backfill.md#renamed-dags) |
| Runtime profiles | [Spec 070](070-runtime-profiles.md) |
| The format and the path of a Wiki page | [Spec 034](034-wiki-page-format.md) |
| The files and the rules of a skill | [Spec 096](096-skills.md) |
| Namespaces, roles, the library and the DAG directory | [Spec 102](102-namespaces.md) |

## Goal

An AI agent can edit a workflow for a person, and check the edit before it takes effect. A call writes only when it
asks for that with `mode: apply`. A DAG with an error is never saved.

### Example: change a DAG

The DAG `nightly-report` starts each day at 6:00. The agent lets its step try again after a failure.

**1. Preview.** The agent sends the whole new text of the DAG in `spec`:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "name": "nightly-report",
  "spec": "schedule: \"0 6 * * *\"\nsteps:\n  - id: report\n    run: ./report.sh\n    retry_policy:\n      limit: 3\n      interval_sec: 60\n"
}
```

Nothing changes. The result says that the text is valid. It also has the DAG as Dagu understands it in `dag`,
which is left out here:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": true,
  "errors": [],
  "applied": false,
  "dagUri": "dagu://dags/nightly-report/spec",
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

**2. Apply.** The agent sends the same call with `"mode": "apply"`. Dagu checks the text again and saves it:

```json
{
  "mode": "apply",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": true,
  "errors": [],
  "applied": true,
  "created": false,
  "updated": true,
  "dagUri": "dagu://dags/nightly-report/spec",
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

The change is live now. On a server with Git sync, the result also has [`git`](#git-items), with which the agent
can publish the change.

## Terms

- **MCP**: the Model Context Protocol, through which an AI client, such as Claude Code, calls the tools of a
  server.
- **DAG**: a workflow, written in a YAML file. The name of the file without `.yaml` is the name that this tool
  uses.
- **Run**: one execution of a DAG.
- **Skill**: a folder with instructions that AI steps can load. Its main file is `SKILL.md`.
- **Profile**: a set of variables and secrets for a run.
- **Namespace**: a separate area with its own DAGs, Wiki pages and skills, as [Namespaces](#namespaces) describes.
- **Git sync**: the feature that keeps the files of Dagu and a branch of a Git repository in step.

## What the tool can change

The field `type` names the change:

| `type` | What an apply does |
| --- | --- |
| [`upsert_dag`](#dag-changes) | Saves the YAML of a DAG. Creates the DAG when it does not exist. |
| [`rename_dag`](#renaming-a-dag) | Gives a DAG another name |
| [`delete_dag`](#deleting-a-dag) | Deletes a DAG |
| [`set_dag_profile`](#default-profile-of-a-dag) | Sets the profile that a DAG runs with by default |
| [`clear_dag_profile`](#default-profile-of-a-dag) | Removes this setting |
| [`upsert_wiki_page`](#wiki-changes) | Saves the text of a Wiki page. Creates the page when it does not exist. |
| [`rename_wiki_page`](#wiki-changes) | Moves a Wiki page, or a folder with everything in it |
| [`delete_wiki_page`](#wiki-changes) | Deletes a Wiki page, or a folder with everything in it |
| [`upsert_skill`](#skill-changes) | Saves the `SKILL.md` of a skill. Creates the skill when it does not exist. |
| [`upsert_skill_file`](#skill-changes) | Saves another text file of a skill |
| [`delete_skill_file`](#skill-changes) | Deletes one file of a skill |
| [`delete_skill`](#skill-changes) | Deletes a skill with all its files |
| [`upsert_file`](#file-changes) | Saves a file of the DAG directory, such as a script. Creates the file when it does not exist. |
| [`delete_file`](#file-changes) | Deletes a file of the DAG directory |

One call makes one change. The tool cannot write a file that is not text, such as an attachment of a Wiki page.
It also cannot change what is in a profile, or a connection.

## Who can use it

An apply needs one of these roles:

| Change | Role |
| --- | --- |
| DAGs, Wiki pages, skills and files | `developer` or higher |
| Default profile of a DAG | `manager` or higher. `admin` when the new profile is protected |
| DAG in the shared [library](102-namespaces.md#library) | `admin` |

**Where the role counts.** The role in the [namespace](102-namespaces.md#roles) counts.

**What else can stop a change.** These two settings of the server block all changes except those of a default
profile:

- The permission `write_dags` is off.
- [Publishing is off](102-namespaces.md#settings-of-a-git-sync) in Git sync, so that files change only with a
  pull.

**Control by a person.**

- **Approval in the client.** The tool is marked as one that can destroy data. A client can use this mark to ask
  a person before each call.
- **Audit log.** Each call with a correct input adds an entry, also a preview. An apply adds another one for the
  change itself. The entries do not have the text that was written.

## Seeing a change before it happens

Each call has a mode. `preview`, the default, checks the change and writes nothing. `apply` makes the same checks
again, and then makes the change. An apply does not need a preview before it.

A preview tells whether the change is [valid](#checks-of-the-yaml), and lists errors and warnings. It does not
show the difference between the old and the new text. For that, a client reads the old text with
[`dagu_read`](021-mcp-read-tool.md#dag_spec-the-yaml-of-a-dag) and compares the two.

### When an apply fails after a good preview

A preview does not look at everything that can stop an apply:

- **The role.** Only the previews of `upsert_dag`, `set_dag_profile`, `clear_dag_profile`, `upsert_file` and
  `delete_file` check it. For the other types, the caller only needs to see the thing.
- **Git sync.** No preview says that publishing is off.
- **A running DAG.** `rename_dag` fails while the latest run of the DAG is running.
- **An old webhook.** `rename_dag` fails when a deleted DAG has [left a
  webhook](086-backfill.md#when-the-new-name-is-taken) under the new name.
- **Somebody else.** The DAG, the page, the skill or the file can be changed, deleted or renamed between the two
  calls.
- **A new file that Dagu loads as a DAG.** Its preview does not know yet that it is a DAG, makes none of the
  [checks](#checks-of-the-yaml), and does not ask external authorization about the DAG. The apply does both.

In all these cases, the apply returns an [error](#errors) and changes nothing.

## Effect on running workflows

The tool never starts, queues, retries or stops a run. A change can still have an effect on runs:

| What | Effect of a change |
| --- | --- |
| A run that is running, queued or waiting | It keeps the definition that it started with. A retry of an earlier run does the same. When the DAG is deleted, a running run goes on. |
| A step that starts a DAG from another file | It takes that file as it is when the step starts. So a change, a rename or a deletion of the called DAG reaches runs that have not come to this step. |
| A step that loads a skill | It takes the skill as it is when it loads it. |
| The next runs | They use the new definition, and the new default profile. |
| The schedule | The scheduler follows the saved file. A new schedule starts runs without another call, unless the DAG is suspended. |

A DAG with a [restart policy](080-restart-policy.md) also starts by itself after it is saved.

## Edits by somebody else

`spec` and `content` hold the whole new text. They replace the file, and Dagu does not merge.

**DAGs and Wiki pages: the last write wins.** Dagu does not notice that somebody changed the DAG or the page after
the client read it. That edit is then lost. To keep the risk low, a client does this for each change:

1. It reads the text with `dagu_read`, right before the change.
2. It edits this text, and does not write a new one from memory.
3. It sends the preview and the apply without a long wait in between.

The history of a Wiki page keeps the text that was replaced. A DAG has no such history. With Git sync,
[`discard`](115-mcp-sync-tool.md#discard) brings back the version of the last sync.

**Files: a change needs the hash of the text that it replaces.** A client reads the file with
[`dagu_read`](021-mcp-read-tool.md#file-a-file-of-the-dag-directory), and sends its `hash` with the change. When the
file has changed since, the preview and the apply fail with `conflict`, and nothing is written. So no edit of
somebody else is lost. A file that was deleted since gives `delete_file` the error `resource_not_found`.

**Skills: a change during the call is an error.** An apply reads the skill, checks the change and then writes. When
the skill changes in between, the apply fails with `conflict` and writes nothing. It does not notice an edit that
somebody made earlier, after the client read the skill. So the three steps above are right for skills too.

## Calling the tool

The input is a JSON object. All its fields are strings:

| Field | Meaning |
| --- | --- |
| `mode` | `preview` or `apply`. The default is `preview`. |
| `type` | The [change](#what-the-tool-can-change). The default is `upsert_dag`. |
| `name` | The name of the DAG or of the skill |
| `spec` | The whole YAML of the DAG |
| `newName` | The new name of the DAG |
| `profile` | The name of the profile |
| `path` | The path of the Wiki page or folder, without `.md`. For a skill, the path of the file in the skill. For a file, its path in the DAG directory, such as `scripts/load.sh` |
| `content` | The whole text of the Wiki page or of the file |
| `newPath` | The new path of the Wiki page or folder |
| `hash` | The hash of the file, as [`dagu_read`](021-mcp-read-tool.md#file-a-file-of-the-dag-directory) returned it |
| `namespace` | The [namespace](#namespaces) |

Each type requires its fields and takes no others, except `mode`, `type` and `namespace`:

| `type` | Required fields |
| --- | --- |
| `upsert_dag` | `name`, `spec` |
| `rename_dag` | `name`, `newName` |
| `delete_dag`, `clear_dag_profile` | `name` |
| `set_dag_profile` | `name`, `profile` |
| `upsert_wiki_page` | `path`, `content` |
| `rename_wiki_page` | `path`, `newPath` |
| `delete_wiki_page` | `path` |
| `upsert_skill` | `name`, `content` |
| `upsert_skill_file` | `name`, `path`, `content` |
| `delete_skill_file` | `name`, `path` |
| `delete_skill` | `name` |
| `upsert_file` | `path`, `content`, and `hash` for a file that exists |
| `delete_file` | `path`, `hash` |

- A field that the tool does not know, or that the type does not take, is an error.
- `null` counts as not given. Spaces around a string are removed, except in `spec` and `content`.
- `content` can be empty. Every other required field needs a value.
- Modes and types are case-sensitive.
- `upsert_doc`, `rename_doc` and `delete_doc` are old names of the three Wiki types. They still work, and the
  result repeats the old name in `type`.

## DAG changes

The name of a DAG has at most 40 characters: letters, digits, `_`, `-` and `.`. A new name must not end in
`.test`, since such files hold tests.

### Checks of the YAML

`upsert_dag` makes the checks of [`dagu validate`](002-yaml-schema.md#valid-workflow-files), with the
configuration of the server. When the server [requires connections](093-model-connections.md#policy) for models, a
model step without one is an error too. So the tool refuses some files that the web editor and the REST API save.

When the YAML has an error, the call itself still succeeds. The result has `valid: false` and the errors, and
nothing is saved, also with `mode: apply`. This result is shortened:

```json
{
  "mode": "apply",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": false,
  "errors": [
    "Step \"report\": unknown field \"retry_polcy\". Did you mean \"retry_policy\"?"
  ],
  "applied": false
}
```

A client must therefore look at `valid` and `applied`, not only at whether the call failed.

One error of `dagu validate` is missing here: that a step calls a DAG file of another
[namespace](102-namespaces.md) by its path. It would tell the caller which files that namespace has.

### Older DAGs that break a rule

Some DAGs are from before the [rules for documents](002-yaml-schema.md#documents), and [still
run](002-yaml-schema.md#older-files-that-still-run). An edit of such a DAG can leave the problem as it is, and
gets a warning. A problem that the saved DAG does not have is an error.

The most common case is the field `name` in the first document:

| Edit | Result |
| --- | --- |
| Keeps the `name` as it is | Warning |
| Adds a `name`, or changes it | Error |
| Has a `name`, and the saved file is not valid YAML | Warning, since Dagu cannot tell which name it had |
| Removes a `name` that differs from the name of the file | Warning |

The last edit gives the DAG another name. Its run history, its [state](068-state.md) and its default queue stay
under the old one. This tool then does not accept the `name` again, but the web editor does.

### Renaming a DAG

`rename_dag` changes the name of the file, not its text. [Spec 086](086-backfill.md#renamed-dags) defines what the
DAG keeps. These things need attention:

- Earlier runs stay under the old name, unless the DAG gets its name from the field `name`.
- Other DAGs that call the old name are not changed. Their steps no longer find the DAG.
- A provider that trusts the DAG by its file name refuses it under the new name. The result has a
  [warning](#warnings-about-a-dag) for this.

### Deleting a DAG

`delete_dag` deletes the file of the DAG, its webhook and its pin. Its earlier runs stay. A deletion works also
while the DAG is running.

### Default profile of a DAG

The default profile is a setting of the server, not a part of the YAML. A run gets it when its start names no
[profile](070-runtime-profiles.md). [`dagu_read`](021-mcp-read-tool.md#dag_profile-the-default-profile-of-a-dag)
shows the setting and the profile that a run gets.

- The profile must exist and must not be disabled.
- After `clear_dag_profile`, the DAG has the default profile of its namespace, if there is one. The call also
  succeeds when no profile was set.
- The scheduler uses the new setting from the next minute on.

## Wiki changes

```json
{
  "mode": "apply",
  "type": "rename_wiki_page",
  "path": "guides",
  "newPath": "handbook/guides"
}
```

- The attachments and the history of a page move with it, or are deleted with it. A rename or a deletion of a
  folder does this for every page in it.
- Links to a page that moved are not changed in other pages.
- The new path of a rename must be free, and must not be inside the old one.
- A page cannot be inside another page, and cannot have the path of a folder. Both fail with `conflict`.

## Skill changes

This call adds a guide to a skill:

```json
{
  "mode": "apply",
  "type": "upsert_skill_file",
  "name": "refund-policy",
  "path": "references/limits.md",
  "content": "# Limits\n\nAsk a person above 500 EUR.\n"
}
```

- **Files.** `path` is a file under `references/`, `assets/` or `scripts/`. `SKILL.md` changes only with
  `upsert_skill`, and is deleted only with the whole skill.
- **Checks.** Dagu checks the text and the [limits](096-skills.md#the-folder-of-a-skill) of the skill, and for
  `SKILL.md` also its [format](096-skills.md#the-rules). A problem gives `valid: false` with the errors, like a
  wrong DAG.
- **Repairs.** `delete_skill_file` also removes a file or a folder that a skill must not have, such as a
  `README.md` at the top. It cannot delete the three folders themselves.
- **Order.** Only `upsert_skill` creates a skill. The other types need one that exists.

## File changes

The DAG directory of a namespace holds its DAGs, and other files beside them, such as scripts and SQL files.
[Spec 102](102-namespaces.md#dag-directory) defines it. This call adds a script:

```json
{
  "mode": "apply",
  "type": "upsert_file",
  "path": "scripts/load.sh",
  "content": "#!/bin/sh\npsql -f sql/load.sql\n"
}
```

To change the script later, the client reads it with
[`dagu_read`](021-mcp-read-tool.md#file-a-file-of-the-dag-directory), and sends the `hash` of that read along.

- **Same rules as the web UI.** `path` is relative to the DAG directory, with `/`. The tool writes through the
  [files API](102-namespaces.md#files-of-the-dag-directory), with its rights and rules: the paths it refuses, such
  as `.env`, a folder or a Wiki page, the mode of a script, and the folders it makes. A refused path gives
  `invalid_tool_input` with the message of the API, such as the spelling of the path on disk.
- **DAGs.** A file that Dagu loads as a DAG gets the [checks of `upsert_dag`](#checks-of-the-yaml). With an error,
  the result has `valid: false`, and nothing is written. A new DAG file is checked at its apply alone, which fails
  with `invalid_tool_input`. `upsert_dag` and `delete_dag` change a DAG by its name.
- **Git sync.** Both types work also while Git sync is off. A file that a `.gitignore` ignores can be written,
  and is [not in `git.items`](#git-items) unless the repository has it.

## Result

A client must ignore fields that it does not know, since a later release can add some. In the tables of this
spec, a field whose meaning starts with "When" or "Only" is absent in all other cases.

### Fields of every result

| Field | Type | Meaning |
| --- | --- | --- |
| `mode`, `type` | string | The mode and the type of the call, or their defaults |
| `valid` | boolean | Whether the change is right. `false` is possible only for `upsert_dag`, `upsert_skill`, `upsert_skill_file` and `upsert_file`. |
| `applied` | boolean | Whether the change was made |
| `references` | list | The URIs of three [reference topics](021-mcp-read-tool.md#reference-topics): `authoring`, `tools` and `notifications` |
| `git` | object | Only after an apply: the [changed files](#git-items) for Git sync |

### Result of a DAG change

| Field | Type | Meaning |
| --- | --- | --- |
| `dagName` | string | The `name` of the call |
| `dagUri` | string | The URI of the YAML. It is absent for a default profile, and after a rename or a deletion. |
| `errors` | list | Only for `upsert_dag`: the errors as strings. The list is empty when the YAML is valid. |
| `warnings` | list | Only for `upsert_dag` and `rename_dag`, when there are any: the [warnings](#warnings-about-a-dag) |
| `dag` | object | Only for `upsert_dag` with a valid YAML: the DAG as Dagu understands it |
| `created`, `updated` | boolean | Only for `upsert_dag` after an apply: whether the DAG is new, or existed before |
| `newDagName`, `newDagUri` | string | Only for `rename_dag`: the new name, and the URI under it |
| `profile` | string or null | Only for a default profile: the profile, or `null` for `clear_dag_profile` |

### Warnings about a DAG

A warning does not stop an apply. Preview and apply return the same ones. Each warning has a `message` and a
`code`:

| `code` | Meaning |
| --- | --- |
| `deprecated_syntax` | The YAML uses [old syntax](002-yaml-schema.md#warnings). |
| `unknown_step_id` and [other reasons](003-value-resolution.md#reasons) | A reference such as `${steps.x.outputs.y}` cannot work. |
| `host` | The DAG needs something that this server does not have, such as a command. |
| `connection` | There is a problem with a connection, for example that it does not exist. |
| `profile_scoped_schedule_requires_default` | Some schedules run only when the DAG has a certain default profile. `profiles` lists the names. |
| `identity_trust` | Only for `rename_dag`: a provider may trust the DAG by its file name. [Spec 116](116-workload-identity.md#when-a-subject-changes) defines when. |
| `warning` | Anything else, such as a [rule that an older DAG breaks](#older-dags-that-break-a-rule), or a schedule of a library DAG |

### Result of a Wiki change

| Field | Type | Meaning |
| --- | --- | --- |
| `namespace`, `path` | string | The namespace of the call, or `default` when it has none, and the path of the call |
| `wikiPageUri` | string | The URI of the page. It is absent for a folder, and after a deletion. |
| `created`, `updated` | boolean | Only for `upsert_wiki_page`, also in a preview: whether the page is new, or existed before |
| `contentBytes` | integer | Only for `upsert_wiki_page`: the size of the new text |
| `nodeType` | string | Only for a rename or a deletion: `file` for a page, `directory` for a folder |
| `newPath` | string | Only for `rename_wiki_page`: the new path |
| `newWikiPageUri` | string | Only for `rename_wiki_page` of a page: the URI under the new path |

`docUri` and `newDocUri` are old names of the two URI fields. The result has both names.

### Result of a skill change

| Field | Type | Meaning |
| --- | --- | --- |
| `skillName` | string | The `name` of the call |
| `path` | string | Only when the call has it: the path of the file |
| `created`, `updated` | boolean | Only for an upsert, also in a preview: whether the file is new, or existed before |
| `contentBytes` | integer | Only for an upsert: the size of the new text |
| `errors`, `warnings` | list | Only for an upsert: the problems of the new text |
| `skill` | object | Only after an apply that saves or deletes a file: the whole skill after the change |

- A problem has `severity`, `rule`, `message`, and `file` when it is about one file.
- `skill` has the [`hash`](096-skills.md#the-hash) of the new version, `valid`, `errors` and `warnings`. While
  `valid` is `false`, no step can use the skill. A good change can leave a skill in this state when another of its
  files has an error.

### Result of a file change

| Field | Type | Meaning |
| --- | --- | --- |
| `path` | string | The `path` of the call |
| `namespace` | string | Only when the call has it: the namespace |
| `dagName` | string | Only for a file that Dagu loads as a DAG: the name of the DAG |
| `created`, `updated` | boolean | Only for `upsert_file`, also in a preview: whether the file is new, or existed before |
| `contentBytes` | integer | Only for `upsert_file`: the size of the new text |
| `errors`, `warnings` | list | Only for `upsert_file` of a DAG, as for [`upsert_dag`](#result-of-a-dag-change). `warnings` is absent when there are none. |
| `hash` | string | Only after an apply of `upsert_file`: the hash of the new text, for the next change |

### Text and link

The result also has a text for clients that show nothing else. It says whether the change is valid or was made.
The warnings about a DAG follow under the line `Warnings:`, one per line. After an apply of a file change, `hash`
and `git` follow as indented JSON, when the result has them. The text never holds the text of the file.

These results have an MCP resource link to the DAG or the page. After a rename, it leads to the new name:

| Change | `name` of the link | Type |
| --- | --- | --- |
| `upsert_dag`, `rename_dag`, and the preview of `delete_dag` | `dag_spec` | `application/yaml` |
| `upsert_wiki_page`, and `rename_wiki_page` or the preview of `delete_wiki_page` for a page | `wiki_page` | `text/markdown` |

## Git items

An apply changes only the files in Dagu. It does not commit, push or pull. While Git sync is on, and the caller can
read it, the result of a DAG, Wiki, skill or file change has `git`. It lists the changed files, which Git sync calls
items. With it, the client can publish its change and nothing else.

| Field | Meaning |
| --- | --- |
| `git.items` | The items that differ from the branch. Each has the strings `id`, `revision` and `status`, which [Spec 115](115-mcp-sync-tool.md#items-and-revisions) defines. |
| `git.error` | Instead of `git.items`: why Dagu could not read the items. The change itself was made. This also happens when another operation of Git sync takes too long, such as a pull. |

The client passes `git.items` to `dagu_sync` with `action: publish`, as they are.

- **Renames.** The list has the old file, with the status `missing` and the revision `deleted`, and the new one.
  An old file that was never in the repository is left out.
- **Files.** A file that a `.gitignore` ignores is left out, unless the repository has it. A deleted file that was
  never in the repository is left out too. When the file has the item ID of another file, such as `scripts/deploy`
  beside `scripts/deploy.yaml`, `git.error` names both, and one of them needs another name.
- **Wiki pages, folders and skills.** The rename or the deletion of a Wiki page also lists its attachments. For a
  folder or a deleted skill, the list has every file in it. A file that was already missing before the change is
  left out, so that the client does not publish a deletion that somebody else made.
- **Other edits.** Dagu reads the items right after the change. When somebody else saves the same file in this
  moment, the revision stands for their text. The [preview of the publish](115-mcp-sync-tool.md#preview-of-a-publish)
  shows it. For a file, Dagu compares the item with what the change left, and gives `git.error` instead of an item
  that is not so.

## Namespaces

A change belongs to one [namespace](102-namespaces.md). The field `namespace` names it. Upper and lower case make no
difference, and the default is `default`.

- **No access.** A namespace that the caller cannot see fails with `resource_not_found`, like one that does not
  exist.
- **Missing DAGs.** When a rename, a deletion or a change of the profile names a DAG that the namespace does not
  have, `message` names the namespaces that have one, as far as the caller can see them. `upsert_dag` creates the
  DAG instead.
- **Workspaces of v2.** The pages of a v2 workspace belong to the namespace that the migration made of it
  ([Spec 102](102-namespaces.md#wiki-of-migrated-namespaces)).
- **URIs.** The URIs of a DAG end with `?namespace=<name>` when the call names a namespace. A Wiki page has the URI
  `dagu://wiki/{namespace}/{path}`.

## Errors

A failed call returns an MCP tool result with `isError: true` and an error object:

```json
{
  "code": "invalid_tool_input",
  "message": "The spec field is required.",
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "dagUri": "dagu://dags/nightly-report/spec",
  "field": "spec"
}
```

A DAG or a skill with an error in its text is not a failed call. The result then has [`valid:
false`](#checks-of-the-yaml).

| Field | Meaning |
| --- | --- |
| `code` | Always present. A client decides by this field. |
| `message` | Always present. A text for the reader, which a client must not parse. |
| `mode`, `type` | The mode and the type of the call. They can be missing when the input is wrong. |
| `dagName`, `dagUri` | Only for a DAG change: the DAG |
| `skillName` | Only for a skill change: the skill |
| `path`, `wikiPageUri` | The path, and for a Wiki change the page, when the call names them |
| `field` | The input field with the problem, when it is known |
| `details` | More about the problem. When no DAG has the given name, `details.didYouMean` can list up to three similar names. |

| Code | Cause | What to do |
| --- | --- | --- |
| `invalid_tool_input` | A field is unknown, missing, not allowed for the type, or has a wrong value. Or the DAG to rename is running. Or the [path of a file](#file-changes) is refused, or a new file is a DAG with an error. | Correct the call, or wait for the end of the run. |
| `unsupported_change_mode` | `mode` is not `preview` or `apply`. | Correct `mode`. |
| `unsupported_change_type` | `type` is not a type of this tool. | Correct `type`. |
| `resource_not_found` | The DAG, the profile, the Wiki page, the skill, the file or the namespace does not exist, or the caller cannot see it. | Read the list with `dagu_read`. |
| `conflict` | The new name or path is taken, or a [webhook](086-backfill.md#when-the-new-name-is-taken) is left under the new name. Or a skill changed during the call. Or a file is not as the `hash` of the call says: it changed since it was read, `upsert_file` has the `hash` of a file that was deleted since, or no `hash` for a file that exists. A preview gives it too. | Take another name, or delete the webhook. For a skill or a file, read it again and repeat the change. |
| `unauthenticated` | The server needs a sign-in, and the call has none. | Sign in. |
| `unauthorized` | The caller lacks the [right for the change](#who-can-use-it), or the server does not allow changes. | Ask an admin. |
| `resource_unavailable` | The server cannot read or write its data at the moment. | Try again later. |
| `internal_error` | Any other failure | Look at the log of the server. |

After `resource_unavailable` or `internal_error`, a part of the change can be done. Read the state with `dagu_read`
before you go on. After every other code, nothing has changed.
