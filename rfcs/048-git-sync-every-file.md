# RFC 048: Git Sync for Whole Workflows

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 003](003-projects.md),
  [Spec 102](../specs/102-namespaces.md#git-sync)
- **Amends:** [RFC 042](042-git-sync-over-mcp.md) (item names, publishing after
  the branch moved, the REST API, and the page),
  [Spec 035](../specs/035-file-dependencies.md) (files outside the folder, retries)
- **Issues:** #2277, #3249, #5840, #5851
- **Affected areas:** `gitsync`, `persis/file/dag`, `runtime`, `spec`, `cmd`,
  `service/frontend`, `service/mcp`, `api/v1`, `ui`, `specs` (002, 013, 021, 022, 035,
  102, 115), `conformance`, `docs`

A workflow and its scripts belong together. Dagu publishes, pulls, and runs them as one.

Today it handles each file alone, and that goes wrong in three ways:

- You publish a new `etl.yaml` without its new `extract.sh`. It fails on every other
  server.
- A pull brings a new `etl.yaml` but keeps your edited `load.sh`. The workflow now runs
  a mix that nobody wrote, and the pull reports success.
- A file changes during a run. One run mixes two versions, and can still succeed.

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
- **Nothing is mixed.** A pull brings a whole workflow or none of it, and a run keeps the
  files that it started with.
- **No detour.** You publish where you edit. The Git Sync page is for conflicts, shared
  files, and setup.

## What changes

| Situation | Today | With this RFC |
| --- | --- | --- |
| New script beside a DAG | Never offered | Goes out with its folder. For a single file, the publish asks |
| Publish an edit | On the Git Sync page, file by file | On the page of the workflow |
| You and Git changed the same workflow | Some files are replaced, others are not | The whole workflow waits for you |
| A file changes during a run | Later steps use the new file | In a folder, the run keeps its files |
| `./extract.sh` beside the DAG file | Not found, since steps start in an empty folder | Found, also on a worker |
| A colleague's unfinished workflow | Selected | Listed with their name, not selected |
| A new `.env` or a token in a file | No check | Blocked on the server |
| Disk not mounted, or folder not readable | **Delete all missing** deletes the files in Git | Nothing is deleted |
| Someone else pushed first | Publish refused | Publish works if they changed other workflows |
| Empty repository | Pull and publish both fail | The first publish creates the branch |

## Decisions

| Question | Proposal | Price |
| --- | --- | --- |
| **1.** Is `etl/etl.yaml` a workflow without any setting? | Yes | An upgrade can find workflows that were never loaded before. They start [suspended](#breaking-changes) |
| **2.** Does a retry use the files of its run? | Yes, for workflow folders. The page also offers the current files | After fixing a script, people must choose the current files |
| **3.** Does a publish take a colleague's edit in the same workflow? | Yes, and it names them. Both edits already run together on this server | You cannot publish only your half |
| **4.** Are items named by path, `etl.yaml` instead of `etl`? | Yes, before the first v3 tag | Breaks REST and MCP clients |
| **5.** May a person publish a blocked file? | Yes, with a reason. Never an agent | A secret can still get out on purpose |
| **6.** What does v3.0.0 wait for? | Steps 1 to 5 of the [rollout](#rollout) | Step 3 is new work, so the release comes later |

## A workflow can be a folder

A folder is a workflow when it holds a DAG file with its own name, such as
`etl/etl.yaml`. Dagu looks for one at the top of the DAG directory, and at any depth with
`dag_discovery.recursive`.

- **Everything in the folder belongs to it,** also in subfolders. Left out are files that
  `.gitignore` names, `.git`, symbolic links, and files [blocked by
  name](#keep-secrets-out). So `.env` is never copied. Dagu reads it from the folder, as
  today.
- **Other DAG files in the folder are its child DAGs.** `dag.run` finds them, but they are
  not listed and have no schedule. With `dag_discovery.recursive` they are listed, as
  today.
- **Moving `etl.yaml` to `etl/etl.yaml` keeps the name,** and with it the runs, the
  schedule, and the links. The path changes, so an identity with the scope `dag` needs [new
  trust](../specs/116-workload-identity.md#when-a-subject-changes). Dagu warns about it.
- **A file wins over a folder.** With both `etl.yaml` and `etl/etl.yaml`, the first is the
  workflow, and the page names the other.
- **Dagu's own folders,** such as `wiki` and `skills`, are never workflows.

Nobody has to move anything. [Workflows in a single
file](#workflows-in-a-single-file) keep working.

### Shared files

A script that several workflows use stays outside, and `dependencies` names it:

```yaml
# etl/etl.yaml
steps:
  - id: extract
    run: ./extract.sh
  - id: notify
    depends: extract
    run: ../scripts/notify.sh
    dependencies: ../scripts/notify.sh
```

In a workflow folder, `dependencies` only adds files from outside the folder. They must
lie in the same DAG directory. The run gets them at the same relative path, so the line
under `run` works in the folder and in a run. Without the declaration the step fails, and
the error shows the line to add.

### Workflows with large data

A run can copy up to [256 MiB](../specs/035-file-dependencies.md#size-limits). Above that,
the run does not start, and the error names the largest files. A workflow that reads
large files in its folder sets `working_dir: .` in the root. Its steps then start in the
folder itself and see every file, but a change can reach a run that has started.

## Each run keeps its files

When a run starts, Dagu copies the workflow folder into the work directory of the run,
and the steps start there. An edit or a pull during the run does not reach it.

Dagu already does this for the files that `dependencies` names. A folder needs no
declaration, and a worker gets the same copy.

- **The run records its version.** The run page shows it, with the Git commit when Git
  holds the same files. So "which script made this number?" has an answer.
- **No half pulls.** A pull and the copy for a run take turns, so no run starts with half
  of a pull. When a crash cuts a pull off, Dagu finishes it before the next run.
- **A child DAG in the folder** uses the version of its parent run. A workflow outside the
  folder is taken as it is when its step starts, as today.

A retry, also an automatic one, uses the files of its run. When the workflow has changed
since, the page asks:

```text
etl has changed since this run.

      [Retry with the files of this run]   [Use the current files]
```

**Use the current files** opens **Edit and retry**, which makes a new run and can keep the
outputs of the steps that succeeded.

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

One of these stops the publish: a [secret](#keep-secrets-out), a new file over 1 MiB, or a
[Git LFS](#files-that-git-filters-change) file. The dialog names the file and offers
**Ignore it** and **Publish without it**. An ignored file is missing in runs too, and the
dialog says so.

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

- **A changed shared file is selected with a workflow that declares it.** The row names the
  other workflows that will get the change.
- **A new folder is one row.** Dagu reads its files only when you open or select it. A
  nested Git repository stays closed. **Include its files** publishes them as plain files.
- **A save records the person and the content hash.** The record counts only while the file
  has that hash, so an edit on disk never carries a wrong name.
- **Never listed:** ignored files, `.git`, Dagu's own state and keys, the folders of other
  [namespaces](#namespaces), symbolic links, `.DS_Store`, and old `dagu_script-*` files.
  Dagu does not open or count them.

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

**2. Publish.** The agent passes `items` to `dagu_sync` as they are. It cannot leave out
the script, since the workflow is one item.

| On a page | Over MCP |
| --- | --- |
| See the list | `dagu_read` with `target: sync`. Items gain `changedBy` and `files` |
| **Publish without it** | `accept: ["etl/raw.csv"]`. The commit message names the file |
| See what a pull makes live | `dagu_sync` with `action: pull` and `mode: preview` |
| **Pull 2 changes** | The same call with `mode: apply` and the `commit` of the preview |
| Settle a conflict | `discard`, or `publish` with `resolves`, as today |
| **Ignore it** | `upsert_file` on `.gitignore` |

Three things need a person: allowing a secret, confirming that most files are gone, and
connecting a repository. An agent gets an error that says so.

| Type | Fields | Old name, still works |
| --- | --- | --- |
| `upsert_file` | `path` and `content`, or `files` for several | `upsert_dag` with `name` and `spec` |
| `delete_file` | `path` | `delete_dag` with `name` |

- **A DAG is still checked as a DAG,** and `rename_dag` stays. It moves the whole folder.
- **All files or none.** When one file is refused or cannot be written, nothing changes.
- **Safe edits.** `dagu_read` gets `target: file`, which returns a text and its revision,
  also while Git sync is off. An `upsert_file` with that `revision` is refused when someone
  else has edited the file.
- **Executable files.** A new file that starts with `#!` becomes executable. `executable`
  sets it explicitly.
- **Limits.** Both need the right to edit DAGs, and reach only files that can be listed or
  are ignored. Wiki pages and skills keep their own types.

The authoring guide for agents says: write a short script in `run: |`, and use a workflow
folder for a longer one.

### From the CLI or REST

```sh
dagu sync publish etl -m "Add retries"        # the whole workflow
dagu sync publish --changed -m "Tune DAGs"    # files already in Git
dagu sync publish etl --dry-run
dagu sync pull --dry-run
```

`--without <path>` leaves a file out. `--allow-secret <path>` with `--reason` publishes a
blocked file. `--all` ends with an error that names `--changed`.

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

  etl          changed    running now, that run keeps its files
  nightly      new        next run today at 02:00
  billing      changed here and in Git, waits for you      [Settle]

                                        [Cancel]   [Pull 2 changes]
```

- **A whole workflow or none of it.** When a workflow was changed here and in Git, no file
  of it changes, and the version of this server keeps running. Other workflows are pulled.
- **Settle** shows both versions, and offers **Use Git's version**, **Keep this server's
  version**, and **Combine them** when no file changed on both sides. No conflict markers
  reach the DAG directory.
- **The replaced version is kept** for 30 days, also after a discard. **Restore my
  version** brings it back. Over MCP, the result of `discard` names the copy, and
  `dagu_read` returns it.
- **Shared files count for each workflow that declares them.** An unpublished edit to
  `scripts/notify.sh` holds back Git's changes to `etl` until you publish or discard it.
- **Auto sync** pulls on its schedule without asking. When it starts to fail or a workflow
  starts to wait, the notification routes of the namespace get one message, and another
  when it is solved. Otherwise a server would keep running old files and nobody would know.
- **A running script never changes.** Dagu writes a new version to a temporary file and
  renames it. This also protects workflows in a single file. `upsert_file` does the same.
- **A moved DAG can lose its access.** When an identity in its file has the scope `dag`,
  the provider refuses the DAG under the new path until someone sets up trust again. The
  previews of a pull and a publish say so, as [a rename
  does](../specs/116-workload-identity.md#when-a-subject-changes).
- **If the synced folder is suddenly empty in Git,** the pull stops and changes nothing.
- **Two files with one name,** such as `a.yaml` and `a.yml`, hold back only that DAG.

## Workflows in a single file

`billing.yaml` and the scripts that it runs have no folder that ties them together. So
Dagu looks for them:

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
  `billing/`. Scripts that other DAGs run stay, and get a line under `dependencies`. You see
  the changed lines first. Dagu never moves or rewrites a DAG by itself.
- **Over MCP,** the publish returns `needed_file_missing`, with the items to add in
  `details`. `accept` leaves them out.
- **How far it looks.** It also reads the shell scripts it finds, up to 5 levels and 200
  files. It does not look into containers, steps with `nodes`, or Python and Node.js
  imports. The page names the steps that it did not check.
- **A pull holds these files back together,** as far as Dagu has found them.
- **Runs read the scripts when each step starts,** as today. Only a workflow folder and
  `dependencies` keep the files of a run.

## Files that do not belong in Git

### Ignore a file

Git sync follows `.gitignore`, also in subfolders. **Ignore it** shows the line that it adds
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

- **Paths stay inside.** No path reaches another namespace, also not a `dependencies` with
  `../`, and not from `default` when `<namespaces_dir>` lies in its DAG directory.
- **One commit, one namespace.** A change in two namespaces takes two publishes.
- **The library is not synced.** When a DAG calls a library DAG, the publish says that the
  other server needs it too.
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
3. A run of a workflow folder uses one version of its files from start to end, also in its
   retries.
4. A pull never overwrites an edit that Git does not hold. When a person or an agent
   chooses to replace one, a copy stays for 30 days.
5. A publish never changes a live file. When the branch has moved, the commit goes on top
   of it, unless the same workflow or file changed there.
6. A file that could not be read is never deleted on either side.
7. A file that Dagu knows a DAG needs is never left out without a word.
8. A script that has started is never changed while it runs.

## Rollout

Each step ships for the pages, MCP, REST, and the CLI together.

| Step | Result | When |
| --- | --- | --- |
| 1. Safe today | An unmounted disk no longer deletes files in Git, and a pull no longer changes a running script | Now, also on `release/v2.x` |
| 2. New names | Items named by path | Before the first v3 tag |
| 3. Workflow folders | Found without a setting, copied for each run and worker without ignored files, retried with their files | v3.0.0 |
| 4. Whole workflows | **Publish** on the page of the workflow, with the secret check and the refusal of filtered files. Pulls that hold back a whole workflow, copies of replaced edits, `dagu sync` for every namespace, `auth_failed` | v3.0.0 |
| 5. Every file | The new Git Sync page with files outside workflows, `upsert_file`, and the first connection | v3.0.0 |
| 6. Preview before a pull | Incoming changes shown first, publishing on top of newer commits, messages from **Auto sync** | v3.0.0 or later |
| 7. Single files | The search for scripts, its question, and **Move to a folder** | After its trial |

Until step 6, a publish is refused when the branch has moved, as today. Until step 7, a
workflow in a single file is held back without its scripts, and its new scripts are listed
but not selected.

**Trial for step 3.** Before it ships, five people put a script beside a DAG, run it, and
publish it with a prototype. Nobody outside the project has tried this design yet.

**Trial for step 7.** The search first ships as a command that prints counts and no names,
for a few users who agree to run it. If it finds 9 of 10 needed files and asks wrongly at
most once in 20 publishes, step 7 ships as described. Otherwise the question becomes a
warning.

### Breaking changes

- **`etl/etl.yaml` is loaded without a setting.** After an upgrade, workflows that Dagu
  finds this way for the first time start suspended, and the Workflows page lists them once.
  So no schedule starts by surprise.
- **In a workflow folder,** steps find the files of the folder where it was empty before,
  `dependencies` adds files and no longer selects them, and a retry keeps the files of its
  run. A root `working_dir` keeps the steps where they start today.
- **Item names carry the extension,** `publish-all` needs `itemIds`, and the status lists
  only what is not in sync. Calls still accept `etl` when one item fits.
- **v2 cannot read the new state file,** so the upgrade keeps a copy of the old one.
- **An older worker** gets no workflow folder. The run fails before its first step, and the
  error asks to upgrade the worker.

Workflows in a single file, settings, and coordinators do not change.

## Performance

All numbers here are estimates.

- **Starting a run.** Only for workflow folders: Dagu reads the files of the folder once.
  Five files take about 10 ms at 1 ms per file operation on NFS.
- **Storage of runs.** Each version is stored once, by its hash, and removed with the last
  run that used it. A run stores the hash, about 70 bytes. When it ends, Dagu removes the
  copies that no step changed. Without this, 100,000 runs a day of a folder with 5 files and
  20 KB would keep 60 GB and 15 million files in 30 days. With it, they add about 7 MB a
  day.
- **Finding workflows.** One more check per folder at the top of the DAG directory, when the
  list of DAGs is read again.
- **Reading the disk for Git.** Today each visible tab asks every 30 seconds, and each answer
  checks every synced file about twice. Now one scan serves all tabs of a namespace. It runs
  when a page opens or gets focus, at most every 30 seconds, and always on **Check now**.
  The page of a workflow checks only the files of that workflow.
- **Cost of a scan.** At 1 ms per check on NFS, 5,000 files take about 5 seconds once,
  instead of 10 seconds per tab every 30 seconds.
- **Asking Git.** One request per minute for a namespace while its Git Sync page is visible.
  Otherwise only **Auto sync** asks.
- **Storage of sync.** About 100 bytes per unpublished edit, and one copy of each replaced
  edit for 30 days. The state file is rewritten once on upgrade.

The design is for up to 10,000 synced files. Above that, the page suggests a narrower
folder.

## Alternatives

- **Sync single files and search for scripts everywhere.** An earlier version of this RFC
  did so. It has to guess what belongs together, needs a question when it is unsure, and
  still lets a run mix two versions.
- **`dependencies: ["*"]`.** It copies a folder for each run today. The author has to
  remember it, it copies `.env` too, and a publish does not know about it.
- **Require folders.** Every existing DAG would have to move.
- **One fixed file name,** such as `etl/workflow.yaml`. Every editor tab would have the same
  name, and Dagu takes the name of a DAG from its file.
- **Start steps in the folder itself.** Two runs would write over each other's files, and a
  pull would reach a running step.
- **Always retry with the current files.** A retry would then not repeat the run. The page
  offers it as a choice.
- **Commit on every save.** Unfinished work would reach every server.

**Pull requests** are left to another RFC. An edit in Dagu is live before the merge, so a
file in review needs a state of its own.

## Risks

- **Data in a folder.** People may keep outputs beside the DAG file, and each new output
  makes a new version. The limit names the largest files, and the docs say to write outputs
  to the work directory or as artifacts.
- **Held back too often.** An edit to a shared file that is never published blocks pulls of
  every workflow that declares it. The message names the file.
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

**Runs.** On v2.32.1, a file was edited during a run. With `dependencies`, the run kept the
first version. Without it, a later step read the edit. A folder with a shell script that
sources another one, a Python module, and a child DAG ran with `dependencies: ["*"]`, which
also copied its `.env`. `../` in `dependencies` is refused today, and `dagu start etl` does
not find `etl/etl.yaml`.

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
| Airflow 3 moved from the latest code to versioned bundles of a DAG and its files | [AIP-66](https://cwiki.apache.org/confluence/x/ZIqSEQ) |
| Its users then asked for reruns on the latest code | [Airflow #60887](https://github.com/apache/airflow/issues/60887) |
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

- `dagu start etl` runs `etl/etl.yaml` without a setting, and `./extract.sh` works on this
  server and on a worker.
- An edit or a pull during a run does not change what its later steps read.
- A retry uses the files of its run. **Use the current files** uses the new ones.
- A child DAG in the folder can be called, and is not listed.
- After `etl.yaml` moves to `etl/etl.yaml`, its runs and schedule are still there.
- With `etl.yaml` and `etl/etl.yaml`, `etl` is the first one, and it is still scheduled.
- After an upgrade, a workflow folder with a schedule does not run until someone turns it on.
- `.env` in the folder sets variables, and is not in the copy of the run.
- 1,000 runs of an unchanged workflow store its files once.

Publish and pull:

- An agent writes a DAG and its script with one `upsert_file`, and publishes both by passing
  its `git.items` on unchanged.
- An `upsert_file` with an invalid DAG writes no file, also not the script.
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
