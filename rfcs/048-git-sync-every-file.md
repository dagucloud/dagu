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
[ ] scripts/load.sh        new
[ ] sql/daily.sql          new
```

Tick a file and publish it, as you do with a DAG today. A small [Files page](#files-page) and
[MCP](#over-mcp) edit the same files.

## What changes

| | Today | With this RFC |
| --- | --- | --- |
| A new DAG at the top of the DAG directory | Listed | Listed |
| A new script, SQL file, or other file | Not listed | Listed |
| A new file in a subfolder, also a DAG | Not listed | Listed |
| `.gitignore` | Has no effect | New files that it ignores are not listed |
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

A new file is not ticked at first, so an `out.csv` that a run wrote does not go to Git by
accident. For the same reason, `dagu sync publish --all` leaves out the files that this RFC adds
to the list, and so does the REST call `publish-all` without `itemIds`. Name a file to publish it:

```sh
dagu sync publish scripts/load.sh -m "Add load.sh"
```

The names follow [Spec 115](../specs/115-mcp-sync-tool.md#items-and-revisions), as for files
that Git already has: `etl` for a DAG, and `scripts/load.sh` for any other file.

So the DAG `scripts/deploy.yaml` and the script `scripts/deploy` have the same name, and a
repository with both cannot be pulled. Dagu refuses to publish a file whose name is taken, and the
list says to rename it.

**Who can read the text.** Everyone with a role in the namespace sees the name of a new file. Its
text needs the right to edit DAGs until it is published, since it may hold a password.

## Files page

The page shows the DAG directory of the namespace, and works also while Git sync is off:

```text
Files                                   scripts/load.sh          [Save]
  etl.yaml                              #!/bin/sh
  scripts/                              ./extract.sh | ./clean.sh
    load.sh
    notify.sh
  [Add file]
```

After a script made a run fail, open it here, fix it, and retry the run.

- **What it does:** list, open, save, add, and delete. It is no replacement for an editor such
  as VS Code.
- **What it shows:** the files of the DAG directory, without those that the
  [list](#which-files-are-listed) leaves out. A DAG opens on its own page. Wiki pages, skills,
  calendars, and A2A agents keep their pages.
- **When someone else saved first,** the save is refused and the page shows both versions, as in
  the editor for DAGs today. Deleting works the same way.
- **It needs the right to edit DAGs.** On a server where Git sync does not publish, the files are
  read-only, like the DAGs.
- **Text files up to 1 MB open in the editor.** Others show only their size.

| REST call | What it does |
| --- | --- |
| `GET /files?path=scripts` | Lists one folder |
| `GET /files/content?path=scripts/load.sh` | Returns the text and its hash |
| `PUT /files/content?path=scripts/load.sh` | Saves the text |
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
error tells it to read the file again.

| New | Old, still works |
| --- | --- |
| `upsert_file` with `path`, `content`, and `hash` | `upsert_dag` with `name` and `spec` |
| `delete_file` with `path` and `hash` | `delete_dag` with `name` |
| `dagu_read` with `target: file` and `path` | `target: dag_spec`, for a DAG |

- **All three need the right to edit DAGs,** and work also while Git sync is off.
- **A YAML file is checked as a DAG** when Dagu would load it as one.
- **A new file that starts with `#!` becomes executable.** An existing file keeps its mode.
- **A file that a `.gitignore` ignores** can be written, but it is not in `git.items`.
- **Refused:** a path outside the DAG directory, and the files with secrets listed above. Wiki
  pages, skills, calendars, and A2A agents keep their own tools.

## Decisions

- **Who may write scripts?** Whoever may edit DAGs. They can already run any command.
- **Should publishing a DAG add its scripts by itself?** No. Which files change together is up to
  the person who publishes them, as in Git.

## What does not change

- **Runs.** Where steps start, `working_dir`, and `dependencies` work as today. How a step finds a
  script beside its DAG is the topic of [RFC 050](050-scripts-beside-a-dag.md).
- **Pulls and conflicts.** A file that was changed here and in Git stays as it is and is marked
  as a conflict. The other files are pulled.
- **Item names, existing REST calls, and DAG discovery.**

Git LFS stays unsupported.

## Performance

- **When.** Dagu looks for new files when it answers a request for the status. The page asks
  every 30 seconds while it is visible. One scan serves all tabs of a namespace for that time.
- **Cost.** One listing for each folder that is not ignored, and one check for each new file. A
  file is read once, and again only when its size or time changes. At 1 ms for each on NFS, 200
  folders and 100 new files take about 0.3 seconds.
- **Limits.** The scan stops at 1,000 new files, and the page says to add folders to
  `.gitignore`. A new file over 10 MB is not read until someone opens or publishes it.
- **Files page.** It reads one folder when you open it, and does not poll.
- **Storage.** About 200 bytes in the state file for each new file. No migration.

## Acceptance tests

- A new `scripts/load.sh` is listed, not ticked, and can be published. It stays executable on
  another server after a pull.
- A new `out.csv` is published neither by `dagu sync publish --all` nor by `publish-all` without
  `itemIds`.
- A new `data/x.csv` is not listed when `data/` is in `.gitignore`, and Dagu does not open
  `data/`. The same holds when only the subfolder `dags/` is synced, and the rule is in the
  `.gitignore` at the top of the repository.
- With `scripts/deploy.yaml` in Git, publishing a new `scripts/deploy` is refused, and the next pull
  works.
- A new `.env` is not listed, and `upsert_file` refuses it.
- A viewer sees the name of a new file, and not its text.
- A script that made a run fail is fixed on the Files page, and a retry of the run succeeds.
- When two people save the same file, the second save is refused and shows both versions.
- The Files page does not show `.env`, and a viewer cannot open the page.
- An agent writes `scripts/load.sh` with `upsert_file` and publishes it with the `git.items` of
  the result.
- An agent reads a script, a person saves it, and the `upsert_file` of the agent is refused. The
  same call without a hash is refused too.
- `upsert_dag` and `delete_dag` work as before.
