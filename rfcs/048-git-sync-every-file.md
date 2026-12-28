# RFC 048: Git Sync for Whole Workflows

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 003](003-projects.md),
  [Spec 102](../specs/102-namespaces.md#git-sync)
- **Amends:** [RFC 042](042-git-sync-over-mcp.md) (item names, publishing after
  the branch moved, the REST API, and the page)
- **Issues:** #2277, #3249, #5840, #5851
- **Affected areas:** `gitsync`, `persis/file/dag`, `spec`, `cmd`, `service/frontend`,
  `service/mcp`, `api/v1`, `ui`, `specs` (002, 019, 021, 022, 035, 068, 086,
  102, 115),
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
scripts/notify.sh      used by single files, as today
```

The page of the workflow shows what Git does not have yet:

```text
etl                              2 changes are not in Git    [Publish]
```

**Publish** opens one small dialog:

```text
Publish etl to main

  [x] etl.yaml       changed    by you, 10:12
  [x] extract.sh     new        by you, 10:12
  [ ] load.py        changed    by mika, yesterday

Message  [ Update etl ]
                                              [Cancel]   [Publish]
```

- **Nothing is hidden.** The dialog lists every changed file of the folder, so you see the new
  script. What you wrote is ticked, and only ticked files go out.
- **Nothing is mixed.** A pull brings a whole workflow or none of it.
- **Nothing to declare.** `./extract.sh` works on this host and on a worker, without
  `dependencies`.
- **A fix is enough.** Fix a script, press **Retry**, and the run goes on with the fixed one.
  You can do both in the browser.
- **No detour.** You publish where you edit. The Git Sync page is for conflicts, shared
  files, and setup.

## What changes

| Situation | Today | With this RFC |
| --- | --- | --- |
| New script beside a DAG | Never offered | Listed with its workflow |
| `./extract.sh` in `etl/etl.yaml` | Not found without `dependencies` or `working_dir: .` | Found, also on a worker |
| Fix a script in the browser | Not possible | On the page of the workflow |
| Publish an edit | On the Git Sync page, file by file | On the page of the workflow |
| You and Git changed the same workflow | Some files are replaced, others are not | The whole workflow waits for you |
| Pull while a workflow runs | The run can mix both versions and still succeed | The run keeps the files it started with |
| Fix a script, then retry | Works | Works |
| A colleague's unfinished edit | Selected | Listed with their name, not selected |
| A new `.env` or a token in a file | No check | Blocked on the server |
| Disk not mounted, or folder not readable | **Delete all missing** deletes the files in Git | Nothing is deleted |
| Someone else pushed first | Publish refused | Publish works if they changed other workflows |
| Empty repository | Pull and publish both fail | The first publish creates the branch |

## Decisions

| Question | Proposal | Price |
| --- | --- | --- |
| **1.** Is `etl/etl.yaml` a workflow without any setting? | Yes | An upgrade can find workflows that were never loaded before. They start [suspended](#breaking-changes) |
| **2.** Does a run get the files of its folder without `dependencies`? | Yes, unless the DAG sets `working_dir` or `dependencies` | Each run stores a copy, as with `dependencies` today |
| **3.** Is a colleague's edit selected? | No. It has a checkbox and their name | One more click to send it too |
| **4.** Are items named by path, `etl.yaml` instead of `etl`? | Yes, before the first v3 tag | Breaks REST and MCP clients |
| **5.** May a person publish a blocked file? | Yes, with a reason. Never an agent | A secret can still get out on purpose |
| **6.** What does v3.0.0 wait for? | Steps 1 to 5 of the [rollout](#rollout) | The release comes later |

An agent may write scripts too. Whoever may edit DAGs can already run any command.

## A workflow can be a folder

A folder is a workflow when it holds a DAG file with its own name, such as
`etl/etl.yaml`. Dagu looks for one at the top of the DAG directory.

```yaml
# etl/etl.yaml
steps:
  - id: extract
    run: ./extract.sh
  - id: load
    depends: extract
    run: python load.py
```

- **A run gets the files of the folder,** so `./extract.sh` works. See [What a run
  gets](#what-a-run-gets).
- **Everything in the folder belongs to the workflow,** also in subfolders, except what
  [the list never shows](#from-the-git-sync-page).
- **Other DAG files in the folder are its child DAGs.** They are not listed and have no
  schedule.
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

**With `dag_discovery.recursive`, there are no workflow folders.** Each YAML file in a folder is
a DAG of its own, as today, with the same name, runs, and work directory. Git sync treats it
like a workflow in a single file. When a step of `etl/etl.yaml` does not find a script beside
it, the error names this setting.

### What a run gets

Every run has a work directory of its own, where its steps start. Today it is empty, unless
the DAG declares `dependencies`. In a workflow folder, Dagu copies the files of the folder
into it, as if the DAG had declared them all.

| The DAG has | Steps start in | Copied |
| --- | --- | --- |
| Neither key | The work directory of the run | The folder |
| `dependencies` | The work directory of the run | Only the declared files, as today |
| `working_dir: .` | The folder itself | Nothing, as today |
| Another `working_dir` | That folder | Nothing, as today |

- **The same on this host and on a worker.** Dagu sends the folder to a worker with the run.
  With `working_dir: .`, a worker does not find the files, as today.
- **Runs do not disturb each other.** Two runs at once can both write `out.csv`, and Git sync
  does not see it. Keep such a file as an artifact.
- **Files that `.gitignore` ignores are not copied,** nor `.git` and symbolic links. The log of
  the run names the links.
- **An ignored `.env` does not reach a worker,** as today. Use a
  [stored secret](../specs/069-secrets-providers.md) there. On this host, `dotenv` still reads
  it from the folder.
- **The limits of `dependencies` hold:** 256 MiB, 64 MiB after compression, and 8,192 files.
  Over a limit, the run fails before its first step, and the error names the largest files.
- **The copy goes away with the history of the run,** and on a worker when the run ends, as
  today.
- **Child DAGs of the folder** get the folder too. Dagu reads their YAML from the folder, never
  from the copy.
- **As today:** a `working_dir` in the base config counts too, a workflow with `type: build`
  gets no copy, and steps on SSH nodes and in Kubernetes do not see the files.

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
- **Relative paths start somewhere else after a move.** Before Dagu moves a file, it shows
  the lines to change, such as `dotenv: ../.env` for a `.env` that stays behind.
- **The path changes,** so an identity with the scope `dag` needs [new
  trust](../specs/116-workload-identity.md#when-a-subject-changes). Dagu warns about it.

## A run uses the files from its start

- **A retry uses the files as they are now.** After a script made a run fail, fix the script
  and retry. The steps that succeeded do not run again.
- **A retry uses the YAML of its run,** as today. To use a changed YAML, choose **Edit and
  retry**.
- **No version is kept.** Dagu does not pin a run or a retry to a commit.
- **A pull or an edit does not change a run that has started,** since the run has its copy.
- **Without a copy, a running script still never changes.** This is for `working_dir` and
  for workflows in a single file. Dagu writes a new version to a temporary file and renames
  it, for a pull, a save on the page, and `upsert_file`. The next step uses the new file.
- **A pull changes the files of a workflow together.** It prepares all of them first, and
  then renames them within milliseconds. A run that starts in that moment waits.

## Edit files in the browser

The page of the workflow lists the files of the folder beside the YAML:

```text
etl.yaml    extract.sh    load.py    [Add file]
```

- **A click opens a text file in the editor.** Rename and delete are in its menu. So you can
  open the script of a failed step, fix it, and press **Retry**.
- **Add file** on a workflow in a single file moves it into a folder first, after showing what
  changes.
- **The same rules as for [agents](#from-an-agent)** hold: the right to edit DAGs, no file
  that is blocked by name, and a refused save when someone else has edited the file. A server
  that only follows Git shows the files read-only.

## Publish

### From the page of the workflow

The page shows one of these when Git sync is on:

| Text | Button |
| --- | --- |
| `2 changes are not in Git` | **Publish** |
| `Git has a newer version` | **Show changes** |
| `Changed here and in Git` | **Settle** |

The dialog lists each changed file with a checkbox and who changed it. A click on a file
shows its diff. One publish makes one commit with the ticked files.

| File | Ticked at first |
| --- | --- |
| You wrote it in Dagu | Yes |
| Someone else or an agent wrote it | No |
| In Git, and changed on disk, so the author is unknown | Only if sign-in is off or one account may publish |
| New on disk, by a person or a run, such as `out.csv` | No, unless the DAG [runs it](#find-the-scripts-that-a-dag-runs) |
| New and over 1 MiB | No |
| A [Git LFS](#files-that-git-filters-change) file | It has no checkbox, since Dagu cannot publish it |
| A [secret](#keep-secrets-out) | No. Ticking it asks for a reason |

**Ignore** in the menu of a file adds it to `.gitignore`.

### From the Git Sync page

This page is for several workflows at once, and for files outside any workflow:

```text
Git sync    acme/workflows › main    checked 20 seconds ago    [Check now]

Workflows
  [x] etl                   2 files     by you, 10:12
  [ ] billing               1 file      by mika, yesterday
Other files
  [ ] scripts/notify.sh     changed     used by billing
  [ ] notes/                new folder

Message  [ Update etl ]                     [Publish 1 workflow to main]
```

A click on a workflow opens its files. The same files are ticked at first as in the dialog of
the workflow. Files outside a workflow follow the same table.

- **A shared file has its own row,** which names the workflows that [run
  it](#find-the-scripts-that-a-dag-runs).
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
    {"path": "etl/etl.yaml", "content": "steps:\n  - id: extract\n ..."},
    {"path": "etl/extract.sh", "content": "#!/bin/sh\n ..."}
  ]
}
```

The result has one item for the workflow, with the files that the agent wrote:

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
        ],
        "others": [
          {"path": "etl/load.py", "status": "modified", "changedBy": "mika"}
        ]
      }
    ]
  }
}
```

**2. Publish.** The agent passes `items` to `dagu_sync` as they are. The files under `files`
go out, like ticked files on the page. `others` are changes in the folder that the agent did
not make. To send one too, the agent moves it to `files`.

| On a page | Over MCP |
| --- | --- |
| See the list | `dagu_read` with `target: sync`. Items gain `changedBy` and `files` |
| Tick or clear a file | Add it to `files` of its item, or leave it out |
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
folder for a longer one.

### From the CLI or REST

```sh
dagu sync publish etl -m "Add retries"        # all changed files of the workflow
dagu sync publish etl/etl.yaml etl/load.py    # only these files
dagu sync publish --changed -m "Tune DAGs"    # files already in Git
dagu sync publish etl --dry-run
dagu sync pull --dry-run
```

The output names each file and who changed it. `--allow-secret <path>` with `--reason`
publishes a blocked file. `--all` ends with an
error that names `--changed`.

| REST call | Change |
| --- | --- |
| `POST /sync/publish` | New: the fields of `dagu_sync`, and `allowSecrets` of `{id, reason}` for a signed-in person |
| `POST /sync/pull` | Takes `mode` and `commit` |
| `/dags/{fileName}/files/{path}` | New: read, write, and delete a file of a workflow folder |
| `POST /sync/publish-all` | `itemIds` becomes required |
| `GET /sync/status` | Lists only what is not in sync, by page |
| Publish, delete, and move per item | Deprecated |

## Pull changes

Git sync looks for new commits while its page is open. A pull shows what will go live,
then applies exactly that commit:

```text
Git has 3 workflows that differ from this server

  etl          changed    running now, this run keeps its files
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
  Git's change to that file, and not `billing`. The preview names the workflows that run it.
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

`billing.yaml` has no folder, so a new `scripts/load.sh` that it runs is listed under **Other
files** on the Git Sync page. On a worker, it needs `dependencies`, as today.

### Find the scripts that a DAG runs

Dagu can look for these scripts and tick them. This needs a [trial](#rollout) first. The same
search covers new files in a workflow folder.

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
  `billing/`. Scripts that other DAGs run stay. You see the changed lines first. Dagu never
  moves or rewrites a DAG by itself.
- **Over MCP,** the publish returns `needed_file_missing`, with the items to add in
  `details`. `accept` publishes without them.
- **How far it looks.** It also reads the shell scripts it finds, up to 5 levels and 200
  files. It does not look into containers, steps with `nodes`, or Python and Node.js
  imports. The page names the steps that it did not check.
- **A pull holds these files back together,** as far as Dagu has found them.

### Scripts outside the folder

A workflow folder does not reach `../scripts/notify.sh`, since only its own files are copied.
Put the shared part into a DAG and call it, or keep the script in the folder. With
`working_dir: .` the path works, but not on a worker.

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
| `needed_file_missing` | A DAG would lack a file in Git | Add it, or name it in `accept` |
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
3. A script that has started is never changed while it runs. A retry uses the files as they
   are when it starts.
4. A pull never overwrites an edit that Git does not hold. When a person or an agent
   chooses to replace one, a copy stays for 30 days.
5. A publish never changes a live file. When the branch has moved, the commit goes on top
   of it, unless the same workflow or file changed there.
6. A file that could not be read is never deleted on either side.
7. A file that Dagu knows a DAG needs is never left out without a word.
8. An edit of somebody else goes out only when the caller names or ticks it. A publish of a
   whole workflow from the CLI prints the names.

## Rollout

Each step ships for the pages, MCP, REST, and the CLI together.

| Step | Result | When |
| --- | --- | --- |
| 1. Safe today | An unmounted disk no longer deletes files in Git, and a pull no longer changes a running script | Now, also on `release/v2.x` |
| 2. New names | Items named by path | Before the first v3 tag |
| 3. Workflow folders | Found without a setting, their files in each run, also on a worker, child DAGs, and the rules to move, rename, and delete | v3.0.0 |
| 4. Whole workflows | **Publish** on the page of the workflow, with the secret check and the refusal of filtered files. Pulls that hold back a whole workflow, copies of replaced edits, `dagu sync` for every namespace, `auth_failed` | v3.0.0 |
| 5. Every file | Files in the browser, `upsert_file`, the new Git Sync page with files outside workflows, and the first connection | v3.0.0 |
| 6. Preview before a pull | Incoming changes shown first, publishing on top of newer commits, messages from **Auto sync** | v3.0.0 or later |
| 7. Find scripts | The search for scripts, its question, and **Move to a folder** | After its trial |

Until step 6, a publish is refused when the branch has moved, as today. Until step 7, new
scripts that were not written in Dagu are listed but not ticked.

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
- **Runs of `etl/etl.yaml` get its files,** when it has neither `working_dir` nor
  `dependencies`. Steps start where they start today, but the directory is no longer empty. A
  `git.checkout` into `.` then fails, and so does a folder over the limits. This concerns
  only DAGs that someone starts by path today, as in `dagu start dags/etl/etl.yaml`.
- **A call from `etl/etl.yaml` looks in `etl/` first.** Today a DAG of the same name at the
  top of the DAG directory wins.
- **Item names carry the extension,** `publish-all` needs `itemIds`, and the status lists
  only what is not in sync. Calls still accept `etl` when one item fits.
- **v2 cannot read the new state file,** so the upgrade keeps a copy of the old one.

With `dag_discovery.recursive`, the first three do not apply. Apart from these, runs, retries,
queues, and workers do not change. Neither do workflows in a single file.

## Performance

All numbers here are estimates.

- **Runs of a workflow folder.** Dagu reads and copies the folder for each run, each child run,
  and each retry, as it does for `dependencies` today. A folder of 16 KB with 1,000 runs a day
  takes about 0.5 GB in the 30 days that history is kept by default. One of 1 MB takes 30 GB.
  `.gitignore`, `working_dir: .`, and a shorter history reduce it.
- **On a worker,** an unchanged folder is not uploaded to the coordinator again within an hour.
  The worker downloads it for each run.
- **Other runs.** One more check for a pull in progress when a run starts. No files are copied.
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

- **Start steps in the folder itself.** Two runs at once then write to the same files. In a
  test, one run read the data of the other and succeeded. Outputs would also land in Git, and
  a worker would behave differently.
- **A name for the folder,** as in `$DAG_DIR/extract.sh`. It copies nothing, but makes every
  command and every path in a script longer.
- **Links instead of copies.** A step that writes to a link changes the original, a container
  cannot follow it, and Windows needs special rights for it.
- **Pin a run to a version of its files.** A fixed script would not reach a retry.
- **Workflow folders together with `dag_discovery.recursive`.** A folder there can hold several
  DAGs with schedules of their own. Deleting or renaming one would take the others along.
- **Ask for `dependencies` in a workflow folder.** Everything in the folder belongs to the
  workflow, so the list says nothing new, and a forgotten line makes the run fail.
- **Sync single files and search for scripts everywhere.** An earlier version of this RFC
  did so. It has to guess what belongs together, and asks when it is unsure.
- **Always publish the whole folder.** It would send a colleague's half-finished file.
- **Require folders.** Every existing DAG would have to move.
- **One fixed file name,** such as `etl/workflow.yaml`. Every editor tab would have the same
  name, and Dagu takes the name of a DAG from its file.
- **Commit on every save.** Unfinished work would reach every server.

**Pull requests** are left to another RFC. An edit in Dagu is live before the merge, so a
file in review needs a state of its own.

## Risks

- **A step that changes a file of the folder** changes only the copy, so an `app.db` starts
  fresh in each run. This is so with `dependencies` today. The docs name `working_dir: .` for
  this case.
- **Files that runs leave in the folder** with `working_dir: .` show in the dialog until someone
  ignores them.
- **A half-published workflow.** Someone can clear a file that the others need. The file stays
  in the list as not in Git.
- **A pull during a run** can give later steps new scripts with the old YAML, as today, when the
  run has no copy. **Auto sync** does not ask.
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

**Workers.** On v2.32.1, a worker did not find an `extract.sh` beside the DAG. With
`dependencies: [extract.sh]` it ran, but the variables of `dotenv: .env` were empty until
`.env` was declared too. After a script was fixed, a retry on the worker used the fixed one.

**Two runs at once.** On v2.32.1, two runs of a script wrote `out.csv` and read it back 2
seconds later. With `working_dir: .`, the first run read the data of the second, and both
succeeded. With `dependencies`, each read its own, and the folder of the DAG stayed clean.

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

- `dagu start etl` runs `etl/etl.yaml` without a setting, and `./extract.sh` works without
  `working_dir`.
- A script that made a run fail can be fixed in the browser, and **Retry** then succeeds.
- After a script made a run fail, fixing it and retrying succeeds, and runs only the steps
  that did not succeed.
- The same `etl/etl.yaml` works on a worker. An ignored `out.csv` is not sent. After a fix, a
  retry works there too.
- Two runs at once that write `out.csv` each read their own, and `etl/` stays unchanged.
- With `working_dir: .`, a run copies nothing and writes into `etl/`.
- A run of a folder of 300 MiB fails before its first step, and the error names the file.
- A pull during a run does not change its files. With `working_dir: .`, the running script
  finishes unchanged and the next step uses the new files.
- `etl` calls `etl/load.yaml` also when `load.yaml` lies at the top. It is not listed.
- After `etl.yaml` moves to `etl/etl.yaml`, its runs, schedule, and webhook are still
  there, and an open backfill goes on.
- With `etl/etl.yaml` in place, creating `etl.yaml` is refused.
- With `dag_discovery.recursive`, `etl/etl.yaml` and `etl/daily.yaml` are listed, named, run, and
  deleted as before, each by itself.
- Deleting `etl/` keeps `etl/.env`.
- After an upgrade, a workflow folder with a schedule does not run until someone turns it
  on.

Publish and pull:

- An agent writes a DAG and its script with one `upsert_file`, and publishes both by passing
  its `git.items` on unchanged.
- An `upsert_file` with an invalid DAG writes no file, also not the script. One with
  `etl/dbt_project.yml` works.
- An agent that passes `git.items` on does not publish a colleague's edit in the same folder.
- A viewer sees the name of a blocked `.env`, and not its text.
- An `out.csv` that a run made does not hold back a pull, and is not ticked.
- `upsert_dag` and `delete_dag` work as before.
- When Git and this server changed different files of a workflow, a pull changes none of
  them. **Combine them** takes both.
- After **Use Git's version**, **Restore my version** brings the edit back.
- After a commit to another workflow, a publish succeeds and no live file changes. After one
  to the same workflow, nothing is published.
- A colleague's edit is listed with their name and not ticked.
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
