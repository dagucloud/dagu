# RFC 048: Git Sync for Every File

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 003](003-projects.md) (git sync per namespace),
  [Spec 102](../specs/102-namespaces.md#git-sync) (settings and pulls), and
  [Spec 035](../specs/035-file-dependencies.md) (`dependencies`)
- **Amends:** [RFC 042](042-git-sync-over-mcp.md) (item names, a publish after
  the branch moved, and the REST API and the page, which it left as they were)
- **Issues:** #2277, #3249
- **Affected areas:** `gitsync`, `service/frontend` (API and git sync wiring),
  `service/mcp`, `cmd`, `spec` (which files a DAG names), `api/v1`, `ui`,
  `specs` (035, 102, 115), `conformance`, and `docs`

## Summary

Git sync shows every difference between this server and the branch, ticks only
what a person clearly means, and checks a commit before it pushes it.

Six rules carry the design:

1. **Every file is listed.** A script or a DAG in a subfolder is offered like
   any other file. What is left out is counted, with the reason.
2. **A DAG brings its files.** Ticking a DAG ticks the scripts it runs. Other
   new files, and other people's edits, are listed but not ticked.
3. **The commit is checked, not the disk.** When a DAG would lack a file in Git,
   the publish stops once and offers to add it.
4. **Secrets stop at the server.** The check runs before the commit, whoever
   asks.
5. **Missing is not deleted.** A file counts as deleted only when its folder can
   be read and does not hold it.
6. **One way to publish.** The page, the REST API, the CLI, and `dagu_sync` send
   the same list of files through the same checks.

## Problem

A person builds `etl.yaml`, which runs `scripts/extract.sh`, and publishes it.
The page offered only `etl.yaml`. Every other server that pulls the branch gets
a DAG that fails, and nothing said so.

| What a person does | What happens today |
| --- | --- |
| Adds a script, or a DAG in a subfolder | It is never offered. A scan finds new DAGs only at the top of the DAG directory, and new supporting files nowhere. The REST API, the CLI, and `dagu_sync` cannot publish it either. Once the file is in Git, edits to it sync |
| Runs a script that lies next to the DAG | The step starts in the work directory of the run, so a relative path fails. An absolute path works at once, and only on this machine |
| Opens the Git sync page | Every modified and untracked item is ticked, also a colleague's unfinished edit |
| Connects an empty repository | The pull fails with `remote repository is empty`, and a publish answers that a pull has to finish first. There is no way on |
| Mistypes the branch | The connection test succeeds. The pull then fails with `couldn't find remote ref` |
| Selects **Delete all missing** while the disk of the DAG directory is not mounted, or a folder cannot be read | Dagu deletes files from the branch that nobody deleted |
| Has `a.yaml` and `a.yml` in the repository | The whole pull fails |
| Publishes after someone else has pushed | The push is refused, also when the other commit changed other files |

The first row has no written reason. A test pins it, and the pull request that
added supporting files (#2662) does not explain it. Without ignore rules, a list
of every file would show logs, temporary files, and `.env`. So the list, the
ignore rules, and the secret check have to come together.

## Goals

1. A DAG that is published runs on another server, or the person knew that it
   would not.
2. Nobody publishes a file, a secret, or a deletion without meaning to.
3. A first connection works for an empty repository, a full one, and a DAG
   directory that already has files.
4. An agent and a person follow the same rules.

## Non-goals

- **Publishing through pull requests.** An edit in Dagu is live before any merge,
  so a file in review needs a state of its own. That is a separate RFC. Until
  then, a branch that refuses the push says so in the error.
- **A commit on every save.** Publishing stays a decision.
- **Merging both sides of a file.** A conflict is settled per file, as today.
- **Recursive discovery of DAGs by default.** `dag_discovery.recursive` stays
  off.
- **Changes to who may pull and push** (Spec 102).

## Guarantees

- **G1.** A publish commits the listed files at the listed revisions in one
  commit, or changes nothing. RFC 042 gives this to `dagu_sync`. It now holds for
  every caller.
- **G2.** Git sync never deletes a file on either side because it could not read
  it.
- **G3.** A file that the secret check blocks reaches the clone only after a
  person allowed that file.
- **G4.** Whatever git sync leaves out of a list or a commit, it names or counts.
- **G5.** A pull never overwrites an edit that Git does not hold, and never
  writes conflict markers or a second copy of a file.

## Design

### The page

```text
Git sync   acme/workflows, main   checked 20 seconds ago   [Check now] [Settings]
Git has no newer changes.

Changed here
  [x] etl.yaml               edited by you, 10:12
  [ ] billing.yaml           edited by mika, yesterday
New here
  [x] scripts/extract.sh     etl.yaml runs it
  [ ] scripts/old/           folder, 14 files
  [ ] tools/reports/         another Git repository
Not listed (31)    Ignored (3)

Message  [ Update etl.yaml and scripts/extract.sh      ]
                                              [Publish 2 files to main]
```

The page of a DAG gets **Publish**, which opens this list with only that DAG and
its files ticked. After a publish, the page says how many changes stayed behind.

### Which files are listed

Every regular file below the synced folder, by its path. Wiki pages, skills,
calendars, and A2A files keep their place in the repository when their folder
lies elsewhere.

- **A new folder is one row.** It opens on a click. Git's own `status` does the
  same.
- **A nested Git repository is one row** and is not entered. **Include its
  files** publishes them as plain files, without `.git`. From then on Git holds
  files of that folder, so git sync enters it.
- **A YAML file is a workflow when Dagu loads it from that place.** Any other
  YAML file is a file. Today each one becomes a DAG in a pull, such as
  `.github/workflows/test.yml`.

| Not a row | Where it shows |
| --- | --- |
| `.git`, `.dagu`, `dagu_script-*`, state, logs, and keys of Dagu | **Not listed**, with the reason |
| `.DS_Store`, `Thumbs.db`, editor swap files | **Not listed** |
| Files that `.gitignore` matches | **Ignored**, with the rule |
| Folders that another namespace syncs, and `<namespaces_dir>` | Named, with a link to that namespace |
| Symbolic links, sockets, devices | **Cannot be synced**, with the reason |

New entries stop at 10,000, and the page says so.

Dagu wrote `dagu_script-*` files into working directories before v2.8.0 (#2303),
so older DAG directories can hold hundreds of them.

### Ignore rules

Git sync follows `.gitignore`, also in subfolders, and has no ignore file of its
own. **Ignore** on a row shows the line it will add to the `.gitignore` at the
top of the synced folder. **Ignored** lists each file with its rule and **Stop
ignoring**.

A rule does not affect a file that Git already holds, as in Git. The names that
are never listed and the secret check do not depend on `.gitignore`, so neither
`!.env` nor a fault in the matcher turns them off.

### What is ticked

| File | Ticked |
| --- | --- |
| Edited or added by you in Dagu | Yes |
| Edited or added by another person or an agent | No. The row names them |
| Edited on disk | Yes when sign-in is off, or when only one account may publish. Otherwise no |
| A new or edited file that a ticked DAG needs | Yes, with the reason, unless the edit is another person's |
| Any other new file or folder | No |
| A deletion or rename that you made in Dagu | Yes |
| Any other deletion | No |
| A new file above 1 MiB, or one that the secret check blocks | No |

Unticking a DAG unticks the files that only it brought. After the first click of
the person, nothing else is ticked for them.

To know who edited a file, a save through the page, the API, or MCP records the
person, the client, the time, and the content hash. The record counts only while
the file still has that hash, so an edit on disk never carries a wrong name.

### Files that a DAG needs

The check answers one question: would each ticked DAG find its files on a server
that has only the branch?

| Class | Source | At publish |
| --- | --- | --- |
| **Declared** | `dependencies`, `prompt_files`, a relative `params.schema`, a literal `dag.run` target, skills | Ticked. Stops when it exists here and would not be in Git |
| **Found** | A path in `run` that exists here, written out or through `consts`, `env`, or a literal `with` value. The same inside each shell script that was found | Same |
| **Not found** | A literal script being run, such as `./x.sh` or `python x.py`, that exists nowhere | A warning, since the run may create it |
| **Unclear** | A path with a variable that Dagu cannot resolve | One hint for all of them |

- **It reads the commit.** The files it looks for are those of the branch's newest
  known commit, plus the ticked files, minus the ticked deletions. On disk the
  file always exists, which is why nobody notices today.
- **It stops once,** for all missing files together:

  ```text
  etl.yaml runs scripts/extract.sh, which is not in Git.
  On another server, this step would fail.
                       [Publish without it]   [Add 1 file and publish]
  ```

- **It follows shell scripts** through `source x`, `. x`, `bash x`, `./x`, and a
  variable set from `dirname "$0"`. It stops after 5 levels, 200 files, or 1 MiB
  of one script, and says so.
- **It leaves out** paths in the work directory of the run, steps in containers,
  steps with `nodes`, and paths outside the synced folder. The page names the
  steps that it did not check.
- **A deletion or a rename** also searches the DAGs that stay in Git for the old
  path.
- **An ignored file** only warns. Somebody has already decided it.

The parser of shell commands, `mvdan.cc/sh`, is already a dependency of Dagu.
`gitsync` does not import `spec`. The caller passes the finder in, as it passes
the locks of DAG files.

### From an absolute path to `dependencies`

`dependencies` is already the portable way to use a script. Its source is the
folder of the DAG file, the copies land in the folder where steps start, and it
works the same on a worker. Few authors find it, because an absolute path works
first.

So the check offers the declaration when a DAG names a file of the synced folder
by an absolute or a home path:

```text
etl.yaml uses a path that exists only on this machine:
  /home/ops/dagu/dags/scripts/extract.sh
Every server can find the file through `dependencies`.   [Change it...]

  - id: extract
-   run: /home/ops/dagu/dags/scripts/extract.sh
+   run: ./scripts/extract.sh
+   dependencies: scripts/extract.sh
```

- The change is always shown before it is saved. Nothing is rewritten in
  silence.
- It is offered only for a DAG without `working_dir` in its root. With one,
  `dependencies` would move the folder where steps start. That DAG gets the
  warning alone.
- Every other found file of the DAG is declared in the same change, since with
  `dependencies` a file that no step declares is missing.
- A run then uses one copy from start to end, so a pull in the middle of the run
  does not change its scripts.

Two messages help before git sync does:

- **A step that fails to find its script,** while the file lies next to the DAG,
  says so and names `dependencies`.
- **`dagu validate`** warns about an absolute path into the DAG directory or a
  home directory, and about a declared file that does not exist. Today it does
  not look for declared files.

### Secrets

The check runs on the server, on each file of the commit, before the commit.

| Level | Trigger | Effect |
| --- | --- | --- |
| **Never** | `.git`, and the keys, tokens, and state of Dagu | Not offered |
| **Blocked** | A new file named `.env`, `.env.*` except `.example`, `.sample`, and `.template`, `.envrc`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `id_rsa` and its relatives, `.netrc`, `.npmrc`, `.git-credentials`, `*.tfstate*`, or `*.tfvars`. In any file: a private key, a token with the known prefix of a provider, a database URL with a password | Not ticked. A person can allow it for one file |
| **Hint** | Generic text such as `password: something` | One line. Never blocks |

- Only what the branch does not hold yet counts. References such as `${env.X}`
  and placeholders are skipped.
- **Publish anyway** asks for a reason, and the audit log records it. The value is
  never shown. The CLI takes `--allow-secret <path> --reason <text>`.
- An agent cannot allow a blocked file. `dagu_sync` answers `secret_blocked`
  with the file, the line, and the kind of the finding.
- When the check itself fails, nothing is published.

The rules are a small set in Dagu, behind an interface, so that a library can
replace them. A finding is never sent to a provider to test whether it works.

### States

**Base** is the version last synced. These are the states of a file:

| State | When | API value |
| --- | --- | --- |
| In sync | Here equals Git | `synced` |
| Changed here | Here differs from the base, Git does not | `modified` |
| New here | No base, and Git has no such file | `untracked` |
| Deleted here | The file is gone, and its folder can be read | `missing` |
| Changed in Git | Git differs from the base, here does not | `incoming`, new |
| Changed on both sides | Both differ from the base and from each other. A deletion is a difference | `conflict` |
| Cannot be read | Any error except "does not exist" | `unreadable`, new |

A file that cannot be read is never published, pulled over, or counted as a
change.

**Many files gone.** When the synced folder is empty, or more than half of the
synced files and at least 10 are gone, publishing and pulling stop until a person
confirms:

```text
312 of 320 synced files are gone. Is the disk mounted?
                                    [Check again]   [I deleted them]
```

### Names of files

A file is named by its path in the synced folder, with its extension: `etl.yaml`,
`scripts/extract.sh`, `wiki/runbook.md`.

Today a DAG is `etl` and a Wiki page is `wiki/runbook`, so a file `x` and a DAG
`x.yaml` have one name, which fails the pull. And a name that git sync does not
know, such as `scripts/run.sh`, is taken for a DAG. With every file in the list,
both would be common.

A call may still say `etl` when one file fits. Answers always hold the path.

### First connection

Dagu reads the branch and compares it with the DAG directory before it writes
anything.

| Repository | What the person sees |
| --- | --- |
| Empty | The files here, with DAGs, Wiki pages, skills, and the files they need ticked. **Publish** makes the first commit and the branch |
| Without the branch | `There is no branch "mian"`, with **Use main** and **Create branch mian from main**. Dagu never uses another branch by itself |
| With files | How many files are equal, only here, only in Git, and different. Equal files are taken as synced. **Connect and add 12 files** adds the ones only in Git. The different ones become conflicts, and nothing here is overwritten |
| With other code | When DAGs lie in one folder of a larger repository, that folder is proposed as the path, before the other files arrive |

The comparison names what becomes live, such as
`nightly.yaml will run daily at 02:00`. The connection test looks for the branch
and says whether the credentials may write, as far as the host tells.

The dialog asks for the role of the server. **People edit here** allows
publishing. **This server only follows Git** is the read-only mode of today with
**Auto sync** on.

### Publishing

A publish is the change set of RFC 042: named files with revisions, one commit,
or nothing. New is what happens when the branch has moved:

- **No listed file changed there.** The commit goes on top of the newest one. The
  live files do not change. The other commits show as changes from Git.
- **A listed file changed there.** It becomes a conflict, and nothing is
  published.

RFC 042 refused both with `remote_ahead`, because a pull changes live DAGs that
the caller did not name. That reason stays: a publish still never pulls.

Every commit carries the trailers `Dagu-Actor` and `Dagu-Via`, also from the page
and the CLI. This settles the first open question of RFC 042.

### Changes from Git

Git sync checks for new commits by itself, and a person applies them:

```text
Git has 3 changes that are not on this server (mika, 12 minutes ago)
  etl.yaml          changed    running now; this run keeps its definition
  nightly.yaml      new        will run daily at 02:00
  legacy.yaml       deleted    will be removed from this server
                                            [Cancel]   [Pull 3 changes]
```

- The pull applies the commit that was shown. A newer commit shows as a new
  change.
- **Auto sync** pulls on its schedule, as today, without asking.
- A file that cannot be applied, such as `a.yml` beside `a.yaml`, blocks only
  itself. The others are applied, and the answer names it.
- A conflict shows the base, this server's version, and the one in Git, with
  **Use Git's version** and **Keep this server's version**. Until then, this
  server's version keeps running.

### REST, CLI, and MCP

**REST.** One publish call replaces the paths per item:

| Call | Change |
| --- | --- |
| `GET /sync/status` | Lists files that are not in sync, by page. `include=synced` adds the others |
| `POST /sync/publish` | New. `items` of `{path, revision, resolves}`, `message`, `accept`, `dryRun`. Writes, deletes, and renames in one commit |
| `POST /sync/publish-all` | `itemIds` becomes required |
| `POST /sync/pull` | Takes `commit` and `dryRun` |
| Publish, delete, and move per item | Deprecated in v3 |

`accept` lists the findings that the caller has read, each with its code and
path: `needed_file_missing`, or `secret_blocked` with a reason.

**CLI.** For the default namespace, as today:

```text
dagu sync status [--check]
dagu sync publish <path>... -m "..." [--dry-run] [--without-needed]
dagu sync publish --changed -m "..."
dagu sync pull [--dry-run]
dagu sync ignore <path>
```

`publish` adds the files that a DAG needs and prints them. `--changed` publishes
the edits to files that Git already holds. `--all` ends with an error that names
`--changed`. The CLI and a running server each keep the sync state in memory, so
both take a lock file and read the state again when it changed.

**MCP.** `target=sync` lists new files of every kind. A `dagu_sync` preview
returns the needed files and the blocked ones, so an agent can repair its own
call. An agent can leave out a needed file by listing it in `accept`, and the
commit message then names it. It cannot allow a secret or publish without naming
files.

## Failure behavior

| Event | Result |
| --- | --- |
| The remote is unreachable | The list stays, with the time of the last check. Never "in sync" without a time |
| The credentials may not write | Named, with the text of the host. Pulling still works |
| The host refuses the push, such as for a protected branch | `push_rejected` with its reason. Ticks and message stay |
| A file changed after the preview | `stale_revision`. The page shows the new difference |
| A listed file changed in Git | `conflict` |
| A needed file would be missing | `needed_file_missing`, unless `accept` lists it |
| A secret | `secret_blocked`, unless a person allowed it |
| A folder cannot be read | Its files are `unreadable`. The others work |
| Most files are gone | `files_gone` until a person confirms |
| The branch has no files in the synced folder, and had some | The pull stops and changes nothing |

## Performance

Today each visible tab asks for the status every 30 seconds. Each answer checks
the files on disk, each about twice, and returns every item.

- **A poll reads no files.** It returns the result of the last scan with its
  time. A scan runs when the page opens, on **Check now**, and before a publish,
  at most once per 30 seconds for a namespace, whatever the number of tabs. A
  save through Dagu updates its own entry.
- **Cost of a scan.** One listing for each folder that Git holds files of, and
  one file check for each synced file. With 5,000 synced files and 1 ms per file
  check on NFS, that is about 5 seconds, once, in place of 10 seconds per tab
  every 30 seconds. These are estimates.
- **New files** cost one listing of their folder. A new folder is not entered
  until its row opens. Runs add nothing.
- **Files that DAGs need.** Reads the ticked DAGs and their scripts, cached by
  content hash. No DAG directory is read on a run or a scheduler tick.
- **Secrets.** Reads the files of the commit only.
- **Checking Git.** One listing of the branch per minute for a namespace while a
  visible page is open on it, for all tabs together. Without an open page, only
  **Auto sync** asks, as today.
- **Bytes.** A status answer holds the files that are not in sync. The state
  gains about 100 bytes for each file with an unpublished edit.
- **Upgrade.** The state file is rewritten once with the new names. No index
  changes.

The design is for 10,000 files. Above that the page advises a narrower folder,
since the state file is rewritten as a whole.

## Compatibility

- **Breaking, before the first v3 release:** names of items hold the extension,
  `publish-all` needs `itemIds`, and `GET /sync/status` lists only files that are
  not in sync. A client that reads names from one answer and sends them back
  keeps working.
- **State.** The new format is not readable by v2. The upgrade keeps a copy of
  the old state file beside it.
- **YAML.** No new field. `dependencies` keeps its meaning.
- **Existing git syncs** keep their settings. A server with **Auto sync** keeps
  pulling by itself.
- Coordinators and workers are not involved.

## Delivery

Each step ships alone.

| Step | What a person gets | When |
| --- | --- | --- |
| 1. **Missing is not deleted** | An unreadable folder or an unmounted disk no longer deletes files in Git. `DeleteAllMissing` looks at the disk again and stops when most files are gone | Now, also on `release/v2.x` |
| 2. **Names and answers** | The three breaking changes | Before the first v3 tag |
| 3. **One way to publish** | Edits, deletions, and renames in one commit from the page, the API, and the CLI. The commit names the person | v3.0.0 |
| 4. **Every file** | New scripts and DAGs in subfolders, with ignore rules and the secret check. These three never ship apart | v3.0.0 |
| 5. **First connection** | Empty repositories, missing branches, and folders that already have files | v3.0.0 |
| 6. **Files that a DAG needs** | Scripts ticked with their DAG, the stop, the change to `dependencies`, and ticks by author | v3.0.0 if the trial below holds, else after |
| 7. **Check, then pull** | Changes from Git shown before they go live. A publish on top of newer commits | v3.0.0 or after |

`PlanChanges`, `PublishChanges`, `DiscardItems`, and `PreviewPull` already do
most of steps 3 and 7 for `dagu_sync`.

**Trial for step 6.** The finder comes first, as a command that prints counts and
no names. It is run on the DAG directories of a few users who agree to it. When
it finds 9 of 10 needed files and stops wrongly at most once in 20 publishes, the
step ships as written. When it stops wrongly more often, the stop becomes a
warning.

## Security

- A push reaches every server that follows the branch. The secret check and the
  named list run on the server for every caller, so no client can skip them.
- **Include its files** of a nested repository runs the same checks.
- The finder reads files in the synced folder only, and follows no symbolic link.
- `.gitignore` comes from the repository and may be hostile. It can hide a file
  from the list, which **Ignored** counts, but cannot turn off a check.
- In read-only mode, the page, the API, the CLI, and MCP all refuse edits.

## Verification and acceptance criteria

- A new `scripts/extract.sh` and a DAG that runs it are published in one commit
  from the page, the API, the CLI, and MCP.
- With the script unticked, the publish stops, names the DAG and the script, and
  makes no commit. The same call with `accept` publishes.
- A script named through `consts` is found, and so is one that a script sources.
- With the permission to read a folder removed, its files are `unreadable`, and
  **Delete all missing** deletes nothing.
- With the DAG directory empty, publishing and pulling stop, and the branch is
  unchanged.
- An empty repository gets its first commit from the page. A mistyped branch is
  named before anything is written.
- A new `.env` is not ticked. A publish that lists it is refused, for an agent
  also with a reason.
- A colleague's edit is listed, named, and not ticked.
- With a remote commit on another file, a publish succeeds and no live file
  changes. With one on the same file, nothing is published.
- With `a.yaml` and `a.yml` in the repository, the other files are pulled.
- The offered change to `dependencies` gives a DAG that runs on a worker that has
  no DAG directory.
- A second open tab causes no further file checks.

## Evidence

**In Dagu.** The deletion of files that cannot be read, or whose disk is not
mounted, and the failed first connections were reproduced with tests on the
`main` branch.

**In a real DAG directory,** a rough finder looked for the scripts that its DAGs
use. All 8 references go through `consts`. Reading only the text of `run` found
none of them, and resolving `consts` and `env` found all. This is one author with
one habit, so it shows that the step is needed, not how well the finder works
elsewhere.

**In 26 public repositories,** the 926 workflow files of GitHub Actions show how
scripts name files:

- 41% of the shell scripts that they run name another file of the repository, so
  the check has to follow scripts.
- 32% of all literal words that look like a path match no file. Among scripts
  being run it is 6%. So only those give a warning.

**In other tools:**

| Lesson | Source |
| --- | --- |
| A list of known kinds loses files in silence | [Semaphore UI #4282](https://github.com/semaphoreui/semaphore/issues/4282): the picker showed only YAML files |
| Adding every new file by default surprises people | [Jujutsu #323](https://github.com/jj-vcs/jj/issues/323), 158 comments |
| Hiding new files surprises them too | [Nix #7107](https://github.com/NixOS/nix/issues/7107), 99 reactions |
| Absence read as deletion destroys work | [Kestra #400](https://github.com/kestra-io/plugin-git/issues/400), [Windmill #8468](https://github.com/windmill-labs/windmill/issues/8468) and [#10842](https://github.com/windmill-labs/windmill/issues/10842) |
| Falling back to another branch deletes files | [Kestra #343](https://github.com/kestra-io/plugin-git/issues/343) |
| An agent that stages everything takes unrelated files | [Claude Code #45108](https://github.com/anthropics/claude-code/issues/45108) |
| A sync that finds one side emptied should halt | [Mutagen](https://mutagen.io/documentation/synchronization/safety-mechanisms/) |
| Items should come with what they depend on | [n8n](https://docs.n8n.io/administer/environments/promote-changes) includes credentials, variables, and tables when a workflow is promoted |
| Developers saw half of the secret warnings as false | [Rahman et al.](https://par.nsf.gov/servlets/purl/10426380), at one company. So generic findings only hint |
| The host may not stop a secret | GitHub's block for a repository is [off by default](https://docs.github.com/en/code-security/concepts/secret-security/push-protection) |

No user of Dagu has asked for new scripts in the list. #2277 asks where scripts
belong, and #3249 describes DAG directories that hold other files.

## Alternatives considered

- **Keep the list of known kinds, and add scripts to it.** The next kind is then
  missing in the same way. A row too many is visible, a missing row is not.
- **Tick everything, as today.** Takes other people's edits, and with every file
  listed, temporary files too.
- **Tick no script, and only list it.** Safe, but the DAG and its script are one
  change to the author, and the forgotten script is the failure of this RFC.
- **Require `dependencies`.** Exact, but it holds only what the author
  remembered. As an offered change, it costs one click.
- **A variable for the folder of the DAG file,** such as
  `${context.paths.dag_dir}`. It would make paths portable between servers, but
  not to a worker, which has no DAG directory. See the open questions.
- **Watch a run to see which files it opens.** Misses branches that did not run,
  needs special rights on macOS, and sees nothing in containers or over SSH.
- **An ignore file of Dagu.** A second file with the same purpose, which other
  Git tools do not read.
- **`.git` in the DAG directory.** RFC 003 rules it out, and a checkout would
  write into files that the scheduler reads.
- **One direction only.** Clear for a team with a staging and a production
  server, and the role of a server gives them that. One person on one server
  needs both directions, and the record of the last synced version makes both
  safe.
- **Patterns in the settings that select files.** A pattern that matches nothing
  is silent, which is the failure of today.

## Risks

- **The finder stops wrongly.** People then learn to click past it. The trial
  decides whether it stops or warns.
- **The finder misses a file.** The publish then looks checked. The page names
  what was not checked, and never says that a DAG is complete.
- **`.gitignore` is read by a library.** The version that Dagu uses differs from
  Git in a few cases, such as `[!0-9]`
  ([go-git #2006](https://github.com/go-git/go-git/issues/2006)). A table of
  cases in the tests pins what Dagu does.
- **The clone can be ahead of the live files** after step 7. Each file keeps its
  own base, so a mistake there would show as a false change.

## Open questions

1. **Names with extensions.** They break REST and MCP clients of today. Proposed:
   yes, before the first v3 tag, since later it costs more.
2. **Other people's edits unticked.** This reverses the default of the page.
   Proposed: yes, on servers with more than one account that may publish.
3. **May a person publish a blocked file?** Proposed: yes, with a reason. Without
   it, people commit the file with another tool, and Dagu learns nothing.
4. **Which steps hold v3.0.0?** Proposed: 2 to 5. Steps 6 and 7 add to them
   without a breaking change.
5. **A variable for the folder of the DAG file.** A DAG with `working_dir` in its
   root cannot reach the files next to it through `dependencies`. Proposed: wait
   until the trial shows how common that is.
