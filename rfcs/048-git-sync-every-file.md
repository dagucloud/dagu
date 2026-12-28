# RFC 048: Git Sync for Every File

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 003](003-projects.md),
  [Spec 102](../specs/102-namespaces.md#git-sync),
  [Spec 035](../specs/035-file-dependencies.md)
- **Amends:** [RFC 042](042-git-sync-over-mcp.md) (item names, publishing after
  the branch moved, the REST API, and the page)
- **Issues:** #2277, #3249
- **Affected areas:** `gitsync`, `spec`, `cmd`, `service/frontend`,
  `service/mcp`, `api/v1`, `ui`, `specs` (021, 022, 035, 102, 115), `conformance`,
  `docs`

Publish a DAG, and the scripts it runs go with it. If a script is missing, Git
sync says so before anything leaves the server.

Today the page offers a new `etl.yaml`, but not the new `scripts/extract.sh` that
it runs. The author publishes the DAG, it fails on every other server, and
nothing warned them. With this RFC, the page looks like this:

```text
Git sync    acme/workflows › main    checked 20 seconds ago    [Check now]

Changed here
  [x] etl.yaml              edited by you, 10:12
  [ ] billing.yaml          edited by mika, yesterday
New here
  [x] scripts/extract.sh    etl.yaml runs it
  [ ] scripts/old/          new folder

Message  [ Update etl.yaml and scripts/extract.sh ]
                                             [Publish 2 files to main]
```

- **Every file is listed,** so `scripts/extract.sh` appears.
- **A DAG brings its files,** so the script is selected with `etl.yaml`.
- **Only your own work is selected,** so `billing.yaml` waits for mika.

If the author clears the script anyway, the publish asks once:

```text
etl.yaml runs scripts/extract.sh, which is not in Git.
On another server, the step "extract" would fail.

               [Publish without it]   [Add 1 file and publish]
```

An agent gets the same list, the same selection, and the same question [over
MCP](#publish-from-an-agent).

## What changes

| Situation | Today | With this RFC |
| --- | --- | --- |
| New script, or new DAG in a subfolder | Never offered | Listed |
| DAG published without its script | Fails on the other server | Caught before the publish |
| A colleague's unfinished edit | Selected | Listed with their name, not selected |
| A new `.env` or a token in a file | No check | Blocked on the server |
| Disk not mounted, or folder not readable | **Delete all missing** deletes the files in Git | Nothing is deleted |
| Someone else pushed first | Publish refused | Publish works if they changed other files |
| Pull from the page | Goes live at once | Shows what goes live first |
| Pull while a script runs | The run can mix both versions and still succeed | The running script finishes unchanged |
| `a.yaml` beside `a.yml` in Git | The whole pull fails | Only that DAG is held back |
| Empty repository | Pull and publish both fail | The first publish creates the branch |

## Decisions

| Question | Proposal | Reason |
| --- | --- | --- |
| **1.** Name items by path, `etl.yaml` instead of `etl`? | Yes, before the first v3 tag | Breaks REST and MCP clients, and costs more after a release. Without it, `x` and `x.yaml` share one name |
| **2.** Leave other people's edits unselected? | Yes | Reverses today's default. The price is one click |
| **3.** Let a person publish a blocked file? | Yes, with a reason. Never an agent | Without it, people commit the file with another tool |
| **4.** What does v3.0.0 wait for? | Steps 1 to 5 of the [rollout](#rollout) | Steps 6 and 7 add to them without a breaking change |
| **5.** Let an agent write scripts through `dagu_change`? | Yes. `upsert_dag` becomes `upsert_file`, and the old name keeps working | Today it writes only DAGs, Wiki pages, and skills, so an agent on another machine cannot add the script that its DAG runs. A caller who may edit DAGs can already run any command |

## Publish from an agent

Every rule in this RFC runs on the server, so MCP, the page, REST, and the CLI cannot
differ. An agent publishes a DAG with its script in two calls.

**1. Write the files.** The type `upsert_dag` of `dagu_change` becomes `upsert_file`, which
writes any file of the DAG directory. `files` takes a DAG and its scripts together:

```json
{
  "type": "upsert_file",
  "mode": "apply",
  "files": [
    {"path": "etl.yaml", "content": "steps:\n  - id: extract\n ..."},
    {"path": "scripts/extract.sh", "content": "#!/bin/sh\n ..."}
  ]
}
```

The result holds the files to publish, as today. It now also has each file that a changed
DAG needs and Git lacks, even when this call did not write it:

```json
{
  "git": {
    "items": [
      {"id": "etl.yaml", "status": "modified", "revision": "sha256:4062..."},
      {
        "id": "scripts/extract.sh",
        "status": "untracked",
        "revision": "sha256:9d1c...",
        "neededBy": ["etl.yaml"]
      }
    ]
  }
}
```

**2. Publish.** The agent passes `items` to `dagu_sync` as they are. Both files go out
in one commit.

An agent that sends only `etl.yaml` gets an error that holds what the next call needs:

```json
{
  "code": "needed_file_missing",
  "message": "etl.yaml runs scripts/extract.sh, which is not in Git.",
  "details": {
    "items": [
      {
        "id": "scripts/extract.sh",
        "revision": "sha256:9d1c...",
        "neededBy": ["etl.yaml"]
      }
    ]
  }
}
```

| On the page | Over MCP |
| --- | --- |
| See the list | `dagu_read` with `target: sync`. Items gain `changedBy` and `neededBy`. A new folder is one item, and `path` lists its files |
| **Publish without it** | `accept: ["scripts/extract.sh"]`. The commit message names the file |
| See what a pull makes live | `dagu_sync` with `action: pull` and `mode: preview`. Items gain the schedule and whether the DAG runs now |
| **Pull 3 changes** | The same call with `mode: apply` and the `commit` of the preview |
| Settle a conflict | `discard`, or `publish` with `resolves`, as today |
| Ignore a file | `upsert_file` on `.gitignore` |

### One way to write a file

| Type | Fields | Old name, still works |
| --- | --- | --- |
| `upsert_file` | `path` and `content`, or `files` for several | `upsert_dag` with `name` and `spec` |
| `delete_file` | `path` | `delete_dag` with `name` |

The old names work as `upsert_doc` does for `upsert_wiki_page`. The tool description lists
only the new ones, so agents learn one way. `rename_dag` stays, since it moves more than
the file.

- **A DAG is still checked as a DAG.** `upsert_file` on `etl.yaml` makes the checks of
  `upsert_dag`, and `delete_file` does what `delete_dag` does.
- **All files or none.** A preview shows one diff for all files. When one is refused or
  cannot be written, nothing changes. Scripts are written before DAGs, so a crash never
  leaves a new DAG without its script.
- **Safe edits.** `dagu_read` gets `target: file`, which returns the text and the revision
  of a file, also while Git sync is off. An `upsert_file` with that `revision` is refused
  when someone else has edited the file.
- **Executable files.** A new file that starts with `#!` becomes executable. `executable`
  sets it explicitly.
- **Limits.** Reading and writing need the right to edit DAGs, and reach only the DAG
  directory, without the files that are [never listed](#what-the-list-shows). Ignored files
  are allowed. Wiki pages and skills keep their own types.

A short script needs no file. The authoring guide for agents says to write it in `run: |`,
which works on every server and worker, and to use a file for a script that is long or
shared by several DAGs.

Three things need a person: allowing a secret, confirming that most files are gone, and
connecting a repository. An agent gets an error that says so.

## Select files to publish

| File | Selected |
| --- | --- |
| You added, edited, renamed, or deleted it in Dagu | Yes |
| A selected DAG [needs](#check-that-a-dag-has-its-files) it | Yes, with the reason, unless it is over 1 MiB or blocked as a secret |
| Someone else, or an agent, changed it | No |
| Changed on disk, so the author is unknown | Only if sign-in is off or one account may publish |
| Other new files and folders | No |
| New file over 1 MiB, or blocked as a [secret](#keep-secrets-out) | No |

Clearing a DAG also clears the files that only it needed. After the first click,
nothing is selected except files that a newly selected DAG needs.

A save through the page, the API, or MCP records the person and the content hash.
The record counts only while the file still has that hash, so an edit on disk
never carries a wrong name.

### What the list shows

- **A new folder is one row.** Dagu reads its files only when you open or select it.
- **A nested Git repository is one row** and stays closed. **Include its files**
  publishes them as plain files, without `.git`.
- **A YAML file is a DAG only where Dagu loads it.** Elsewhere, such as
  `.github/workflows/test.yml`, it is a file. Today a pull turns it into a DAG.
- **Never listed:** ignored files, `.git`, Dagu's own state and keys, the folders of
  other [namespaces](#namespaces), symbolic links, `.DS_Store`, and the `dagu_script-*`
  files that Dagu left in working directories before v2.8.0. Dagu does not open
  these folders or count what is in them.

### Files that Git filters change

Git LFS and other filters, which `.gitattributes` names with `filter=`, store something
else in Git than what lies on the disk. Dagu does not run them, so it does not sync these
files. Their row says `Git LFS file, publish it with git`, a publish that lists one is
refused with `filter_unsupported`, and a pull leaves the file here as it is and names it.

### Ignore a file

Git sync follows `.gitignore`, also in subfolders. **Ignore** on a row shows the
line it adds to the `.gitignore` at the top of the synced folder. That file then
shows in the list like any other edit, so a discard undoes it. As in Git, a rule has
no effect on a file that is already committed.

If a selected DAG needs an ignored file, the publish names the file and the rule.

## Check that a DAG has its files

Before each publish, Dagu asks: would this DAG find its files on a server that
has only the branch? It looks in the commit it is about to make, not on the disk,
where the file always exists.

| The DAG names | Example | If the commit lacks it |
| --- | --- | --- |
| A declared file | `dependencies`, `prompt_files`, a sub-DAG, a skill | The publish asks |
| A script that exists here | `./extract.sh` or `python fit.py` in `run`, also through `consts` or `env` | The publish asks |
| Another file that exists here | `data/raw.csv` in `python fit.py data/raw.csv` | A note with its size. Never selected |
| A script that exists nowhere | `python build.py` | Warning, since the run may create it |
| A path that cannot be resolved | `$DIR/load.sh` | One hint for all of them |

**A DAG needs what it declares and what it runs.** A file that a script only gets as an
argument may be a small config or gigabytes of data, and Dagu cannot tell which. So it
is named, and the author decides. `neededBy` over MCP follows the same rule, so an agent
never adds a data file by itself. To make such a file needed, declare it in
`dependencies`.

Dagu also reads the shell scripts it finds and checks the scripts that they call,
up to 5 levels and 200 files. Deleting or renaming a file runs the same check on
the DAGs that stay in Git.

It does not look into containers, steps with `nodes`, or Python and Node.js
imports. The page names the steps it did not check, and never says that a DAG is
complete.

The preview of a publish that moves a DAG file also says when the DAG [can lose its
access](#pull-changes).

## Reach a script from any server

Steps start in the work directory of the run, not next to the DAG file. So
`./scripts/extract.sh` fails, and authors turn to an absolute path that exists on
one machine. `dependencies` already solves this: it copies the file into the work
directory, on this server and on a worker.

Dagu offers that change when a DAG names a file of the synced folder by an
absolute path:

```diff
 steps:
   - id: extract
-    run: /home/deploy/dags/scripts/extract.sh
+    run: ./scripts/extract.sh
+    dependencies: scripts/extract.sh
```

- The author sees the change and saves it. Dagu never rewrites a DAG by itself.
- The change declares every file found, since a run with `dependencies` gets no
  others.
- A DAG with `working_dir` in its root gets only the warning. There,
  `dependencies` would change where its steps start.

The same advice appears earlier in three places: in the result of `dagu_change`, in
the error of a step whose script lies next to the DAG file, and in `dagu validate`.

## Keep secrets out

The server checks each file before the commit, whoever publishes.

- **Blocked by name,** when the file is new: `.env`, `.env.*` except
  `.env.example`, `.env.sample`, and `.env.template`, `.envrc`, `*.pem`, `*.key`,
  `*.p12`, `*.pfx`, `id_rsa` and similar, `.netrc`, `.npmrc`, `.git-credentials`,
  `*.tfvars`, `*.tfstate*`.
- **Blocked by content:** a private key, a token with a known provider prefix, a
  database URL with a password.
- **Hint only:** generic text such as `password: something`. False alarms teach
  people to click past the real ones.

Only text that Git does not hold yet counts, and references such as `${env.TOKEN}`
are fine.

**Publish anyway** takes one file and a reason. Both go into the commit message as the
trailer `Dagu-Allowed`, since the audit log needs a license and keeps 7 days by default.
The commit message is checked for secrets too. The secret is never shown, and never sent
to a provider to test it. `.gitignore` cannot turn the check off. If the check fails to
run, nothing is published.

## Pull changes

Git sync looks for new commits while the page is open. A pull shows what will go
live, then applies exactly that commit:

```text
Git has 3 changes that are not on this server

  scripts/load.sh   changed    etl.yaml is running and has not started it yet
  nightly.yaml      new        will run daily at 02:00
  legacy.yaml       deleted    will be removed here

                                        [Cancel]   [Pull 3 changes]
```

- **A running script never changes.** Dagu writes a new version to a temporary file and
  renames it, so a script that has started ends as it began. `upsert_file` does the same.
- **A step that starts later uses the new file.** A run keeps its own copy of its YAML,
  but reads scripts and the files of sub-DAGs when a step starts. So the preview names
  each changed file that a running DAG has yet to start. A DAG with `dependencies` keeps
  copies of those files, and is not affected.

- **Auto sync** keeps pulling on its schedule without asking. When it starts to fail, such
  as after a token expired, the notification routes of the namespace get one message, and
  another when it works again. Without it, a server that only follows Git would keep
  running old files and nobody would know.
- **A conflict** shows the last synced version, this server's, and Git's. Choose
  **Use Git's version** or **Keep this server's version**. Until then, this
  server's version keeps running, and no conflict markers reach the DAG directory.
- **A moved DAG can lose its access.** When an identity in its file has the scope `dag`,
  the provider refuses the DAG under the new path until someone sets up trust again. The
  preview says so, as [a rename does](../specs/116-workload-identity.md#when-a-subject-changes).
- **The replaced version is kept.** When **Use Git's version** or a discard replaces an
  edit that Git does not hold, Dagu keeps that edit for 30 days, and **Restore my
  version** brings it back. Over MCP, the result of `discard` names the copy, and
  `dagu_read` returns it.
- **If the synced folder is suddenly empty in Git,** the pull stops and changes
  nothing.

## Tell deleted files from unreadable ones

A file is deleted only when its folder can be read and the file is not in it. On
any other error the file **cannot be read**, and is never published, pulled over,
or deleted.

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

Then choose what the server is for. **People edit here** allows publishing. **This
server only follows Git** turns off editing of every file that Git sync copies, and turns
**Auto sync** on. The base config of `default` is not one of them, so it can still be
edited there, and the dialog says so.

## Publish from the CLI or REST

```sh
dagu sync publish etl.yaml -m "Add retries"   # adds the files it needs
dagu sync publish --changed -m "Tune DAGs"    # files already in Git
dagu sync publish etl.yaml --dry-run
dagu sync pull --dry-run
```

`--without-needed` leaves needed files out. `--allow-secret <path>` with `--reason`
publishes a blocked file. `--all` ends with an error that names `--changed`.

| REST call | Change |
| --- | --- |
| `POST /sync/publish` | New: the fields of `dagu_sync`, and `allowSecrets` of `{id, reason}` for a signed-in person |
| `POST /sync/pull` | Takes `mode` and `commit` |
| `POST /sync/publish-all` | `itemIds` becomes required |
| `GET /sync/status` | Lists only files that are not in sync, by page |
| Publish, delete, and move per item | Deprecated |

RFC 042 refused a publish with `remote_ahead` when the branch had moved, because a
pull changes live DAGs that the caller did not name. A publish still never pulls.
It adds its commit to the newest one, and the other changes wait under [Pull
changes](#pull-changes).

## Namespaces

Each namespace has its own DAG directory, Git sync, list, and roles, as [Spec
102](../specs/102-namespaces.md#git-sync) defines. The page shows one namespace. MCP and
REST calls take `namespace`, which is `default` when left out:

```json
{"action": "pull", "mode": "preview", "namespace": "intraday"}
```

- **Paths stay inside.** `etl.yaml` in a call for `intraday` is the file in the DAG
  directory of `intraday`. No path reaches another namespace, also not from `default`
  when `<namespaces_dir>` lies in its DAG directory.
- **One commit, one namespace.** A change in two namespaces takes two publishes.
- **The library is not synced.** When a DAG calls a library DAG, the publish says that the
  other server needs it too. It does not ask, since nothing can be added.
- **`base.yaml` is the base config.** It applies to every DAG of its namespace, so
  `target: file` and `upsert_file` need the rights for base configs, and a write is checked
  as one. `default` keeps its base config elsewhere, so the name is
  refused there.
- **`dagu sync` works on every namespace.** It takes the namespace from `--namespace`,
  `DAGU_NAMESPACE`, or the current directory, as other commands do. Today it refuses all
  but `default`. The CLI and a running server lock the sync state while they change it,
  and read it again when the other one has.

## States and errors

| State | API value | Meaning |
| --- | --- | --- |
| In sync | `synced` | Here equals Git |
| Changed here | `modified` | Changed here since the last sync |
| New here | `untracked` | Not in Git |
| Deleted here | `missing` | Deleted here, still in Git |
| Changed in Git | `incoming` (new) | Changed in Git since the last sync |
| Changed on both sides | `conflict` | Both changed, or one deleted and one changed |
| Cannot be read | `unreadable` (new) | Any error except "does not exist" |

| Error | Cause | What to do |
| --- | --- | --- |
| `needed_file_missing` | A DAG would lack a file in Git | Add it, or name it in `accept` |
| `secret_blocked` | A file holds a secret | Remove it. A person can allow it |
| `filter_unsupported` | A Git filter such as LFS handles the file | Publish it with `git` |
| `auth_failed` | The host refused the token or key, such as one that expired | An admin sets a new one |
| `stale_revision` | A file changed after the preview | Read it again |
| `conflict` | The same file changed in Git | Settle the conflict |
| `push_rejected` | The host refused, as for a protected branch | See the host's message |
| `files_gone` | Most synced files are gone | Check the disk, restore, or confirm |

After any error, the branch, the files here, and the selection are as before.

## Guarantees

1. A publish makes one commit with the listed files and versions, or changes
   nothing. Its trailers name the person and the client, from every caller.
2. A file that could not be read is never deleted on either side.
3. A pull never overwrites an edit that Git does not hold. When a person or an agent
   chooses to replace one, a copy stays for 30 days.
4. A publish never changes a live file. When the branch has moved, the commit goes
   on top of it, unless a listed file changed there.
5. A file that Dagu knows a DAG needs is never left out without a word.
6. A script that has started is never changed while it runs.

## Rollout

Each step ships for the page, MCP, REST, and the CLI together.

| Step | Result | When |
| --- | --- | --- |
| 1. Safe today | An unmounted disk no longer deletes files in Git, and a pull no longer changes a running script | Now, also on `release/v2.x` |
| 2. New names and answers | The breaking changes below | Before the first v3 tag |
| 3. One way to publish | Edits, deletions, and renames in one commit, from every caller, `dagu sync` for every namespace, copies of replaced edits, and `auth_failed` | v3.0.0 |
| 4. Every file | Every file listed, with the selection rules, `.gitignore`, the refusal of filtered files, the secret check, `upsert_file`, and `target: file`. These ship together | v3.0.0 |
| 5. First connection | Empty repositories, missing branches, existing files | v3.0.0 |
| 6. Files a DAG needs | Scripts selected with their DAG, the check, and the `dependencies` change | v3.0.0 if the trial goes well, otherwise later |
| 7. Preview before a pull | Incoming changes shown first, publishing on top of newer commits, a message when **Auto sync** fails | v3.0.0 or later |

Until step 7, a publish is refused when the branch has moved, as today. Steps 3 and 7
build on `PlanChanges`, `PublishChanges`, `DiscardItems`, and `PreviewPull`, which
only `dagu_sync` uses today.

**Trial for step 6.** The detection first ships as a command that prints counts
and no names, for a few users who agree to run it. If it finds 9 of 10 needed files
and asks wrongly at most once in 20 publishes, step 6 ships as described. If it asks
wrongly more often, the question becomes a warning.

**Breaking changes.** Item names carry the extension, `publish-all` needs `itemIds`,
and the status lists only files that are not in sync. Calls still accept `etl` when
one file fits. v2 cannot read the new state file, so the upgrade keeps a copy of the
old one. The YAML of DAGs, existing settings, coordinators, and workers do not
change.

## Performance

Today each visible tab asks every 30 seconds, and each answer checks every synced
file on disk about twice.

- **Reading the disk.** One scan serves all tabs of a namespace. It runs when the
  page opens or gets focus, at most every 30 seconds, and always on **Check now**.
  Polls return the last result and its time.
- **Cost of a scan.** One check per synced file and one listing per folder that Git
  has files in. At 1 ms per check on NFS, 5,000 files take about 5 seconds once,
  instead of 10 seconds per tab every 30 seconds. These are estimates.
- **Asking Git.** One request per minute for a namespace while its page is visible.
  With no page open, only **Auto sync** asks.
- **Checking a publish.** Reads the selected files, and the DAGs and scripts among
  them, cached by hash. A `dagu_change` reads only the changed DAG and its scripts.
- **Storage.** About 100 bytes per unpublished edit, and one copy of each replaced edit
  for 30 days. The state file is rewritten once on upgrade.
- **Runs and the scheduler** do no extra work.

The design is for up to 10,000 synced files. Above that, the page suggests a
narrower folder.

## Alternatives

- **Add scripts to the list of known kinds.** The next kind goes missing the same
  way. An extra row is visible, a missing one is not.
- **List scripts without selecting them.** The forgotten script is the failure that
  this RFC removes.
- **Require `dependencies`.** It holds only what the author remembered. As an
  offered change, it costs one click.
- **A variable for the folder of the DAG file.** It would work between servers but
  not on workers. Reconsider it if the trial finds many DAGs with a root
  `working_dir`.
- **An ignore file for Git sync.** Other Git tools would not read it.
- **Commit on every save.** Unfinished work would reach every server.
- **Sync in one direction only.** One person with one server needs both.

**Pull requests** are left to another RFC. An edit in Dagu is live before the merge,
so a file in review needs a state of its own.

## Risks

- **Detection asks wrongly,** and people learn to click past it. The trial decides
  between a question and a warning.
- **Detection misses a file.** The page names what it did not check.
- **The `.gitignore` library differs from Git** in a few patterns, such as `[!0-9]`
  ([go-git #2006](https://github.com/go-git/go-git/issues/2006)). Tests pin the
  result, and the secret check does not depend on it.

<details>
<summary><b>Evidence</b></summary>

**Dagu.** Tests on `main` reproduced the wrong deletion, for a folder that cannot be
read and for an empty mount point. They also reproduced the failed connections: an
empty repository, and a mistyped branch that passes the connection test. A pull during a
run made a shell script print lines of both versions and one error, and still end with
exit code 0. A pull put the pointer text of a Git LFS file in place of the data, and a
publish committed the data itself. No user has
asked for scripts in the list. #2277 asks where scripts belong.

**Script detection.** In one real DAG directory, all 8 references to scripts go
through `consts`. Reading only `run` finds none of them. Resolving `consts` and `env`
finds all 8. One directory shows the need, not the accuracy.

**Scripts call scripts.** In 926 GitHub Actions workflows from 26 public
repositories, 41% of the shell scripts being run name another file of the
repository. Of all words that look like a path, 32% match no file. Among scripts
being run it is 6%, so only those cause a warning.

| Lesson from other tools | Source |
| --- | --- |
| A list of known kinds loses files silently | [Semaphore UI #4282](https://github.com/semaphoreui/semaphore/issues/4282) |
| People object when every new file is added | [Jujutsu #323](https://github.com/jj-vcs/jj/issues/323) |
| People object when new files are left out silently | [Nix #7107](https://github.com/NixOS/nix/issues/7107) |
| Absence read as deletion destroys work | [Kestra #400](https://github.com/kestra-io/plugin-git/issues/400), [Windmill #8468](https://github.com/windmill-labs/windmill/issues/8468), [#10842](https://github.com/windmill-labs/windmill/issues/10842) |
| Falling back to another branch deletes files | [Kestra #343](https://github.com/kestra-io/plugin-git/issues/343) |
| Agents that stage everything take unrelated files | [Claude Code #45108](https://github.com/anthropics/claude-code/issues/45108) |
| Sync should halt when one side is emptied | [Mutagen](https://mutagen.io/documentation/synchronization/safety-mechanisms/) |
| Developers called half of the secret warnings false | [Rahman et al.](https://par.nsf.gov/servlets/purl/10426380), one company |
| A Git host may not block secrets by default | [GitHub](https://docs.github.com/en/code-security/concepts/secret-security/push-protection) |

</details>

<details>
<summary><b>Acceptance tests</b></summary>

- An agent adds a script and a DAG that runs it with one `upsert_file`, then publishes
  both by passing its `git.items` on unchanged.
- An `upsert_file` with an invalid DAG writes no file, also not the script.
- An `upsert_file` for `default` with a path into another namespace is refused. So is one
  on `base.yaml` without the right to change base configs.
- `dagu sync publish --namespace intraday` publishes to the repository of `intraday`, and
  the page of a running server shows the result.
- `upsert_dag` and `delete_dag` work as before, and the result repeats the old name.
- With Git sync off, an agent reads a script, changes it, and sends its `revision`. After
  another edit in between, the change is refused.
- An agent that leaves the script out can publish with the item in the error's
  `details`, without another read.
- A new DAG and its new script are published in one commit from the page, the API,
  the CLI, and MCP.
- Without the script, the publish asks and makes no commit. With the script named in
  `accept`, it publishes.
- A script named through `consts` is found, and so is a file that a script sources.
- With a folder made unreadable, **Delete all missing** deletes nothing.
- With an empty DAG directory, a publish stops with `files_gone`, and a pull restores
  the files.
- An empty repository gets its first commit from the page. A mistyped branch is named
  before anything is written.
- A new `.env` is not selected. A publish that lists it is refused, and an agent
  cannot allow it.
- A colleague's edit is listed with their name and not selected.
- After a commit to another file, a publish succeeds and no live file changes. After
  one to the same file, nothing is published.
- With `a.yaml` and `a.yml` in Git, the other files are pulled.
- A DAG with the offered `dependencies` change runs on a worker without a DAG
  directory.
- A second open tab causes no more file checks.
- A pull that changes a script while it runs does not change its output. The next step
  that starts it uses the new version.
- `python fit.py data/raw.csv` selects `fit.py` and names `data/raw.csv` with its size.
  `neededBy` lists only `fit.py`.
- A file with `filter=lfs` is not published, and a pull does not touch it here.
- After **Use Git's version**, **Restore my version** brings the edit back.
- A blocked file that a person allowed is named with its reason in the commit message,
  also without a license.
- An expired token gives `auth_failed`, and a failing **Auto sync** sends one message.

</details>
