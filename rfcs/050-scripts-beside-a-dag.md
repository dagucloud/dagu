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
and `scripts/` is not in it. Until v2.5, steps started in the folder of the DAG, and this step
worked. Now you have to choose between two settings:

- **`working_dir`** makes all runs share one folder. Two runs at the same time can read each other's
  files, and still succeed.
- **`dependencies`** copies the files into every run, and you have to name them.

With this RFC, a step reads the real scripts, and still writes into the folder of its run. Dagu puts
a link to the real `scripts/` there:

```text
<folder of the run>/
  scripts -> dags/scripts
  out.csv
```

- **No upkeep.** Add, edit, rename, or delete helpers as you like. Only the command names a script.
- **No copies.** A folder with 500 files costs one link.
- **Runs stay apart.** What a step writes, such as `out.csv`, lands in the folder of its run.

## Which scripts are found

Before the first step of a run starts, Dagu looks at the words of all its commands:

| Command | What the run gets |
| --- | --- |
| `./scripts/load.sh` | A link to `scripts` |
| `python scripts/etl/load.py` | A link to `scripts`, so a helper in `scripts/lib` is found too |
| `./load.sh` | Copies of all scripts directly beside the DAG, so `./load.sh` finds `common.sh` |
| `psql -f sql/daily.sql` | Nothing. The file is not a script |
| `./scripts/${params.name}.sh` | Nothing. The path is not fixed text |
| `cd scripts && ./load.sh` | Nothing. `scripts` is a folder, and there is no `load.sh` beside the DAG |

The name of the folder does not matter. `bin/` or `etl/` work like `scripts/`. All steps of the run
share what it gets, so the order of the steps makes no difference.

A word counts when it is a relative path without `..`, and leads from the folder of the DAG file to
a script. A script is a file that starts with `#!`, a compiled program, or a file with a common
script extension, such as `.sh`, `.py`, `.js`, or `.ps1`. A compiled program directly beside the DAG
is copied only when a command names it.

Dagu looks at `run` and `action: exec`, also in handlers and in the body of a `foreach`. A child run
looks beside its own DAG file.

**A retry gets the current scripts.** Dagu replaces the links and copies that it made. It leaves a
file that a step wrote or changed. After a wait for a person, the run goes on with the files that it
waited with, as with `dependencies`.

**Nothing changes for:**

- a DAG or a step with `working_dir`
- steps in a container, and steps that run on another host over SSH
- a DAG without a file, such as one sent over the API

### When a script loads another file

Dagu reads the command, not the script. What the script finds depends on where the other file is:

| The script loads | On the Dagu host | On a worker or in a sandbox |
| --- | --- | --- |
| `$(dirname "$0")/common.sh`, in its own folder | Found | Found |
| `$(dirname "$0")/../lib/common.sh`, outside `scripts/` | Found | Not found. Use `dependencies: [scripts, lib]` |
| `./common.sh`, in `scripts/` | Not found | Not found |

In the last row, `./` is the folder of the run, not the one of the script. Such a script also fails
when you run it by hand as `./scripts/load.sh`.

A missing file fails the step, and the log names the file.

### Other files

Dagu cannot tell an input from an old output, so it adds only scripts by itself. For other files, use
`dependencies` as today:

```yaml
steps:
  - id: load
    run: ./scripts/load.sh sql/daily.sql
    dependencies: [sql]
```

When `dependencies` covers every script that the commands name in a folder, the run gets these copies
and no link, as today. Otherwise it gets the link, and Dagu copies nothing into the linked folder. So
`dependencies: [scripts/node_modules]` does not hide `scripts/load.sh`.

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

The DAG is the same as on the Dagu host. Scripts directly beside the DAG are sent in the same way,
and copied into the folder of each run.

- **Version.** Dagu looks for changes just before it sends a run. All steps of the attempt use that
  version. A retry gets the current one. After a wait for a person, the run goes on with the version
  from before the wait, as with `dependencies`.
- **What is not sent.** Files that a `.gitignore` ignores, such as `node_modules/`, and files that
  often hold a secret, such as `.env`. The rules are
  [those of RFC 048](048-git-sync-every-file.md#which-files-are-listed). The log of the run names
  what was left out. A script that a command names is sent also when it is ignored. Files that
  `dependencies` names are sent too, such as `scripts/node_modules`.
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

- **A script that starts with `cd "$(dirname "$0")"` leaves the folder of the run.** What it writes
  then lands in the real `scripts/`, and two runs at the same time can read each other's files. Leave
  the `cd` out, or use `dependencies: [scripts]`, which gives each run a copy.
- **A later step sees an edit that you make during the run,** as with `working_dir` today. When a
  run has to keep the files that it started with, for example because a person approves them, use
  `dependencies`.
- **A step that writes into `scripts/` changes the real folder.** On macOS, `rm -rf scripts/` with
  the slash at the end empties it. Python writes its `__pycache__` there, as when you run the
  script by hand.
- **`git clone <repo> .` fails when the run has a link or a copy,** also on a worker, since the folder
  is not empty. Clone into a folder of its own, such as `git clone <repo> repo`.
- **`find scripts -name '*.sh'` finds nothing,** since `find` does not follow a link. With
  `scripts/`, it works.

## Decisions

- **Why not copy the scripts into every run?** Each run would take longer and keep its own copy of
  every file.
- **Why not start in the folder of the DAG?** Two runs at the same time would write to the same
  `out.csv`, without any error.
- **Why not link everything beside the DAG?** Dagu cannot tell whether `data/` is read or written. Two
  runs would write to the same `data/out.csv`, without any error.
- **Why is `./load.sh` copied?** Steps write into the folder of the run. When a step writes
  `deploy.sh` there, a link would change the `deploy.sh` of another DAG. On Windows, a link to a file
  also needs special rights.
- **Why no new YAML key?** The command already names the script.

## Compatibility

- **Some DAGs that work today need a change.** This concerns a DAG whose steps make a script that also
  exists beside the DAG, at the same path. With a link, `git clone <repo> .` fails, and a step that
  writes `scripts/build.sh` overwrites the real file. Set `working_dir: .` on the steps that run such
  a script. They then start in the folder of the run as today, and Dagu does not look for scripts in
  their commands.
- **An older worker** ignores the new field. The step fails as it does today.
- **A downgrade is safe.** No stored data changes its form.
- **On Windows,** the link is a directory junction. It cannot lead to a network share. There, the
  step fails with an error that points to `dependencies`.

## Performance

- **On the Dagu host.** For each attempt, one check for each relative path in the commands, and one
  link for each folder. Dagu reads each named script once for its hash.
- **For scripts directly beside the DAG.** For each attempt that uses one, one listing of the folder,
  and one copy for each script in it. DAG files are skipped by name. A script in a folder avoids this.
- **For a worker.** For each run, one listing for each folder in `scripts/` and one check for each
  file. A file is read again only when its size or time changed. At 1 ms for each on NFS, 500 files
  take 0.5 seconds. `dependencies` reads all its files each time.
- **Network.** A version is sent once to each worker, not once for each run.
- **Storage.** About 100 bytes in the status of a run for each step with a script. Copies of scripts
  directly beside the DAG stay until the history of the run is removed: 20 scripts of 4 KB take 80 KB
  for each run. A worker keeps one copy for each version in use.
- **Warnings** are looked up only by `dagu validate` and for the DAG that is open in the editor,
  never for a list of DAGs.

## Acceptance tests

- `run: ./scripts/load.sh` succeeds without any other key, and `load.sh` finds `clean.sh` beside it.
- `run: ./load.sh` succeeds, and `load.sh` finds `common.sh` beside it.
- The first step reads `scripts/config.json`, and only the second one names `scripts/load.sh`. Both
  succeed.
- Two runs at the same time write `out.csv`, and each reads its own.
- A helper is added to `scripts/`, and the next run finds it. The DAG file did not change.
- A script fails, is fixed from the failed step, and a retry succeeds. The page of the first attempt
  says that the script was changed. The same holds for `./load.sh`.
- Removing the history of a run leaves the files in `scripts/` as they are, also on Windows.
- A step writes `build.sh` into the folder of the run, and another `build.sh` is beside the DAG. The
  next step runs the one of the run, also in a retry on the Dagu host. The other one is unchanged.
- A step writes `scripts/build.sh`, which also exists beside the DAG. The step that runs it has
  `working_dir: .`. It runs the one of the run, and the other one is unchanged.
- With `dependencies: [scripts/node_modules]`, `./scripts/load.sh` is found, and the real `scripts/`
  is unchanged. With `dependencies: [scripts]`, the run has copies and no link.
- `dagu validate` warns about `sql/daily.sql`. With `dependencies: [sql]`, the warning is gone, and
  the script beside the DAG still runs.
- The same DAG succeeds on a worker. A second run does not download `scripts/` again, and a run after
  an edit uses the new version.
- On a worker, `scripts/load.sh` finds `../lib/common.sh` with `dependencies: [scripts, lib]`.
- `scripts/.env` and an ignored `scripts/node_modules/` do not reach the worker, and the log names
  them.
- A step on a worker deletes the cached files as root. The next run succeeds.
- A sandboxed step runs the script, and cannot write to it.
