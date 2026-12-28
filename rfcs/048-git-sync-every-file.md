# RFC 048: Git Sync for Whole Workflows

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 003](003-projects.md),
  [Spec 102](../specs/102-namespaces.md#git-sync)
- **Amends:** [RFC 042](042-git-sync-over-mcp.md) (item names, publishing after
  the branch moved, the REST API, and the page)
- **Issues:** #2277, #3249, #5840, #5851
- **Affected areas:** `gitsync`, `persis/file/dag`, `spec`, `cmd`, `service/frontend`,
  `service/mcp`, `api/v1`, `ui`, `specs` (002, 021, 022, 068, 086, 102, 115),
  `conformance`, `docs`

A workflow and its scripts belong together. Git sync publishes and pulls them as one.

Today it handles each file alone, and that goes wrong in three ways:

- You publish a new `etl.yaml` without its new `extract.sh`. It fails on every other
  server.
- A pull brings a new `etl.yaml` but keeps your edited `load.sh`. The workflow now runs
  a mix that nobody wrote, and the pull reports success.
- A pull rewrites a script while it runs. The script prints lines of both versions, and can
  still succeed.

With this RFC, a workflow can be a folder:

```text
etl/
  etl.yaml             the workflow "etl"
  extract.sh
  load.py
billing.yaml           a workflow in a single file, as today
scripts/notify.sh      shared by several workflows
```

The page of the workflow shows what Git does not have yet:

```text
etl                              2 changes are not in Git    [Publish]
```

**Publish** opens one small dialog:

```text
Publish etl to main

  etl.yaml       changed    by you, 10:12
  extract.sh     new        by you, 10:12

Message  [ Update etl ]
                                              [Cancel]   [Publish]
```

- **Nothing is forgotten.** The whole folder goes out, so nothing has to be declared.
- **Nothing is mixed.** A pull brings a whole workflow or none of it.
- **Nothing is copied.** Runs use the files in the folder, as today. Fix a script, press
  **Retry**, and the run goes on with the fixed one.
- **No detour.** You publish where you edit. The Git Sync page is for conflicts, shared
  files, and setup.

## What changes

| Situation | Today | With this RFC |
| --- | --- | --- |
| New script beside a DAG | Never offered | Goes out with its folder. For a single file, the publish asks |
| Publish an edit | On the Git Sync page, file by file | On the page of the workflow |
| You and Git changed the same workflow | Some files are replaced, others are not | The whole workflow waits for you |
| Pull while a script runs | The run can mix both versions and still succeed | The running script finishes unchanged |
| Fix a script, then retry | Works | Works |
| A colleague's unfinished workflow | Selected | Listed with their name, not selected |
| A new `.env` or a token in a file | No check | Blocked on the server |
| Disk not mounted, or folder not readable | **Delete all missing** deletes the files in Git | Nothing is deleted |
| Someone else pushed first | Publish refused | Publish works if they changed other workflows |
| Empty repository | Pull and publish both fail | The first publish creates the branch |

## Decisions

| Question | Proposal | Price |
| --- | --- | --- |
| **1.** Is `etl/etl.yaml` a workflow without any setting? | Yes | An upgrade can find workflows that were never loaded before. They start [suspended](#breaking-changes) |
| **2.** Does a publish take a colleague's edit in the same workflow? | Yes, and it names them. Both edits already run together on this server | You cannot publish only your half |
| **3.** Are items named by path, `etl.yaml` instead of `etl`? | Yes, before the first v3 tag | Breaks REST and MCP clients |
| **4.** May a person publish a blocked file? | Yes, with a reason. Never an agent | A secret can still get out on purpose |
| **5.** What does v3.0.0 wait for? | Steps 1 to 5 of the [rollout](#rollout) | The release comes later |

An agent may write scripts too. Whoever may edit DAGs can already run any command.

## A workflow can be a folder

A folder is a workflow when it holds a DAG file with its own name, such as
`etl/etl.yaml`. Dagu looks for one at the top of the DAG directory, and at any depth with
`dag_discovery.recursive`.

```yaml
# etl/etl.yaml
working_dir: .                      # start steps in this folder
steps:
  - id: extract
    run: ./extract.sh
  - id: notify
    depends: extract
    run: ../scripts/notify.sh       # shared with other workflows
```

- **Runs do not change.** `working_dir: .` works as today, and so do `dependencies` for
  steps on a worker. When a step does not find a script that lies in the folder, the error
  shows the line `working_dir: .` to add.
- **Everything in the folder belongs to the workflow,** also in subfolders, except what
  [the list never shows](#from-the-git-sync-page).
- **Other DAG files in the folder are its child DAGs.** They are not listed and have no
  schedule. With `dag_discovery.recursive` they are listed, as today.
- **A call looks in its own folder first.** When `etl` calls `load`, Dagu takes
  `etl/load.yaml`, then `load.yaml` of the namespace, then the library. Today `load.yaml` at
  the top wins. Everywhere else the child is named `etl/load`, also for its `dag` state, so
  it never mixes with `billing/load`.
- **Other YAML is just a file.** Only `etl/etl.yaml` and the files that a DAG calls are
  checked as DAGs. So `etl/dbt_project.yml` can be saved.
- **Never a workflow folder:** the DAG directory of a namespace, the library itself, Dagu's
  own folders such as `wiki` and `skills`, and v2 files that run [in
  place](../specs/102-namespaces.md).

Nobody has to move anything. [Workflows in a single file](#workflows-in-a-single-file) keep
working.

### One name, one workflow

`etl.yaml` and `etl/etl.yaml` have the same name. Dagu refuses to create the second one,
since it would take over the schedule and the webhook of the first. When both appear on the
disk, `etl.yaml` stays the workflow, and the page shows an error that names the folder.
Deleting `etl.yaml` then says that the folder takes its place.

### Move, rename, and delete

| Action | What happens |
| --- | --- |
| Move `etl.yaml` to `etl/etl.yaml` | The name stays, and with it the runs, the schedule, the webhook, the pin, and an open backfill. Git sync shows one change |
| Rename a workflow folder | The whole folder moves, also ignored files. Refused when the target folder exists |
| Delete a workflow folder | Files that Git sync can list are deleted. Ignored files and secrets such as `.env` stay, and the dialog names them. Files that Git does not hold are kept for 30 days |

- **A webhook, a pin, and a schedule belong to the name.** They go only when no workflow has
  the name any more. So an agent can write `etl/etl.yaml` and then delete `etl.yaml`.
- **Relative paths start somewhere else after a move.** With **Move to a folder**, Dagu
  shows the lines to change first, such as `dotenv: ../.env` for a `.env` that stays
  behind.
- **The path changes,** so an identity with the scope `dag` needs [new
  trust](../specs/116-workload-identity.md#when-a-subject-changes). Dagu warns about it.

## Runs use the files as they are

A run reads a script when its step starts, as today. Dagu makes no copy and pins no version.

- **A retry uses the files as they are now.** After a script made a run fail, fix the script
  and retry. The steps that succeeded do not run again.
- **A retry uses the YAML of its run,** as today. To use a changed YAML, choose **Edit and
  retry**.
- **A running script never changes.** Dagu writes a new version to a temporary file and
  renames it, so a script that has started ends as it began. This holds for a pull, a save
  on the page, and `upsert_file`, also for workflows in a single file.
- **A pull changes the files of a workflow together.** It prepares all of them first, and
  then renames them within milliseconds. A run that starts in that moment waits.
- **A step that starts after a pull uses the new files.** The preview of the pull names the
  workflows that are running.

## Publish

### From the page of the workflow

The page shows one of these when Git sync is on:

| Text | Button |
| --- | --- |
| `2 changes are not in Git` | **Publish** |
| `Git has a newer version` | **Show changes** |
| `Changed here and in Git` | **Settle** |

The dialog lists each file with who changed it, and a click on a file shows its diff.
One publish makes one commit.

Runs can leave files in the folder. So a new file that nobody wrote in Dagu needs one
choice:

```text
  out.csv        new        not written in Dagu       [Include]  [Ignore]
```

Dagu asks once per file. After that, Git or `.gitignore` knows it.

One of these stops the publish: a [secret](#keep-secrets-out), a new file over 1 MiB, or a
[Git LFS](#files-that-git-filters-change) file. The dialog names the file and offers
**Ignore** and **Publish without it**.

### From the Git Sync page

This page is for several workflows at once, and for files outside any workflow:

```text
Git sync    acme/workflows › main    checked 20 seconds ago    [Check now]

Workflows
  [x] etl                   2 files     by you, 10:12
  [ ] billing               1 file      by mika, yesterday
Other files
  [ ] scripts/notify.sh     changed     used by etl and billing
  [ ] notes/                new folder

Message  [ Update etl ]                     [Publish 1 workflow to main]
```

| Row | Selected |
| --- | --- |
| You changed it in Dagu, also when others did too | Yes |
| Only someone else or an agent changed it | No |
| Changed on disk, so the author is unknown | Only if sign-in is off or one account may publish |
| Other new files and folders | No |

- **A shared file has its own row,** which names the workflows that [run
  it](#scripts-outside-the-folder).
- **A new folder is one row.** Dagu reads its files only when you open or select it. A
  nested Git repository stays closed. **Include its files** publishes them as plain files.
- **A save records the person and the content hash.** The record counts only while the file
  has that hash, so an edit on disk never carries a wrong name.
- **Never listed:** ignored files, `.git`, Dagu's own state and keys, the node inventory,
  the folders of other [namespaces](#namespaces), symbolic links, `.DS_Store`, and old
  `dagu_script-*` files. Dagu does not open or count them.
- **The text of a blocked file is never shown.** Everyone with a role in the namespace can
  read the list, so the row of a `.env` has a name and a reason, but no diff.

### From an agent

Every rule runs on the server, so MCP, the pages, REST, and the CLI cannot differ. An
agent publishes a workflow in two calls.

**1. Write the files.** `upsert_dag` of `dagu_change` becomes `upsert_file`, which writes
any file of the DAG directory:

```json
{
  "type": "upsert_file",
  "mode": "apply",
  "files": [
    {"path": "etl/etl.yaml", "content": "working_dir: .\nsteps:\n ..."},
    {"path": "etl/extract.sh", "content": "#!/bin/sh\n ..."}
  ]
}
```

The result has one item for the workflow, whatever the number of files:

```json
{
  "git": {
    "items": [
      {
        "id": "etl/",
        "status": "modified",
        "revision": "sha256:4062...",
        "files": [
          {"path": "etl/etl.yaml", "status": "modified"},
          {"path": "etl/extract.sh", "status": "untracked"}
        ]
      }
    ]
  }
}
```

**2. Publish.** The agent passes `items` to `dagu_sync` as they are. It cannot forget the
script, since the workflow is one item.

An agent does not publish what it did not write. When the folder also has an edit of
somebody else or a file that nobody wrote in Dagu, the publish fails with
`unconfirmed_files` and names them:

```json
{
  "code": "unconfirmed_files",
  "message": "etl/ also has changes that you did not make.",
  "details": {
    "files": [
      {"path": "etl/load.py", "status": "modified", "changedBy": "mika"},
      {"path": "etl/out.csv", "status": "untracked"}
    ]
  }
}
```

`include: ["etl/load.py"]` publishes a file, and `without: ["etl/out.csv"]` leaves it out.
Leaving out `etl/load.py` works too. The commit message then names it.

| On a page | Over MCP |
| --- | --- |
| See the list | `dagu_read` with `target: sync`. Items gain `changedBy` and `files` |
| **Include**, **Publish without it** | `include` and `without`, each a list of paths |
| See what a pull makes live | `dagu_sync` with `action: pull` and `mode: preview` |
| **Pull 2 changes** | The same call with `mode: apply` and the `commit` of the preview |
| Settle a conflict | `discard`, or `publish` with `resolves`, for the whole folder |
| Read both sides of a conflict | `dagu_read` with `target: sync_item`. For a folder it lists the files, and `path` returns the versions of one |
| **Ignore** | `upsert_file` on `.gitignore` |

Three things need a person: allowing a secret, confirming that most files are gone, and
connecting a repository. An agent gets an error that says so.

| Type | Fields | Old name, still works |
| --- | --- | --- |
| `upsert_file` | `path` and `content`, or `files` for several | `upsert_dag` with `name` and `spec` |
| `delete_file` | `path` | `delete_dag` with `name` |

- **A DAG is still checked as a DAG,** and `rename_dag` stays.
- **All files or none.** When one file is refused or cannot be written, nothing changes.
- **Safe edits.** `dagu_read` gets `target: file`, which returns a text and its revision,
  also while Git sync is off. An `upsert_file` with that `revision` is refused when someone
  else has edited the file.
- **Executable files.** A new file that starts with `#!` becomes executable. `executable`
  sets it explicitly.
- **Limits.** All of this needs the right to edit DAGs, also reading with `target: file`.
  It reaches files that can be listed or are ignored, but no `.env` and no other file
  [blocked by name](#keep-secrets-out). Wiki pages and skills keep their own types. `a2a/`
  and `calendars/` are refused, since they need other rights.

The authoring guide for agents says: write a short script in `run: |`, and use a workflow
folder with `working_dir: .` for a longer one.

### From the CLI or REST

```sh
dagu sync publish etl -m "Add retries"        # the whole workflow
dagu sync publish --changed -m "Tune DAGs"    # files already in Git
dagu sync publish etl --dry-run
dagu sync pull --dry-run
```

`--include <path>` and `--without <path>` settle a file that somebody else changed.
`--allow-secret <path>` with `--reason` publishes a blocked file. `--all` ends with an
error that names `--changed`.

| REST call | Change |
| --- | --- |
| `POST /sync/publish` | New: the fields of `dagu_sync`, and `allowSecrets` of `{id, reason}` for a signed-in person |
| `POST /sync/pull` | Takes `mode` and `commit` |
| `POST /sync/publish-all` | `itemIds` becomes required |
| `GET /sync/status` | Lists only what is not in sync, by page |
| Publish, delete, and move per item | Deprecated |

## Pull changes

Git sync looks for new commits while its page is open. A pull shows what will go live,
then applies exactly that commit:

```text
Git has 3 workflows that differ from this server

  etl          changed    running now, its next steps use the new files
  nightly      new        next run today at 02:00
  billing      changed here and in Git, waits for you      [Settle]

                                        [Cancel]   [Pull 2 changes]
```

- **A whole workflow or none of it.** When a workflow was changed here and in Git, no file
  of it changes, and the version of this server keeps running. Other workflows are pulled.
- **A file that is only here never holds back a pull,** such as an `out.csv` that a run
  made. Only when Git adds the same path, or deletes the workflow, does it wait for you.
- **Settle** shows both versions, and offers **Use Git's version**, **Keep this server's
  version**, and **Combine them** when no file changed on both sides. No conflict markers
  reach the DAG directory.
- **The replaced version is kept** for 30 days, also after a discard, and also a new file
  that Git never had. **Restore my version** brings it back. Over MCP, the result of
  `discard` names the copy, and `dagu_read` returns it.
- **A shared file counts by itself.** An unpublished edit to `scripts/notify.sh` holds back
  Git's change to that file, and not `etl`. The preview names the workflows that run it.
- **Auto sync** pulls on its schedule without asking. When it starts to fail or a workflow
  starts to wait, the notification routes of the namespace get one message, and another
  when it is solved. Otherwise a server would keep running old files and nobody would know.
- **A moved DAG can lose its access.** When an identity in its file has the scope `dag`,
  the provider refuses the DAG under the new path until someone sets up trust again. The
  previews of a pull and a publish say so, as [a rename
  does](../specs/116-workload-identity.md#when-a-subject-changes).
- **If the synced folder is suddenly empty in Git,** the pull stops and changes nothing.
- **Two files with one name,** such as `a.yaml` and `a.yml`, hold back only that DAG.

## Workflows in a single file

`billing.yaml` and the scripts that it runs have no folder that ties them together. So
Dagu looks for them. This needs a [trial](#rollout) first.

| The DAG names | Example | If Git would lack it |
| --- | --- | --- |
| A declared file | `dependencies`, `prompt_files`, a child DAG, a skill | The publish asks |
| A script that exists here | `./load.sh` or `python fit.py` in `run`, also through `consts` or `env` | The publish asks |
| Another file that exists here | `data/raw.csv` in `python fit.py data/raw.csv` | A note with its size |
| A script that exists nowhere | `python build.py` | A warning, since the run may create it |
| A path that cannot be resolved | `$DIR/load.sh` | One hint for all of them |

```text
billing.yaml runs scripts/load.sh, which is not in Git.
On another server, the step "load" would fail.

     [Publish without it]   [Move to a folder]   [Add 1 file and publish]
```

- **Move to a folder** moves the DAG file and the scripts that only it runs into
  `billing/`, and adds `working_dir: .`. Scripts that other DAGs run stay. You see the
  changed lines first. Dagu never moves or rewrites a DAG by itself.
- **Over MCP,** the publish returns `needed_file_missing`, with the items to add in
  `details`. `without` leaves them out.
- **How far it looks.** It also reads the shell scripts it finds, up to 5 levels and 200
  files. It does not look into containers, steps with `nodes`, or Python and Node.js
  imports. The page names the steps that it did not check.
- **A pull holds these files back together,** as far as Dagu has found them.

### Scripts outside the folder

The same search covers what a workflow folder runs outside of it, such as
`../scripts/notify.sh`. The publish asks when Git would lack it, and the row of the script
names the workflows that run it.

A step on a worker cannot reach a file outside the folder, since `dependencies` refuses
`..`. Keep a copy in the folder, or put the shared part into a DAG and call it.

## Files that do not belong in Git

### Ignore a file

Git sync follows `.gitignore`, also in subfolders. **Ignore** shows the line that it adds
to the `.gitignore` at the top of the synced folder. That file then shows as changed like
any other, so a discard undoes it. As in Git, a rule has no effect on a file that is
already committed.

### Files that Git filters change

Git LFS and other filters, which `.gitattributes` names with `filter=`, store something
else in Git than what lies on the disk. Dagu does not run them, so it does not sync these
files. A publish that lists one is refused with `filter_unsupported` and says to use `git`.
A pull leaves the file here as it is and names it.

### Keep secrets out

The server checks each file before the commit, whoever publishes.

- **Blocked by name,** when the file is new: `.env`, `.env.*` except
  `.env.example`, `.env.sample`, and `.env.template`, `.envrc`, `*.pem`, `*.key`,
  `*.p12`, `*.pfx`, `id_rsa` and similar, `.netrc`, `.npmrc`, `.git-credentials`,
  `*.tfvars`, `*.tfstate*`.
- **Blocked by content:** a private key, a token with a known provider prefix, a
  database URL with a password.
- **Hint only:** generic text such as `password: something`. False alarms teach
  people to click past the real ones.

Only text that Git does not hold yet counts, and references such as `${env.TOKEN}` are
fine.

**Publish anyway** takes one file and a reason. Both go into the commit message as the
trailer `Dagu-Allowed`, since the audit log needs a license and keeps 7 days by default.
The commit message is checked for secrets too. The secret is never shown, and never sent
to a provider to test it. `.gitignore` cannot turn the check off. If the check fails to
run, nothing is published.

## Tell deleted files from unreadable ones

A file is deleted only when its folder can be read and the file is not in it. On any other
error the file **cannot be read**, and is never published, pulled over, or deleted.

If more than half of the synced files and at least 10 are gone, publishing stops:

```text
312 of 320 synced files are gone. Is the disk mounted?

        [Check again]   [Restore from Git]   [I deleted them]
```

A pull still restores a lost DAG directory, as today.

## Connect a repository

Dagu compares the branch with the DAG directory before it writes anything.

| Repository | What happens |
| --- | --- |
| Empty | The first publish creates the branch |
| No such branch | `There is no branch "mian"`. Choose **Use main** or **Create mian from main**. Dagu never picks another branch by itself |
| Has files | The page counts files that are equal, only here, only in Git, and different. **Connect and add 12 files** adds those only in Git. Different files become conflicts |
| Holds other code | Dagu proposes the folder that contains the DAGs |

Then choose what the server is for. **People edit here** allows publishing. **This server
only follows Git** turns off editing of every file that Git sync copies, and turns **Auto
sync** on. The base config of `default` is not one of them, so it can still be edited
there, and the dialog says so.

## Namespaces

Each namespace has its own DAG directory, Git sync, list, and roles, as [Spec
102](../specs/102-namespaces.md#git-sync) defines. MCP and REST calls take `namespace`,
which is `default` when left out.

- **Paths stay inside.** No path reaches another namespace, also not from `default` when
  `<namespaces_dir>` lies in its DAG directory.
- **One commit, one namespace.** A change in two namespaces takes two publishes.
- **The library is not synced.** When a DAG calls a library DAG, the publish says that the
  other server needs it too. The library can hold workflow folders as well.
- **`base.yaml` is the base config** of its namespace, so reading and writing it need the
  rights for base configs. `default` keeps its base config elsewhere, so the name is
  refused there.
- **`dagu sync` works on every namespace.** It takes the namespace from `--namespace`,
  `DAGU_NAMESPACE`, or the current directory, as other commands do. Today it refuses all
  but `default`. The CLI and a running server lock the sync state while they change it.

## States and errors

A workflow folder is one item, and has the state of its files together.

| State | API value | Meaning |
| --- | --- | --- |
| In sync | `synced` | Here equals Git |
| Changed here | `modified` | Changed here since the last sync |
| New here | `untracked` | Not in Git |
| Deleted here | `missing` | Deleted here, still in Git |
| Changed in Git | `incoming` (new) | Changed in Git since the last sync |
| Changed on both sides | `conflict` | Changed here and in Git |
| Cannot be read | `unreadable` (new) | Any error except "does not exist" |

| Error | Cause | What to do |
| --- | --- | --- |
| `needed_file_missing` | A DAG would lack a file in Git | Add it, or name it in `without` |
| `unconfirmed_files` | The workflow has changes that the caller did not make | Name them in `include` or `without` |
| `secret_blocked` | A file holds a secret | Remove it. A person can allow it |
| `filter_unsupported` | A Git filter such as LFS handles the file | Publish it with `git` |
| `auth_failed` | The host refused the token or key, such as one that expired | An admin sets a new one |
| `stale_revision` | A file changed after the preview | Read it again |
| `conflict` | The same workflow or file changed in Git | Settle it |
| `push_rejected` | The host refused, as for a protected branch | See the host's message |
| `files_gone` | Most synced files are gone | Check the disk, restore, or confirm |

After any error, the branch, the files here, and the selection are as before.

## Guarantees

1. A publish makes one commit with the listed files and versions, or changes nothing. Its
   trailers name the person and the client, from every caller.
2. A pull never applies a part of a workflow folder.
3. A script that has started is never changed while it runs. The next start, also in a
   retry, uses the file as it is then.
4. A pull never overwrites an edit that Git does not hold. When a person or an agent
   chooses to replace one, a copy stays for 30 days.
5. A publish never changes a live file. When the branch has moved, the commit goes on top
   of it, unless the same workflow or file changed there.
6. A file that could not be read is never deleted on either side.
7. A file that Dagu knows a DAG needs is never left out without a word.
8. An agent never publishes an edit of somebody else without naming it.

## Rollout

Each step ships for the pages, MCP, REST, and the CLI together.

| Step | Result | When |
| --- | --- | --- |
| 1. Safe today | An unmounted disk no longer deletes files in Git, and a pull no longer changes a running script | Now, also on `release/v2.x` |
| 2. New names | Items named by path | Before the first v3 tag |
| 3. Workflow folders | Found without a setting, their child DAGs, and the rules to move, rename, and delete | v3.0.0 |
| 4. Whole workflows | **Publish** on the page of the workflow, with the secret check and the refusal of filtered files. Pulls that hold back a whole workflow, copies of replaced edits, `dagu sync` for every namespace, `auth_failed` | v3.0.0 |
| 5. Every file | The new Git Sync page with files outside workflows, `upsert_file`, and the first connection | v3.0.0 |
| 6. Preview before a pull | Incoming changes shown first, publishing on top of newer commits, messages from **Auto sync** | v3.0.0 or later |
| 7. Single files | The search for scripts, its question, and **Move to a folder** | After its trial |

Until step 6, a publish is refused when the branch has moved, as today. Until step 7, new
scripts outside a workflow folder are listed but not selected.

**Trial for step 4.** Before it ships, five people put a script beside a DAG, run it, and
publish it with a prototype. Nobody outside the project has tried this design yet.

**Trial for step 7.** The search first ships as a command that prints counts and no names,
for a few users who agree to run it. If it finds 9 of 10 needed files and asks wrongly at
most once in 20 publishes, step 7 ships as described. Otherwise the question becomes a
warning.

### Breaking changes

- **`etl/etl.yaml` is loaded without a setting.** After an upgrade, workflows that Dagu
  finds this way for the first time start suspended, and the Workflows page lists them once.
  So no schedule starts by surprise.
- **A call from `etl/etl.yaml` looks in `etl/` first.** Today a DAG of the same name at the
  top of the DAG directory wins.
- **Item names carry the extension,** `publish-all` needs `itemIds`, and the status lists
  only what is not in sync. Calls still accept `etl` when one item fits.
- **v2 cannot read the new state file,** so the upgrade keeps a copy of the old one.

Apart from that call, runs, retries, queues, and workers do not change. Neither do workflows
in a single file.

## Performance

All numbers here are estimates.

- **Runs.** One more check for a pull in progress when a run starts. No files are copied.
- **Finding workflows.** One more check per folder at the top of the DAG directory, when the
  list of DAGs is read again.
- **Reading the disk for Git.** Today each visible tab asks every 30 seconds, and each
  answer checks every synced file about twice. Now one scan serves all tabs of a
  namespace. It runs when a page opens or gets focus, at most every 30 seconds, and always
  on **Check now**. The page of a workflow checks only the files of that workflow.
- **Cost of a scan.** At 1 ms per check on NFS, 5,000 files take about 5 seconds once,
  instead of 10 seconds per tab every 30 seconds.
- **Asking Git.** One request per minute for a namespace while its Git Sync page is visible.
  Otherwise only **Auto sync** asks.
- **Storage of sync.** About 100 bytes per unpublished edit, and one copy of each replaced
  edit for 30 days. The state file is rewritten once on upgrade.

The design is for up to 10,000 synced files. Above that, the page suggests a narrower
folder.

## Alternatives

- **Give each run a copy of the folder.** A run would never see a change, but a fixed script
  would not reach a retry. It would also store files for every run, send files that nobody
  declared to workers, and change how queues, retries, and builds work.
- **Sync single files and search for scripts everywhere.** An earlier version of this RFC
  did so. It has to guess what belongs together, and asks when it is unsure.
- **Start steps in the folder without `working_dir: .`.** It would save a line, but change
  where the steps of existing DAGs start.
- **Require folders.** Every existing DAG would have to move.
- **One fixed file name,** such as `etl/workflow.yaml`. Every editor tab would have the same
  name, and Dagu takes the name of a DAG from its file.
- **Commit on every save.** Unfinished work would reach every server.

**Pull requests** are left to another RFC. An edit in Dagu is live before the merge, so a
file in review needs a state of its own.

## Risks

- **Files that runs leave in the folder.** A workflow that writes a new file on each run
  asks each time. **Ignore** offers a pattern such as `*.csv`, and the docs say to write
  outputs to the work directory or as artifacts.
- **A pull during a run** can give later steps new scripts with the old YAML, as today. The
  preview names the running workflows. **Auto sync** does not ask.
- **The search for scripts asks wrongly,** and people learn to click past it. The trial
  decides.
- **The `.gitignore` library differs from Git** in a few patterns, such as `[!0-9]`
  ([go-git #2006](https://github.com/go-git/go-git/issues/2006)). Tests pin the result, and
  the secret check does not depend on it.

<details>
<summary><b>Evidence</b></summary>

**Pulls.** In a test on `main`, a colleague had changed `etl.yaml` and `load.sh` together,
and `load.sh` had an edit on the server. The pull replaced `etl.yaml`, kept the old
`load.sh`, and reported success with 1 conflict. In another test, a pull during a run made
a shell script print lines of both versions and one error, and still end with exit code 0.

**Runs.** On v2.32.1, a script made a run fail. After it was fixed, a retry succeeded and
ran only the failed step, with `working_dir: .` and with `dependencies`. A folder with
`working_dir: .` ran its own script, `../scripts/notify.sh`, and `dotenv: ../.env` without
other changes. `etl/etl.yaml` that calls `load` ran `load.yaml` from the top, and not
`etl/load.yaml`. `dagu start etl` does not find `etl/etl.yaml`.

**Deletion and connection.** Tests on `main` reproduced the wrong deletion, for a folder
that cannot be read and for an empty mount point. They also reproduced the failed
connections: an empty repository, and a mistyped branch that passes the connection test. A
pull put the pointer text of a Git LFS file in place of the data, and a publish committed
the data itself.

**Demand.** No user has asked for scripts in the list. #2277 asks where scripts belong, and
#3249 asks for child DAGs that can be called but are not listed.

**Search for scripts.** In one real DAG directory, all 8 references to scripts go through
`consts`. Reading only `run` finds none of them. In 926 GitHub Actions workflows from 26
public repositories, 41% of the shell scripts being run name another file of the
repository.

| Lesson from other tools | Source |
| --- | --- |
| Airflow 3 pinned each run to a version of its files, and users asked for reruns on the latest code | [AIP-66](https://cwiki.apache.org/confluence/x/ZIqSEQ), [Airflow #60887](https://github.com/apache/airflow/issues/60887) |
| Users want an item and all it needs in one change | [Windmill #4445](https://github.com/windmill-labs/windmill/issues/4445) |
| A list of known kinds loses files silently | [Semaphore UI #4282](https://github.com/semaphoreui/semaphore/issues/4282) |
| People object when every new file is added | [Jujutsu #323](https://github.com/jj-vcs/jj/issues/323) |
| Absence read as deletion destroys work | [Kestra #400](https://github.com/kestra-io/plugin-git/issues/400), [Windmill #8468](https://github.com/windmill-labs/windmill/issues/8468) |
| Falling back to another branch deletes files | [Kestra #343](https://github.com/kestra-io/plugin-git/issues/343) |
| Agents that stage everything take unrelated files | [Claude Code #45108](https://github.com/anthropics/claude-code/issues/45108) |
| Developers called half of the secret warnings false | [Rahman et al.](https://par.nsf.gov/servlets/purl/10426380), one company |

</details>

<details>
<summary><b>Acceptance tests</b></summary>

Workflow folders:

- `dagu start etl` runs `etl/etl.yaml` without a setting.
- After a script made a run fail, fixing it and retrying succeeds, and runs only the steps
  that did not succeed.
- A pull during a script does not change its output. The next step uses the new files.
- `etl` calls `etl/load.yaml` also when `load.yaml` lies at the top. It is not listed.
- After `etl.yaml` moves to `etl/etl.yaml`, its runs, schedule, and webhook are still
  there, and an open backfill goes on.
- With `etl/etl.yaml` in place, creating `etl.yaml` is refused.
- Deleting `etl/` keeps `etl/.env`.
- After an upgrade, a workflow folder with a schedule does not run until someone turns it
  on.

Publish and pull:

- An agent writes a DAG and its script with one `upsert_file`, and publishes both by passing
  its `git.items` on unchanged.
- An `upsert_file` with an invalid DAG writes no file, also not the script. One with
  `etl/dbt_project.yml` works.
- An agent that publishes `etl/` with a colleague's edit gets `unconfirmed_files`.
- A viewer sees the name of a blocked `.env`, and not its text.
- An `out.csv` that a run made does not hold back a pull, and is not published without a
  choice.
- `upsert_dag` and `delete_dag` work as before.
- When Git and this server changed different files of a workflow, a pull changes none of
  them. **Combine them** takes both.
- After **Use Git's version**, **Restore my version** brings the edit back.
- After a commit to another workflow, a publish succeeds and no live file changes. After one
  to the same workflow, nothing is published.
- A colleague's workflow is listed with their name and not selected.
- A new `.env` is refused, and an agent cannot allow it.
- A file with `filter=lfs` is not published, and a pull does not touch it here.
- With a folder made unreadable, **Delete all missing** deletes nothing. With an empty DAG
  directory, a publish stops with `files_gone`, and a pull restores the files.
- An empty repository gets its first commit from the page. A mistyped branch is named before
  anything is written.
- `dagu sync publish --namespace intraday` publishes to the repository of `intraday`.
- An expired token gives `auth_failed`, and a failing **Auto sync** sends one message.
- A second open tab causes no more file checks.

</details>
