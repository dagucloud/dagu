# RFC 050: Files Beside a DAG

- **Status:** Implemented
- **Date:** 2026-12-31
- **Builds on:** [Spec 013](../specs/013-step-run.md#working-directory),
  [Spec 017](../specs/017-built-in-run-context.md#files-and-folders),
  [Spec 035](../specs/035-file-dependencies.md), [RFC 048](048-git-sync-every-file.md)
- **Affected areas:** `runctx`, `runtime`, `spec`, `service/worker`, `sandbox`, `cmd`, `api/v1`, `ui`,
  `specs` (006, 017, 035, 117), `conformance`, `skills`, `docs`

A new variable, `DAG_DIR`, names the folder of your DAG file. With it, a step can use every file beside
the DAG:

```text
dags/
  etl.yaml
  scripts/
    load.sh
    common.sh
  sql/
    daily.sql
```

```yaml
steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh" > out.csv
  - id: report
    run: psql -f "$DAG_DIR/sql/daily.sql"
    depends: load
```

- **To read a file beside the DAG,** start its path with `$DAG_DIR/`.
- **To write a file,** use a plain path such as `out.csv`, as today. It lands in the folder of the
  run, so two runs at the same time do not mix.

Dagu links nothing, and copies nothing on its own host. `load.sh` runs in its real folder, so it finds
`common.sh` through `$(dirname "$0")`.

## Why a variable

A plain path can lead to only one folder. For a run, this is an empty folder of its own, which keeps
runs apart. Until v2.5 it was the folder of the DAG, and `./scripts/load.sh` worked.

`DAG_RUN_WORK_DIR` names the folder of the run. No variable names the folder of the DAG. Today you have
to choose between two settings:

- **`working_dir: .`** starts all runs in the folder of the DAG. Two runs at the same time can read
  each other's files, and still succeed.
- **`dependencies`** copies files into every run, and you have to name them.

## What the variable holds

`${context.paths.dag_dir}` has the same value. It also works in fields that are not commands.

| The run | `DAG_DIR` |
| --- | --- |
| On the Dagu host | The folder of the DAG file |
| With `dependencies` on any step, on any host | The folder with the copies, the same as `DAG_RUN_WORK_DIR` |
| On a worker, without `dependencies` | No value |
| Of a DAG without a file, such as one sent over the API | No value |

- **No value.** When the DAG file names the variable, the run fails before its first step. The error
  gives the reason. Dagu does not look into the scripts.
- **Child runs.** A child run gets the folder of its own DAG file. An action gets the folder with its
  own files.
- **Your own `DAG_DIR`.** When the DAG sets a variable with this name, it keeps your value.
  `${context.paths.dag_dir}` always holds the value of Dagu.
- **Containers and SSH.** The path is one of the Dagu host or the worker, as for the other folders of
  the run. A container sees the folder only when the step mounts it.

## On a worker or in a sandbox

A worker is another computer, and a sandbox hides the files of the host. For both, name what the DAG
needs. A folder is enough, so a new file in it needs no change:

```yaml
worker_selector:
  os: linux
steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh" > out.csv
    dependencies: [scripts]
```

The command stays the same. Without `dependencies`, the run fails before its first step:

```text
This DAG uses DAG_DIR, but a worker does not have the folder of the DAG.
Name the files that the DAG needs, such as: dependencies: [scripts]
```

A sandboxed step fails with the same advice, unless its working directory is the folder of the DAG or a
folder above it. `dagu validate` and the editor report both cases before a run.

## When you forget the variable

`./scripts/load.sh` still fails, since it leads to the folder of the run. When the file is beside the
DAG, the error of the step says what to write:

```text
scripts/load.sh is not in the folder of the run. It is beside the DAG.
Write "$DAG_DIR/scripts/load.sh"
```

`dagu validate` and the editor give the same hint as a warning, and the editor can make the change. A
step gets no warning when it or its DAG has a `working_dir`. So `working_dir: .` on a step turns the
warning off, for example when an earlier step makes the file.

The hint never changes what a run does.

## Open a script from its step

A path that starts with `$DAG_DIR/` is a link, on the page of the DAG and on the page of a run. It opens
the file beside the graph, with the editor and the rights of the
[Files page](048-git-sync-every-file.md#files-page). When a script made a run fail, you open it from the
failed step, save the fix, and retry.

## What to know

- **Put the path in quotes.** Without them, the shell splits it at a space. The folder of Dagu
  Desktop on macOS has one: `~/Library/Application Support/Dagu Desktop`. In YAML, a command that
  starts with a quote needs `run: |`:

  ```yaml
  run: |
    "$DAG_DIR/scripts/load.sh"
  ```

- **A step reads the files as they are now.** It sees an edit that you make during the run, and a retry
  runs the fixed script. When a run has to keep the files that it started with, for example because a
  person approves them, use `dependencies`.
- **A script that changes into its own folder writes there.** After `cd "$(dirname "$0")"`, a plain path
  leads to the real `scripts/`, and two runs can mix.
- **`. ./common.sh` in a script** looks in the folder of the run. Write
  `. "$(dirname "$0")/common.sh"`.

## Decisions

- **Why not start in the folder of the DAG?** When a file to read is missing, the step fails at once.
  When two runs write the same file, both can succeed with wrong data. So a plain path is for
  writing, and reading needs the variable.
- **Why not find `./scripts/load.sh` without the variable?** Dagu would have to guess from the command
  which files a run needs, and link or copy them. Each guess needs exceptions, and a step could change
  the real files through a link.
- **Why does Dagu not send the whole folder to a worker?** It can hold all your DAGs, large data, and
  files with secrets.

## Compatibility

- **DAGs that work today** work the same. No default changes. Only a `DAG_DIR` that a DAG takes from the
  environment of the Dagu server gets a new value.
- **An older worker** does not set the variable, so the path starts with `/scripts/`, and the step
  fails. Upgrade the workers first.
- **A downgrade is safe.** No stored data changes its form.

## Performance

No risk for runs that succeed. The variable is one more value for each run, and no file is read for it.
A step that failed costs one check for each plain path in its command. `dagu validate` and the open
editor do the same check for one DAG, never for a list of DAGs.

## Acceptance tests

- `sh "$DAG_DIR/scripts/load.sh"` succeeds without any other key, and `load.sh` finds `common.sh` beside
  it and `../lib/lib.sh`.
- `psql -f "$DAG_DIR/sql/daily.sql"` reads the file beside the DAG.
- Two runs at the same time write `out.csv`, and each reads its own. The folder of the DAG is unchanged.
- The same command works in a DAG folder whose name has a space.
- A script fails, is fixed, and a retry runs the fixed one.
- With `dependencies: [scripts]`, the same DAG succeeds on the Dagu host, on a worker, and in a sandbox.
- On a worker without `dependencies`, the run fails before its first step, and the error names
  `dependencies`.
- A child run with a DAG file in another folder gets that folder.
- A DAG that sets `DAG_DIR` in `env` keeps its value.
- `run: ./scripts/load.sh` fails, and the error suggests `"$DAG_DIR/scripts/load.sh"`. `dagu validate`
  warns, and does not warn when the step has `working_dir: .`.
