# Spec 035: File Dependencies

A step often needs files that lie next to its DAG file, such as scripts and configuration. It names them under the key
`dependencies`. Dagu copies them into a folder of the run before the first step starts, both on a worker and on the
Dagu host.

In this example, a workflow and its files lie in one folder:

```text
reports/
├── report.yaml
├── config.json
├── notes.txt
└── scripts/
    ├── fetch.py
    └── render.py
```

`report.yaml` runs on a worker, which has none of these files:

```yaml
worker_selector:
  os: linux
steps:
  - id: fetch
    run: python scripts/fetch.py --config config.json
    dependencies:
      - scripts/*.py
      - config.json
  - id: render
    depends: fetch
    run: python scripts/render.py
```

On the worker, both steps start in a folder with these files:

```text
report.yaml
config.json
scripts/
├── fetch.py
└── render.py
```

`notes.txt` is missing, because no step names it. The worker needs its own `python`, since Dagu copies files, not the
programs that run them.

`dependencies` does not order steps. That is the job of `depends`.

## Scope

This spec defines:

- the step key `dependencies`, and which paths it accepts
- which files a run gets, and where its steps find them
- what happens to files that a step changes
- which files a retry, a run that waited for a person, and a child run get

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Where a step starts, and its own `working_dir` | [Spec 013](013-step-run.md#working-directory) |
| The folder of the DAG files | [Spec 102](102-namespaces.md#dag-directory) |
| Workers, and how they connect to the coordinator | [Spec 108](108-peer-transport.md) |
| Files that a run creates and Dagu keeps | [Spec 051](051-artifact.md) |
| Input and output files that decide whether a step has to run again | [Spec 033](033-build-workflows.md) |

This spec does not define how programs get onto a worker.

## Terms

- **DAG**: a workflow, written in a YAML file. A file can hold several DAGs, separated by `---`.
- **Run**: one execution of a DAG. An **attempt** is one pass through a run. A retry of the run starts a new attempt.
- **Child run**: a run that a step of another run starts. The run at the top is the **root run**.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator is the
  Dagu process that sends runs to the workers.
- **Dagu host**: the host that runs a DAG when no worker does.
- **Source folder**: the folder from which Dagu copies the files.
- **Work directory**: the folder for the files of one run.

Error messages call the copied files the `workspace bundle`, and a path under `dependencies` a `workspace include`.

## Files that a run gets

- **Declared files.** The declarations of the whole DAG file count: those of its steps, its handlers, the steps in the
  body of a `foreach`, and the other DAGs in the file. A step that the run later skips counts too.
- **The DAG file.** Dagu adds a copy of it.
- **No other files.** As soon as one step has `dependencies`, a file that no step declares is missing, also on the
  Dagu host. So a forgotten file shows up before the DAG moves to a worker.

All steps of the run share the copies. A declaration does not limit a file to its step.

Two other keys name files that Dagu does not copy by itself:

- **`params.schema`** can name a schema file for the parameters by a relative path. When a worker finds it neither among
  the copies nor on its own host, the run fails before its first step. The error names the path to declare.
- **`prompt_files`** names files with a prompt ([Spec 067](067-harness.md#prompt-files)).

## Paths and patterns

`dependencies` is one text or a list of texts. Each names a file or a folder, or is a pattern:

| Declaration | What Dagu copies |
| --- | --- |
| `config.json` | The file |
| `scripts` | The folder, with everything below it |
| `scripts/*.py` | Every file directly in `scripts` whose name ends with `.py` |
| `scripts/step?.py` | The same, for names such as `step1.py`. `?` stands for one character. |
| `data/[ab]*.csv` | Every `.csv` file directly in `data` whose name starts with `a` or `b` |
| `templates/**/*.html` | Every `.html` file below `templates`, at any depth |

A folder that matches a pattern is copied with everything below it.

A path is fixed text. A reference such as `${params.region}` is a validation error, and so is an empty text or an empty
list. Dagu does not replace environment variables or `~` either.

### Source folder

Each path starts at the source folder. This is the folder of the DAG file. When the DAG has a `working_dir` in its root,
the source folder is that folder instead.

The source folder is on the host that starts the run, never on the worker.

### Refused files

A run gets files only from its source folder. Dagu refuses a declaration for these reasons:

| Reason | What is refused |
| --- | --- |
| Outside the source folder | An absolute path, and a path that leads out of the folder with `..` |
| The source folder itself | `.` and `**`. Name its files and folders instead. |
| Symbolic link | Every link, also one inside a declared folder, and a file or folder that lies behind a link |
| Special file | For example a socket or a pipe, also one inside a declared folder |
| Git data | `.git` at the top of the source folder and everything in it, also when a pattern such as `*` matches it. Inside a declared folder, `.git` is no error, and Dagu leaves it out. |
| No match | A path or a pattern that matches no file and no folder |
| Invalid pattern | For example `[` |

One refused declaration keeps every step of the run from starting, even when its own step would be skipped. The error
names the path and the reason.

`dagu validate` and `dagu dry` do not look for the files, so these errors show up only when a run starts.

### Size limits

All files of a run together, with the DAG file, have these limits:

| What | Limit |
| --- | --- |
| Size | 256 MiB |
| Size after compression | 64 MiB |
| Number of files and folders | 8,192 |

Over a limit, no step starts, and the error names the limit.

## Where the files land

Dagu puts the files into the work directory of the run, under the same relative paths as in the source folder. A script
stays executable. The path of the directory is in
[`DAG_RUN_WORK_DIR` and `${context.paths.work_dir}`](017-built-in-run-context.md#files-and-folders).

Steps start in this directory. So with `dependencies`, the `working_dir` of the DAG only says where the files come from.
A step can still set a `working_dir` of its own. A relative one starts from the work directory.

```yaml
working_dir: /srv/shop
steps:
  - id: test
    run: ./test.sh data/orders.csv
    dependencies: [test.sh, data]
  - id: publish
    depends: test
    working_dir: /tmp
    run: sh "$DAG_RUN_WORK_DIR/test.sh" --publish
```

- `test` starts in the work directory. It runs the copy of `test.sh`, not the file in `/srv/shop`.
- `publish` starts in `/tmp`, and reaches the copy through `DAG_RUN_WORK_DIR`.

When any step has `dependencies`, [`DAG_DIR`](017-built-in-run-context.md#the-folder-of-the-dag) holds the same path
as `DAG_RUN_WORK_DIR`, on any host. So `sh "$DAG_DIR/scripts/load.sh"` runs the copy, and the same DAG runs on a worker
and in a [sandbox](117-sandbox.md#files). Without `dependencies`, a worker does not have the folder of the DAG, and a
run in which a step reads `DAG_DIR` fails there before its first step, with an error that names `dependencies`.

When a worker cannot get the files, or gets them damaged, the run fails before its first step.

## Changes to the files

A step can change, add and delete files in the work directory, and later steps see the result. Dagu copies nothing back
to the source folder.

- **On the Dagu host**, the work directory stays until the history of the run is removed.
- **On a worker**, Dagu deletes it when the attempt ends. What the steps changed or added there is gone.

To keep a file, store it as an [artifact](051-artifact.md). To pass on a value, use an
[output](012-step-outputs.md).

## When Dagu copies the files

Dagu copies the files when the run starts, not when it enters a queue. For a worker, it copies them just before it sends
the run there. A later change in the source folder does not reach the attempt.

### Retries

A retry of the run copies the current files again. This also holds when the `retry_policy` of the DAG starts the retry.
Only a run that waits for a person [keeps its files](#after-a-wait-for-a-person).

| Host | Files in the new attempt |
| --- | --- |
| Dagu host | The work directory of the earlier attempt, with the current files copied over it |
| Worker | Only the current files |

So on the Dagu host:

- A declared file that a step changed is replaced by the current one.
- Files that the steps added stay.
- A copy stays too when someone has deleted its file from a declared folder in the source folder.

The `retry_policy` of a step repeats the step within the same attempt. Dagu then copies nothing, and the step finds the
files as its last try left them. In a child run of [`parallel`](018-parallel-and-foreach.md#parallel), each try is an
attempt of its own.

### After a wait for a person

A run can wait for a person, such as for an approval, a [human task](031-human-task.md) or a reply to an
[agent](114-agent-conversations.md). The person may have looked at the files. So the run goes on with the files that it
waited with, even when the source folder has changed since.

This also holds when the person pushes the work back, and for a retry while a step still waits:

| Host | Files after the wait |
| --- | --- |
| Dagu host | The work directory, just as the steps left it |
| Worker | New copies of the files that Dagu copied before the wait. What the steps changed or added is gone. |

When the source folder has changed since, the log of a run on a worker says so.

The files of the wait can be missing:

- **On the Dagu host**, the run then does not go on. The error names the missing folder, and says to start a new run.
- **On a worker**, the run goes on with the current files. This can happen when the run began to wait before an upgrade
  from an older Dagu. The logs of the run and of the server warn that the files may differ.

One kind of child run always takes the current files after a wait: its DAG has a file of its own, and it runs on a
worker in the process of its parent. This is so with `worker_selector: local`, and on an
[SSH node](089-node-targeting.md#runs-bound-to-an-ssh-node).

## Child runs

Every child run has [a work directory of its own](019-sub-dag-working-directory.md). Its files depend on where its DAG
is defined:

| DAG of the child run | Files |
| --- | --- |
| In the file of its parent | The files of the parent run. A `working_dir` of the child DAG does not change where they come from. |
| In a file of its own | The files that this DAG declares, from its own source folder. It gets none from the parent run. |
| An action, such as `duckdb@v1` | The whole folder of the action, without a declaration |

**Changes by the parent.** A child DAG in the file of its parent gets the files without what the steps of the parent
changed. This is different on the Dagu host after a [wait](#after-a-wait-for-a-person). A child run that starts then
gets the declared files from the work directory of its parent, with these changes.

**Start from a worker.** A worker does not have the files of a DAG with a file of its own, so the coordinator copies
them. The child run does not start in these cases:

- The DAG file has changed since the parent read it. The error asks to load the DAG again and to retry.
- The server cannot find the DAG file.

**Disk space.** On the Dagu host, each child run keeps its copies until the history of the root run is removed. This
means one copy for each item of `parallel` or `foreach`, for each repeat of the step that starts the child run, and for
each call by an agent. The history of an active run is not removed. So a step that repeats without end, and starts a
child run each time, uses more and more space.

Dagu deletes the copies of an action after each attempt.
