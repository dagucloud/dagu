# RFC 048: Scripts and Other Files in Git Sync, the UI, and MCP

- **Status:** Proposed
- **Date:** 2026-12-29
- **Builds on:** [Spec 102](../specs/102-namespaces.md#git-sync),
  [Spec 115](../specs/115-mcp-sync-tool.md), [RFC 042](042-git-sync-over-mcp.md)
- **Affected areas:** `gitsync`, `service/frontend`, `service/mcp`, `api/v1`, `ui`, `specs`
  (021, 022, 102, 115), `conformance`, `docs`

Git sync already pulls every file of the repository, and publishes edits to it. This includes
scripts.

Two things are missing. When you write a new `scripts/load.sh` beside your DAGs, Git sync does
not list it. And you cannot edit a script in Dagu, neither in the browser nor over MCP. The Git
sync page only shows the text of a script that Git already has.

With this RFC, new files are listed too:

```text
[x] etl                    modified
[x] scripts/load.sh        new
[x] sql/daily.sql          new
```

You publish them as you publish a DAG today. The Git sync page becomes the
[Files page](#files-page), where you also edit them. [MCP](#over-mcp) edits the same files.

## What changes

| | Today | With this RFC |
| --- | --- | --- |
| A new DAG at the top of the DAG directory | Listed | Listed |
| A new script, SQL file, or other file | Not listed | Listed |
| A new file in a subfolder, also a DAG | Not listed | Listed |
| `.gitignore` | Has no effect | New files that it ignores are not listed |
| The Git sync page | Compares and publishes | Becomes the Files page, and also edits |
| Edit a script in the browser | Not possible | On the Files page |
| Edit a script over MCP | Not possible | `upsert_file` |

## Which files are listed

Every new file in the DAG directory and its subfolders, except:

- **Files that a `.gitignore` ignores.** As in Git, every `.gitignore` from the top of the
  repository down to the folder of the file counts, also when only a subfolder is synced. A rule
  has no effect on a file that is already committed. While Git sync is off, the `.gitignore`
  files in the DAG directory count.
- **Files that often hold a secret:** `.env` and `.env.*`, but not `.env.example`,
  `.env.sample`, and `.env.template`. Also `*.pem`, `*.key`, `*.p12`, `*.pfx`, `id_rsa`,
  `id_ed25519`, `.netrc`, and `.git-credentials`. To commit one on purpose, use Git.
- **`.git`, `.DS_Store`, and symbolic links.**
- **Files of others:** the folders of other namespaces, and data that Dagu keeps for itself.

A new file works like a new DAG: it is ticked, and `dagu sync publish --all` includes it. To keep a
file out of Git, such as an `out.csv` that a run wrote, add it to `.gitignore`. You can edit the
`.gitignore` files in the DAG directory like any other file, on the Files page and over MCP.

The names follow [Spec 115](../specs/115-mcp-sync-tool.md#items-and-revisions), as for files
that Git already has: `etl` for a DAG, and `scripts/load.sh` for any other file.

So the DAG `scripts/deploy.yaml` and the script `scripts/deploy` have the same name, and a
repository with both cannot be pulled. Dagu refuses to publish a file whose name is taken, and the
list says to rename it.

**Who can read the text.** Everyone with a role in the namespace sees the name of a new file. Its
text needs the right to edit DAGs until it is published, since it may hold a password.

## Files page

The Git sync page becomes the Files page. It compares and publishes as today, and you can also edit
there:

```text
Files                 main, 3 changes                  [Pull] [Settings]

[Changes 3] [All]                 scripts/load.sh  [Edit | Diff]  [Save]
[x] etl              modified     #!/bin/sh
[x] scripts/load.sh  new          ./extract.sh | ./clean.sh
[x] out.csv          new
             [Ignore]
[Commit message]  [Publish]
```

- **Changes** lists what differs from Git. Look at a file, fix it in place, and publish.
- **A deleted file** is in the list too, and its deletion can go into the same commit as the other
  changes. So a renamed file is one commit. A deletion is not ticked at first, since a missing disk
  looks the same. `dagu sync publish --all` leaves it out, as today.
- **All** shows every file of the DAG directory, folder by folder. While Git sync is on, it also
  shows what else it syncs, such as Wiki pages. Here you open a file without changes, such as a
  helper or `.gitignore`, and add a new one. Files that a `.gitignore` ignores are grey, and you can
  still open them. The other files that the [list](#which-files-are-listed) leaves out, such as
  `.env`, are not shown.
- **Ignore** adds a new file, or its folder, to the `.gitignore` at the top of the DAG directory.
- **While Git sync is off,** the page shows only **All**, without ticks and **Publish**. An admin can
  set up Git sync from here.
- **A DAG is edited on its own page,** which checks it and has the visual editor. The Files page
  shows what changed in it, and links there. The same holds for Wiki pages, skills, calendars, and
  A2A agents. A YAML file that Dagu does not load as a DAG, such as `scripts/config.yaml`, is edited
  here.
- **A file that starts with `#!` becomes executable** when it is saved, also when it existed before.
  So a script made here can run. Any other file keeps its mode. Windows has no such mode, so there,
  Dagu publishes a new file that starts with `#!` as executable.
- **When someone else saved first,** the save is refused and the page shows both versions, as in
  the editor for DAGs today. Deleting works the same way.
- **Everyone who sees the Git sync page today sees this page.** Changing a file needs the right to
  edit DAGs. On a server where Git sync does not publish, the files are read-only, like the DAGs.
- **Text files up to 1 MB open in the editor.** Others show only their size.

The menu shows **Files** in place of **Git sync**, and the old address `/git-sync` leads there. The
page is no replacement for an editor such as VS Code.

| REST call | What it does |
| --- | --- |
| `GET /files?path=scripts` | Lists one folder |
| `GET /files/content?path=scripts/load.sh` | Returns the text and its hash |
| `PUT /files/content?path=scripts/load.sh` | Saves the text, and returns the new hash |
| `DELETE /files/content?path=scripts/load.sh` | Deletes the file |

To save or delete a file that exists, a client sends the hash of the text that it read. Without the
hash, or when the file has changed since, Dagu refuses the call and changes nothing. A new file
needs no hash.

## Over MCP

An agent can do all of this over MCP. Most of it works today and now covers new files too:

| Task | Tool |
| --- | --- |
| List what is not in Git, also new files | `dagu_read` with `target: sync` |
| Compare the two versions of a file | `dagu_read` with `target: sync_item` |
| Publish, pull, or discard, with a preview | `dagu_sync` |
| Read, write, or delete any file | **New,** see below |

`upsert_dag` of `dagu_change` becomes `upsert_file`, which writes any file:

```json
{
  "type": "upsert_file",
  "mode": "apply",
  "path": "scripts/load.sh",
  "content": "#!/bin/sh\n..."
}
```

The result has `git.items`. The agent passes them to `dagu_sync` to publish, as today.

To change or delete a file that exists, the agent also passes the `hash` that `dagu_read` returned.
The rule is the same as for REST, so an agent cannot overwrite an edit that it has not seen. The
error tells it to read the file again. The result of a write has the new `hash` for the next one.

| New | Old, still works |
| --- | --- |
| `upsert_file` with `path`, `content`, and `hash` | `upsert_dag` with `name` and `spec` |
| `delete_file` with `path` and `hash` | `delete_dag` with `name` |
| `dagu_read` with `target: file` and `path` | `target: dag_spec`, for a DAG |

- **All three need the right to edit DAGs,** and work also while Git sync is off.
- **A YAML file is checked as a DAG** when Dagu would load it as one.
- **A file that starts with `#!` becomes executable,** as on the Files page.
- **A file that a `.gitignore` ignores** can be written, but it is not in `git.items`.
- **Refused:** a path outside the DAG directory, and the files with secrets listed above. Wiki
  pages, skills, calendars, and A2A agents keep their own tools.

## Decisions

- **Who may write scripts?** Whoever may edit DAGs. They can already run any command.
- **Should publishing a DAG add its scripts by itself?** No. Which files change together is up to
  the person who publishes them, as in Git.
- **Why one page for editing and Git sync?** Two pages would list the same files twice.
- **Why are scripts not in the list of workflows?** That list shows what runs, and when.

## What does not change

- **Runs.** Where steps start, `working_dir`, and `dependencies` work as today. How a step finds a
  script beside its DAG is the topic of [RFC 050](050-scripts-beside-a-dag.md).
- **Pulls and conflicts.** A file that was changed here and in Git stays as it is and is marked
  as a conflict. The other files are pulled.
- **Item names, existing REST calls, and DAG discovery.**

Git LFS stays unsupported.

## Compatibility

After the upgrade, Git sync lists every file in the DAG directory that is not in Git, also old ones.
The next `dagu sync publish --all` publishes them all, also when a cron job runs it. So add what
does not belong in Git to `.gitignore` first, such as a `credentials.json`. The release notes say so.

## Performance

- **When.** Dagu looks for new files when it answers a request for the status. The page asks
  every 30 seconds while it is visible. One scan serves all tabs of a namespace for that time.
- **Cost.** One listing for each folder that is not ignored, and one check for each new file. A
  file is read once, and again only when its size or time changes. At 1 ms for each on NFS, 200
  folders and 100 new files take about 0.3 seconds.
- **Limits.** The scan stops at 1,000 new files or 2,000 folders, and the page says to add folders
  to `.gitignore`. A new file over 10 MB is not read until someone opens or publishes it.
- **All files.** The page reads a folder when you open it, and does not poll it.
- **Storage.** About 200 bytes in the state file for each new file. No migration.

## Acceptance tests

- A new `scripts/load.sh` is listed, and `dagu sync publish --all` publishes it. It stays
  executable on another server after a pull.
- A new `data/x.csv` is not listed when `data/` is in `.gitignore`, and Dagu does not open
  `data/`. The same holds when only the subfolder `dags/` is synced, and the rule is in the
  `.gitignore` at the top of the repository.
- With `scripts/deploy.yaml` in Git, publishing a new `scripts/deploy` is refused, and the next pull
  works.
- A new `.env` is not listed, and `upsert_file` refuses it.
- A viewer sees the name of a new file, and not its text.
- A script that made a run fail is fixed on the Files page, and a retry of the run succeeds.
- When two people save the same file, the second save is refused and shows both versions.
- The Files page does not show `.env`, and a viewer cannot save a file there.
- **Ignore** on a new `out.csv` removes it from **Changes**, where `.gitignore` is now listed. Under
  **All**, `out.csv` is grey and can be opened.
- A script is added as an empty file, and `#!/bin/sh` is written into it later. It is executable.
- A file is renamed on the disk. One commit adds the new file and deletes the old one. While the
  deletion is not ticked, Git keeps the old file.
- `scripts/config.yaml` can be edited on the Files page.
- While Git sync is off, a script can be added, edited, and deleted on the Files page.
- `/git-sync` opens the Files page.
- An agent writes `scripts/load.sh` with `upsert_file` and publishes it with the `git.items` of
  the result.
- An agent reads a script, a person saves it, and the `upsert_file` of the agent is refused. The
  same call without a hash is refused too.
- `upsert_dag` and `delete_dag` work as before.
