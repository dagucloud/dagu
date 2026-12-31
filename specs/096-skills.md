# Spec 096: Skills

A skill is a folder of instructions, such as the refund rules of a company. A step that runs an AI model
or a coding agent can use it when the task needs it. Dagu stores skills beside its workflow files, the
DAGs. It checks them, and offers an API and a page to manage them.

## Scope

This spec defines:

- where skills are stored, and which files a skill can have
- the format of the main file, `SKILL.md`, and the rules that Dagu checks
- how a client changes a skill without overwriting the change of somebody else
- the API for skills, and the download as a ZIP file
- the Skills page of the UI

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| How a step names its skills, when it reads them, and how a model reads them through tools | [Spec 090](090-agent-tools.md#skills) |
| How each agent gets the skills of an `agent.run` step | [Spec 091](091-agent-node.md#skills) |
| How a `harness.run` step gets skills, also from GitHub | [Spec 067](067-harness.md#skills) |
| Reading and changing skills through MCP | [Spec 021](021-mcp-read-tool.md), [Spec 022](022-mcp-change-tool.md#skill-changes) |
| Namespaces, and the roles in them | [Spec 102](102-namespaces.md) |

## Goal

Dagu uses the open standard [Agent Skills](https://agentskills.io/specification), so that people can
bring skills that they wrote for other tools. Two promises hold for every skill:

- **A skill is plain files.** A person with an editor, a Git repository and the API can all change it.
- **A skill with an error never reaches a model.** Dagu refuses it and tells the author what is wrong.

This is a complete skill:

```text
skills/pdf-processing/
  SKILL.md
  references/forms.md
  scripts/extract.py
  assets/template.docx
```

Its `SKILL.md`:

```text
---
name: pdf-processing
description: Extract text and tables from PDF files and fill PDF forms. Use when the user works with PDF files.
license: Apache-2.0
metadata:
  author: example-org
  version: "1.0"
---
# PDF processing

Read the form rules in references/forms.md before you fill a form.
```

## Terms

- **Skills directory**: the folder `skills` at the top of the DAG directory of a
  [namespace](102-namespaces.md#dag-directory). Each namespace has its own. Dagu looks for no DAG in it,
  so a skill can hold YAML files. A folder `skills` deeper in the DAG directory has no special meaning.
- **Skill**: a folder in the skills directory. The name of the folder is the name of the skill.
- **Front matter**: the YAML block at the start of `SKILL.md`. It describes the skill.
- **Body**: the Markdown text after the front matter. It holds the instructions.
- **Error**: a broken rule that makes Dagu refuse the skill. No step can use it until somebody repairs
  it.
- **Warning**: a hint for the author. The skill still works.

## The folder of a skill

A skill folder can hold these entries, and nothing else at its top:

| Entry | Content |
| --- | --- |
| `SKILL.md` | Required. The description and the instructions. |
| `references/` | Text that the model reads only when it needs it, such as a detailed guide |
| `scripts/` | Scripts. Dagu itself never runs them. |
| `assets/` | Any other file, such as a template or an image |

The files follow these rules:

- `SKILL.md` and the files of `references/` and `scripts/` are UTF-8 text. A file of `assets/` can be
  binary.
- Links are not allowed, so a skill cannot reach a file outside its folder. This covers symbolic links
  and hard links, and also the skill folder itself. Copy a skill into the skills directory. Do not link
  it.
- Hidden files and folders, whose names start with `.`, are not allowed. This includes the `.DS_Store`
  that macOS creates. The one exception is a file `.gitkeep` inside the three folders.
- A name has no backslash and no control character.

An empty folder does not count as a part of the skill.

These limits are fixed:

| What | Limit |
| --- | --- |
| One file | 4 MiB |
| All files of a skill | 16 MiB |
| Number of files | 256, or 1,024 files and folders together |
| Path of a file in the skill folder | 512 bytes |

## The format of `SKILL.md`

The first line is `---`. The front matter ends at the next line that is only `---`. Everything after that
line is the body. Windows line ends and a byte order mark are accepted.

The front matter has these keys:

| Key | Required | Value |
| --- | --- | --- |
| `name` | Yes | The name of the folder. It has 1 to 64 characters: lower case letters, digits and `-`. It has no `-` at the start or the end, and no `--`. |
| `description` | Yes | What the skill does and when to use it, in 1 to 1,024 characters. It holds no XML tag, such as `<example>`. |
| `license` | No | 1 to 128 characters |
| `compatibility` | No | What the skill needs to work, such as a program, in 1 to 500 characters |
| `metadata` | No | A map for your own data. Each value is a string. |
| `allowed-tools` | No | A string with names of tools, separated by spaces. Dagu only shows it. It gives a step no tool and no permission. |

- Any other key is an error. So is a key that occurs twice.
- Every value is a string, except the map `metadata`. Put quotes around a value that YAML reads as
  something else, as in `version: "1.0"`.
- Line breaks and repeated spaces in `description` become single spaces before Dagu counts its
  characters.
- The front matter has at most 16 KiB.

The body must not be empty, and has at most 64 KiB. Shorter is better, because the model reads the whole
body: Dagu warns above 500 lines or about 5,000 tokens. Move details to `references/`.

### The rules

Dagu reports each problem of a skill with a rule, the file and a message. The rule is a fixed name that a
client can match.

These rules about `SKILL.md` are errors:

| Rule | Problem |
| --- | --- |
| `skill-md-missing` | The folder has no `SKILL.md`. |
| `front-matter-start`, `front-matter-end` | The `---` line at the start or at the end of the front matter is missing. |
| `front-matter-yaml` | The front matter is not valid YAML, is too large, or uses the YAML merge key `<<`. |
| `front-matter-key`, `front-matter-duplicate-key` | A key is unknown, or occurs twice. |
| `name-missing`, `name-type` | `name` is missing, or is not a string. |
| `name-length`, `name-charset`, `name-hyphen-edge`, `name-hyphen-double` | `name` has a wrong length, a character that is not allowed, a `-` at the start or the end, or `--`. |
| `name-folder` | `name` differs from the name of the folder. |
| `description-missing`, `description-type` | `description` is missing or empty, or is not a string. |
| `description-length`, `description-xml` | `description` is too long, or holds an XML tag. |
| `license`, `compatibility`, `metadata`, `allowed-tools` | The value of this key is wrong. |
| `body-empty`, `body-too-large` | The body is empty or too large. |

These rules about the files are errors:

| Rule | Problem |
| --- | --- |
| `root-entry` | The top of the folder has an entry that is not allowed there. |
| `symlink`, `hardlink` | An entry is a symbolic link, or a file has more than one hard link. |
| `folder-link` | The skill folder itself is a symbolic link. |
| `special-file` | An entry is neither a file nor a folder, such as a named pipe. |
| `hidden-file` | A name in one of the three folders starts with `.`. |
| `path` | A name has a character that is not allowed, or a path is too long. |
| `not-utf8` | A file that must be text is not valid UTF-8. |
| `file-too-large`, `total-too-large`, `too-many-files` | The skill breaks one of the size limits. |
| `changing` | The files kept changing while Dagu read them. Try again. |
| `unreadable` | Dagu cannot read a file or a folder, for example because of its permissions. |

These rules are warnings:

| Rule | Hint |
| --- | --- |
| `body-lines` | The body has more than 500 lines. |
| `body-tokens` | The body has more than about 5,000 tokens. Dagu estimates one token for 3.7 bytes. |
| `description-short` | The description has fewer than 20 characters. |
| `reference-depth` | A file is in a subfolder of `references/`. The standard asks for one level. |
| `file-too-large-to-read` | A file of `references/` or `scripts/` is larger than 256 KiB, so a model cannot read it with the tools of Dagu. |

### Skills from other tools

Dagu is stricter than the standard, so a skill that works in another tool can have an error here:

| What the skill has | What to do |
| --- | --- |
| A key that the standard does not list, such as `argument-hint`, `when_to_use` or `model` of Claude Code | Remove it, or move it to `metadata`. |
| Another file at the top of the folder, such as `README.md` or `LICENSE.txt` | Move it to `references/` or `assets/`, or remove it. |
| A link or a hidden file | Put a copy of the file there, or remove it. |
| An XML tag in the description | Write the description without it. |
| A `license` over 128 characters | Name the license, and put its text in a file. |
| A body over 64 KiB | Move a part of it to `references/`. |
| A front matter over 16 KiB, or one with the merge key `<<` | Shorten it, or write the merged keys out. |

## Changes to a skill

The files on disk are the only copy of a skill. Dagu reads them each time it needs the skill. So a change
counts at once and needs no restart, whether it comes from an editor, from Git or from the API.

### The hash

The hash identifies one version of a skill. It has 64 hexadecimal characters. It changes when the path or
the content of a file changes. The time and the permissions of a file do not matter, so two copies with
the same files have the same hash.

A script can compute the hash of a skill without errors, for example to find the version that a run used
in a Git repository. It is the SHA-256 of the text that `sha256sum` prints for the files, sorted by the
bytes of their paths. A path is relative to the skill folder, as in `references/forms.md`.

In a skill with errors, the hash can miss a change of a file that is not allowed, such as a file over
4 MiB.

### Preconditions and conflicts

Two people can edit the same skill. So that nobody overwrites a change that they have not seen, each
change through the API names the version that it expects. It has exactly one of these headers:

| Header | The change applies only when |
| --- | --- |
| `If-Match: <hash>` | the skill still has this hash. The hash can be in quotes. |
| `If-None-Match: *` | no skill has this name. Only a request that can create a skill accepts it: `PUT /skills/{name}` and the import. |

When the condition is false, the API answers 409 with the current hash, and changes nothing. The client
then reads the skill again and lets the user decide:

```text
PUT /api/v1/skills/pdf-processing/files?path=references/forms.md
If-Match: 3701b840...

200 {"hash":"278472fb...","errors":[],"warnings":[],"files":[...]}

PUT /api/v1/skills/pdf-processing/files?path=references/forms.md
If-Match: 3701b840...

409 {"code":"conflict","message":"the skill \"pdf-processing\" changed ...","hash":"278472fb..."}
```

Each successful change returns the new hash, which the client sends with its next change.

A client that changes several files one by one writes `SKILL.md` last. Then `SKILL.md` never names a
file that does not exist. An [import](#importing-a-whole-skill) changes all files in one step.

### Several Dagu instances

**One shared skills directory.** Several instances can use the same directory, for example on a shared
volume. Of two changes that expect the same version, only one succeeds, also when they reach different
instances. For this, the clocks of the hosts must agree within 7.5 seconds.

**One copy for each instance, synced with Git.** An instance knows only its own copy. So two instances can
both accept a change of the same version. Git Sync, the feature of Dagu that syncs the DAG directory with
a Git repository, then treats the two changes like changes of any other file. It keeps the execute
permission of the files of a skill.

Dagu puts hidden folders, such as `.locks`, in the skills directory. They hold no skill. When your own Git
setup syncs the directory, let it ignore them.

## The API

The routes are under `/api/v1`. Each route accepts two query parameters: `namespace`
([Spec 102](102-namespaces.md#api)), and `remoteNode`, the name of another Dagu server that answers the
request.

| Route | What it does |
| --- | --- |
| `GET /skills` | Lists the skills. |
| `GET /skills/{name}` | Returns `SKILL.md`, the list of the files, the errors and the warnings of a skill. |
| `PUT /skills/{name}` | Creates a skill, or replaces its `SKILL.md`. The body is `{"content": "<text>"}`. |
| `DELETE /skills/{name}` | Deletes a skill with all its files. |
| `POST /skills/{name}/import` | Creates or replaces a whole skill. |
| `GET /skills/{name}/files?path=` | Returns one file as it is stored. |
| `PUT /skills/{name}/files?path=` | Writes one file of `references/`, `scripts/` or `assets/`. The body is the content of the file, with the type `application/octet-stream`. |
| `DELETE /skills/{name}/files?path=` | Deletes one file. |
| `GET /skills/{name}/download` | Downloads one skill as a ZIP file. |
| `POST /skills-download` | Downloads several skills as one ZIP file. The body is `{"names": ["<name>", ...]}`. |

`path` is relative to the skill folder and uses `/`, as in `references/forms.md`. It has no `.` or `..`
part.

### Access

Everybody who can read the namespace can read and download its skills.

A change needs the developer role or above in the namespace, and the permission `write_dags`. While Git
Sync is in read-only mode, the API refuses every change.

### Reading

`GET /skills` returns the first 1,000 skills by name. The field `truncated` is true when there are more.
The list has every folder of the skills directory, also one with errors or without a `SKILL.md`. It leaves
out a folder that is a symbolic link.

The responses use these fields:

| Object | Fields |
| --- | --- |
| A skill in the list | `name`, `description`, `hash`, `valid`, `errors`, `warnings`, `fileCount`, `totalBytes`, `bodyLines`, `bodyTokens` |
| One skill | `name`, `content`, `hash`, `errors`, `warnings`, `files`, `license`, `compatibility`, `allowedTools`, `metadata`, and `summary`, which has the fields of the list |
| An entry of `errors` or `warnings` | `severity`, `rule`, `file`, `message` |
| An entry of `files` | `path`, `size`, `sha256`, `text` |

- `valid` is false when the skill has an error.
- `content` is the whole text of `SKILL.md`.
- `text` is true for `SKILL.md` and for the text files of `references/` and `scripts/`.

`GET /skills/{name}/files` returns the file as an attachment, with the hash of the skill in the header
`ETag`. When the file changes during the transfer, the server closes the connection before the end. So a
complete response always belongs to that hash.

### Changing a skill

Every change needs a header of [Preconditions and conflicts](#preconditions-and-conflicts). It returns
`hash`, `errors`, `warnings` and `files` of the changed skill. Only `DELETE /skills/{name}` returns 204
with no body.

- **What Dagu checks.** Dagu refuses a file that breaks a rule. It does not refuse the change because of
  another problem that the skill already had. The response lists that problem.
- **Deleting a file.** Folders that become empty go too. `SKILL.md` and the three folders of a skill
  cannot be deleted this way.
- **Repairing a skill.** `DELETE` with a path also removes an entry that is not allowed, such as a
  `README.md` at the top. It removes an extra folder with its content, and a link without its target.
- **Permissions.** A file that the API writes is not executable.

### Importing a whole skill

The import takes every file of a skill in one request. The content of each file is in base64:

```text
POST /api/v1/skills/pdf-processing/import
If-None-Match: *

{"files": [{"path": "SKILL.md", "content": "LS0tCm5hbWU6..."}, ...]}
```

- The files must include `SKILL.md` and form a skill without errors.
- No path has a colon, and no two paths differ only by case, so that the skill works on every system.
- With `If-Match`, the import replaces the skill. It deletes each file that the request does not have. A
  reader sees the old skill or the new one, never a mix. On Windows, a reader can find no skill for a moment,
  because Windows cannot swap two folders in one step. If Dagu stops in that moment, the old skill stays in a
  folder beside it whose name starts with `.replaced-`.
- With the query parameter `dryRun=true`, Dagu makes the same checks and returns the same response, but
  changes nothing.

A replacement is not possible in these cases, and gives 409. The existing skill stays:

- The existing skill has errors. Repair it or delete it first. When one of the errors is a symbolic link,
  the status is 400 instead.
- On Windows, another program has a file of the skill open. Close it first.
- On Linux and macOS, the file system cannot swap two folders in one step. This can be so on a network file
  system. Change the files one by one instead.

### Error responses

An error has `code` and `message`. For broken rules, it also has `issues`, a list with the fields of
`errors`.

| Status and code | Cause |
| --- | --- |
| 400 `bad_request` | The name of the skill, the path or the body is not valid. The body has an unknown field, or a file does not have the type `application/octet-stream`. |
| 400 `bad_request` | The content breaks a rule of a skill, or the change would go through a symbolic link. `issues` lists the rules. |
| 400 `bad_request` | The precondition is not valid. The request has both headers, a value that is not a hash, or `If-None-Match` where nothing can be created. |
| 400 `bad_request` | A download breaks a [limit](#download-as-zip). |
| 403 | The user may not change skills, or Git Sync is in read-only mode. |
| 404 `not_found` | The skill or the file does not exist. |
| 409 `conflict` | The skill does not have the expected version. `hash` is the current one. |
| 409 `conflict`, without `hash` | The skill is changing at this moment, or another change held it for more than 15 seconds. Try again. |
| 409 `conflict`, without `hash` | An import [cannot replace](#importing-a-whole-skill) the skill. |
| 413 `payload_too_large` | The body is over 8 MiB, or over 24 MiB for an import. Or the file that a `/files` route reads or writes is over 4 MiB. |
| 428 `bad_request` | A change has neither `If-Match` nor `If-None-Match`. |
| 500 `internal_error` | Dagu cannot read or write the files, for example because of their permissions. |

### Audit log

Each change and each download gives an event in the audit log: `skill_update`, `skill_import`,
`skill_delete`, `skill_file_write`, `skill_file_delete` or `skill_download`. The event names the skill,
and never holds its content. A dry run gives no event.

## Download as ZIP

The ZIP file has one folder `<name>/` for each skill, with the files as they are stored. The download of
one skill is named `<name>.zip`. The download of several is named `skills-<date>.zip`, with the date in
UTC. The same skills give the same bytes, as long as the version of Dagu is the same.

**Skills with errors.** The owner can download such a skill to repair it. These entries are not in the ZIP
file:

- links, and files with more than one hard link
- hidden files, except `.gitkeep`
- files over 4 MiB
- folders at the top of the skill that are not allowed there

**Permissions.** The ZIP file does not keep the execute permission of a script.

**Limits.** Dagu checks the whole request before it sends the first byte. It sends an error and no ZIP
file when:

- a skill does not exist
- the request names more than 100 skills
- the files have more than 256 MiB together
- the name of a skill has a colon, or two names differ only by case, since some systems cannot unpack them

When a file changes during the download, the server closes the connection. The client gets an incomplete
download, never a file with mixed content.

## The Skills page

The page **Skills** is in the sidebar under **Resources**. The Skills section of a step in the editor links
to it. The page shows the skills of the selected namespace and remote node.

**List.** The page lists the skills with their descriptions, errors and warnings, and marks each skill
that Dagu refuses. A user can select up to 100 skills and download them as one ZIP file.

**One skill.** Each skill has a page with its files, errors and warnings.

- Everybody who can open it can read the text files. For a file of `assets/`, the page shows only the
  size.
- A user who may change skills can create a skill, edit its text files, and add, replace or delete a file.
  They can also delete the skill. The page asks before it deletes something.
- The page asks before the user leaves it with unsaved changes.
- Cmd+S on macOS, and Ctrl+S on Windows and Linux, save the open file.

**Conflicts.** When somebody else changed the skill, the page does not save. It says so and keeps the text
in the editor, so that the user can copy it. To save again, the user reloads the skill, which discards
the text.

**Preview.** A Markdown file has a preview, which also shows unsaved changes. A link to a file of the skill
opens that file. An image of the skill is shown. For an image from the internet, the preview shows only
its text, so it contacts no other server.

**Add skill.** A user can create a skill from scratch, or import skills from one of these sources:

- a Markdown file, which becomes the `SKILL.md`, a folder or a ZIP file, also by drag and drop
- the URL of a public GitHub repository, or of a folder in it. The browser of the user reads the files,
  not the Dagu server.

The import finds each skill by its `SKILL.md`:

1. The page lists the skills that it found, with the files that it takes and the files that it leaves out.
   Only new skills are selected. The user selects each skill that replaces an existing one.
2. The page checks the selected skills with a dry run, and shows the files that a replacement changes or
   deletes.
3. The user confirms, and the page imports one skill after the other. It stops at the first failure, and
   says which skills it imported.

In a whole GitHub repository, the import ignores skills in folders named `testdata`, `fixtures` and
`__fixtures__`, since they are usually test data. Give the URL of such a folder to import them.

## Security

- The text of a skill becomes instructions for a model. A harmful skill can turn a model against its task.
  Read a skill before you import it.
- Put no secret in a skill. Everybody who can read the skills directory, the API or a ZIP file can read it.
