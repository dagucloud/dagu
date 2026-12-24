# Spec: File Dependencies

## Status

Implemented.

## Scope

This spec defines:

- the step-level `dependencies` field
- dependency path matching and validation
- local and distributed workspace snapshot and materialization behavior
- retry and inline child-DAG behavior
- coordinator-owned snapshots for separately fetched named child DAGs

This spec does not define:

- external tool installation
- build-workflow input materialization or reuse
- artifact persistence after a DAG-run finishes

## Goal

A DAG can use declared files from its working directory with the same isolated workspace behavior in local and distributed execution.

## Behavior

### Declaration

- A step may declare `dependencies` as one string or an array of strings.
- Each string must be literal and must not contain a Dagu value reference.
- Declarations on regular steps, lifecycle handlers, foreach body steps, and every inline DAG document contribute to one snapshot for the dispatched DAG-run.

### Matching

- Paths resolve relative to the DAG working directory. When `working_dir` is omitted, the authored DAG file's directory is the source root.
- An exact regular file selects that file.
- An exact directory selects the directory and its descendants recursively.
- A glob may use `*`, `?`, character classes, and `**`.
- Overlapping selections include each filesystem entry once.
- Every declaration must match at least one filesystem entry when the run workspace is prepared.
- Absolute paths, parent traversal, `.git` paths, symlinks, special files, and invalid glob patterns are invalid.
- The file of a relative `params.schema` is a file like any other. The snapshot of a run holds it only when a step declares it.

### Workspace execution

- A local or distributed start or retry snapshots the current matching entries before execution. A run that [waits for a person](#waiting-runs) goes on with the files that it has.
- The snapshot contains the exact DAG definition carried by the dispatched task.
- Local execution materializes the snapshot directly. Distributed execution transports the immutable content-addressed bundle through the coordinator before the worker materializes it.
- The snapshot is materialized as `DAG_RUN_WORK_DIR` and `${context.paths.work_dir}` before execution.
- The materialized directory is the process working directory for the DAG. An explicit step working directory retains its normal precedence.
- The bundle must not exceed 64 MiB compressed, 256 MiB extracted, or 8192 entries.

### Retries

- Each independently executed retry creates a fresh snapshot from the DAG working directory, unless the run or a step of it [still waits for a person](#waiting-runs). It does so after an approval too, and also when the DAG's `retry_policy` starts it.
- On the Dagu host, a retry keeps the run work directory and writes the snapshot over it. A snapshot entry replaces whatever is at its path, also a file that a step changed. Every other file stays, such as those that steps wrote. When every declaration still matches, a file of an earlier snapshot that the DAG working directory no longer has therefore stays too, such as one deleted from a declared directory.
- On a worker, a retry has only the files of its snapshot.

### Waiting runs

A run that goes on after an approval, a push-back, a human task, or a reply to a waiting chat or agent step uses the files that it waited with. So does a retry while the run or a step of it still waits for a person. A file that changed at the source after a person reviewed the run does not reach it, except in the last two cases on a worker below. This is about a DAG that declares files, and about an inline child DAG that waited with those of its parent.

On the Dagu host:

- The run keeps its work directory as it is, with what its steps wrote, and takes no snapshot.
- When the directory that a run of a DAG with declared files waited in is gone, or is not its run work directory, the run fails to go on before any step starts. It then still waits, with the action of the person recorded, unless a queue dispatched it or it went on with its parent. A directory that the steps emptied stays empty. A run that waited without declared files goes on in a new directory when its own is gone.
- An inline child DAG that waited keeps its own work directory in the same way. One that such a run starts gets the declared files as they are in the parent's work directory, and so does one that goes on with its parent when the directory that it waited in is gone.
- The run of an inline child DAG does not record that it had files of its parent. When the child declares none, its run work directory is gone, and it goes on without its parent, as when its call step repeats, it therefore goes on in a new directory without those files. Only a child that waited under an earlier version, in a temporary directory, fails to go on.

On a worker:

- The run materializes the bundle that it waited with. So does a step retry of a parallel child by its `retry_policy`. When the files did change, the logs of the run and of the server say so.
- When the server does not have that bundle, as for a run that started to wait under an earlier version, the run goes on with the current files, and the logs of the run and of the server warn that they may differ.
- A named child DAG that runs in the process of its parent's worker, as with `worker_selector: local` or a binding to an SSH node, takes the current files after a wait.

### Child DAGs

- Inline multi-document child DAGs reuse the root DAG's snapshot. Each child run has it in its own run work directory. When the child runs on the host of the root, that directory follows [Retries](#retries) and [Waiting runs](#waiting-runs), as the root's does.
- A child run on the host of the root, inline or named, keeps its files until the history of the root run is removed: one copy for each item of `parallel` or `foreach`, for each repeat of a call step with `repeat_policy`, and for each call of the child as a tool of an agent step. The history of an active run is not removed, so a step that repeats without a limit adds copies for as long as it runs.
- An action ships its whole folder without a declaration. Its inline child DAGs read it from a temporary copy for each attempt, which is removed after the attempt.
- A separately fetched named child DAG creates an independent snapshot from its authoritative source workspace and does not inherit its parent's snapshot.
- When the dispatching host cannot access that source workspace, the coordinator verifies that the fetched definition still matches the authoritative stored DAG before creating the snapshot. If the definition changed, dispatch fails so the caller can reload and retry.

## Errors

| Failure class | Required diagnostic |
| --- | --- |
| Value reference in a dependency | validation error naming `dependencies` |
| Invalid or unsafe path | workspace preparation fails with the dependency path and reason |
| Declaration with no match | workspace preparation fails naming the unmatched declaration |
| Unsupported filesystem entry | workspace preparation fails naming the entry type and path |
| Directory gone, or not the run work directory, in which a run of a DAG with declared files waited | a local run fails before step execution, naming the directory |
| Bundle limit exceeded | workspace preparation fails naming the exceeded limit |
| Named child changed after remote resolution | dispatch fails and instructs the caller to reload and retry |
| Authoritative named-child source unavailable | dispatch fails before worker execution |
| Worker download, verification, or extraction failure | DAG-run fails before step execution |
| Relative `params.schema`, without a variable, that a worker finds neither in the snapshot nor on its host | DAG-run fails before step execution, naming `params.schema`, the place of the file in the snapshot, and `dependencies` |

## Examples

```yaml
steps:
  - id: backup
    run: ./scripts/backup.sh --config config/app.yaml
    dependencies:
      - scripts/**
      - config/app.yaml
```

```yaml
steps:
  - id: import
    run: python scripts/import.py
    dependencies: scripts/import.py
```
