# RFC 050: Scripts Beside a DAG

- **Status:** Proposed
- **Date:** 2026-12-30
- **Builds on:** [Spec 013](../specs/013-step-run.md#working-directory),
  [Spec 035](../specs/035-file-dependencies.md), [RFC 048](048-git-sync-every-file.md)
- **Affected areas:** `spec`, `runtime`, `sandbox`, `service/coordinator`, `service/worker`,
  `proto`, `api/v1`, `ui`, `specs` (013, 035, 117), `conformance`, `docs`

A script in a folder beside your DAG just runs. There is nothing to declare:

```text
dags/
  etl.yaml
  scripts/
    load.sh
    clean.sh
```

```yaml
steps:
  - id: load
    run: ./scripts/load.sh
```

Today this step fails with `No such file or directory`. A run starts in an empty folder of its own,
and `scripts/` is not in it. You have to choose between two settings:

- **`working_dir`** makes all runs share one folder. Two runs at the same time can read each other's
  files, and still succeed.
- **`dependencies`** copies the files into every run, and you have to name them.

With this RFC, Dagu puts a link to the real `scripts/` into the folder of the run:

```text
<folder of the run>/
  scripts -> dags/scripts
  out.csv
```

- **No upkeep.** Add, edit, rename, or delete helpers as you like. Only the command names a script.
- **No copies.** A folder with 500 files costs one link.
- **Runs stay apart.** What a step writes, such as `out.csv`, lands in the folder of its run.

## Which scripts are found

Just before a step starts, Dagu looks at the words of its command:

| Command | What the run gets |
| --- | --- |
| `./scripts/load.sh` | A link to `scripts` |
| `python scripts/etl/load.py` | A link to `scripts`, so a helper in `scripts/lib` is found too |
| `./load.sh` | A copy of this one file |
| `psql -f sql/daily.sql` | Nothing. The file is not a script |
| `./scripts/${params.name}.sh` | Nothing. The path is not fixed text |
| `cd scripts && ./load.sh` | Nothing. `scripts` is a folder, and there is no `load.sh` beside the DAG |

A word counts when it is a relative path without `..`, and leads from the folder of the DAG file to
a script. A script is a file that starts with `#!`, a compiled program, or a file with a common
script extension, such as `.sh`, `.py`, `.js`, or `.ps1`.

Dagu looks at `run` and `action: exec`, also in handlers and in the body of a `foreach`. A child run
looks beside its own DAG file.

**What the folder of the run already has stays.** When a step has cloned a repository or written a
script to the same path, the next step uses that one. The same holds for the copies of
`dependencies`.

**Nothing changes for:**

- a DAG or a step with `working_dir`
- steps in a container, and steps that run on another host over SSH
- a DAG without a file, such as one sent over the API

### Other files

Dagu cannot tell an input from an old output, so it adds only scripts by itself. For other files, use
`dependencies` as today:

```yaml
steps:
  - id: load
    run: ./scripts/load.sh sql/daily.sql
    dependencies: [sql]
```

`dagu validate` and the editor warn when a command names a file or a folder beside the DAG that the
run will not get. The warning says how to fix it, and the editor can add the line for you:

```text
step "load": sql/daily.sql is beside the DAG, but the run will not have it.
Add it to the step: dependencies: [sql/daily.sql]
```

## On a worker

A worker does not have your folder, so a link alone is not enough. Dagu sends `scripts/` to the
worker once, and again only after a file in it changed:

```text
<cache of the worker>/scripts@a1b2/
<folder of run 1>/scripts -> scripts@a1b2
<folder of run 2>/scripts -> scripts@a1b2
```

The DAG is the same as on the Dagu host.

- **Version.** Dagu looks for changes just before it sends a run. All steps of the attempt use that
  version. A retry gets the current one. After a wait for a person, the run goes on with the version
  from before the wait, as with `dependencies`.
- **What is not sent.** Files that a `.gitignore` ignores, such as `node_modules/`, and files that
  often hold a secret, such as `.env`. The rules are
  [those of RFC 048](048-git-sync-every-file.md#which-files-are-listed). The log of the run names
  what was left out. A script that a command names is sent also when it is ignored. For anything
  else that a script needs, use `dependencies`.
- **Limits.** The [size limits](../specs/035-file-dependencies.md#size-limits) and the
  [refused files](../specs/035-file-dependencies.md#refused-files) are those of `dependencies`. When
  the folder cannot be sent, the step that needs it fails, and the error names the file or the limit.
- **Protection.** The cached files are read-only. A step that runs as root can still change them, so
  the worker checks names, sizes, and times before each run, and gets the folder again when they
  differ.
- **Cleanup.** The worker deletes a version that no run has used for a day.

Programs such as `python` have to be on the worker, as today.

## In a sandbox

A sandboxed step sees the real `scripts/` read-only. So it can run the scripts, and cannot change
what the next run executes.

## See and fix a script

The path of a script in a step becomes a link, on the page of the DAG and on the page of a run. It
opens the script beside the graph, so you do not leave the page. The editor and the rights are those
of the [Files page](048-git-sync-every-file.md#files-page). When a script made a run fail, you open
it from the failed step, save the fix, and retry.

The editor shows the script as it is now. When it is no longer the one that the run used, the page
says so:

```text
scripts/load.sh was changed after this run.
```

Dagu keeps only the hash of the script for this, not its old text. The old text is in Git.

## What to know

These hold on the Dagu host, where the link leads to your real files:

- **A later step sees an edit that you make during the run,** as with `working_dir` today. When a
  run has to keep the files that it started with, for example because a person approves them, use
  `dependencies`.
- **A step that writes into `scripts/` changes the real folder.** On macOS, `rm -rf scripts/` with
  the slash at the end empties it. Python writes its `__pycache__` there, as when you run the
  script by hand.
- **`find scripts -name '*.sh'` finds nothing,** since `find` does not follow a link. With
  `scripts/`, it works.

## Decisions

- **Why not copy the scripts into every run?** Each run would take longer and keep its own copy of
  every file.
- **Why not start in the folder of the DAG?** Two runs at the same time would write to the same
  `out.csv`, without any error.
- **Why is `./load.sh` copied?** On Windows, a link to a file needs special rights, and a link to a
  folder does not. A helper beside it is not copied. Put both into a folder.
- **Why no new YAML key?** The command already names the script.

## Compatibility

- **DAGs that work today** find the same files, since a link is made only for a path that is missing.
- **An older worker** ignores the new field. The step fails as it does today.
- **A downgrade is safe.** No stored data changes its form.
- **On Windows,** the link is a directory junction. It cannot lead to a network share. There, the
  step fails with an error that points to `dependencies`.

## Performance

- **On the Dagu host.** For each step, one check for each relative path in the command, and one link
  for each folder. Dagu reads the script once for its hash.
- **For a worker.** For each run, one listing for each folder in `scripts/` and one check for each
  file. A file is read again only when its size or time changed. At 1 ms for each on NFS, 500 files
  take 0.5 seconds. `dependencies` reads all its files each time.
- **Network.** A version is sent once to each worker, not once for each run.
- **Storage.** About 100 bytes in the status of a run for each step with a script. A worker keeps one
  copy for each version in use.
- **Warnings** are looked up only by `dagu validate` and for the DAG that is open in the editor,
  never for a list of DAGs.

## Acceptance tests

- `run: ./scripts/load.sh` succeeds without any other key, and `load.sh` finds `clean.sh` beside it.
- Two runs at the same time write `out.csv`, and each reads its own.
- A helper is added to `scripts/`, and the next run finds it. The DAG file did not change.
- A script fails, is fixed from the failed step, and a retry succeeds. The page of the first attempt
  says that the script was changed.
- Removing the history of a run leaves the files in `scripts/` as they are, also on Windows.
- A step writes `scripts/build.sh` in the folder of the run. The next step runs that one, not the
  script beside the DAG.
- `dagu validate` warns about `sql/daily.sql`. With `dependencies: [sql]`, the warning is gone, and
  the script beside the DAG still runs.
- The same DAG succeeds on a worker. A second run does not download `scripts/` again, and a run after
  an edit uses the new version.
- `scripts/.env` and an ignored `scripts/node_modules/` do not reach the worker, and the log names
  them.
- A step on a worker deletes the cached files as root. The next run succeeds.
- A sandboxed step runs the script, and cannot write to it.
