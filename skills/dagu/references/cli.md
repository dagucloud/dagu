# Dagu CLI Reference

Global flags on most commands: `--config/-c`, `--dagu-home`, `--quiet/-q`, `--cpu-profile`; `dagu migrate workspaces` takes no `--quiet` or `--cpu-profile`. Commands that address a namespace also take `--namespace` (see [Namespaces](#namespaces))

Advanced and deprecated flags below remain implemented in `internal/cmd/start.go`, `internal/cmd/enqueue.go`, and `internal/cmd/exec.go`, so this reference keeps them documented even when they are mainly used by automation or backward-compatibility paths.

## Namespaces

One server serves several namespaces, each with its own DAGs, runs, base config, secrets, profiles, notification routes, incident policies, wiki, and access. The default namespace's DAG directory is `paths.dags_dir` and its base config `paths.base_config`. Every other namespace's DAG directory is `<paths.namespaces_dir>/<name>/`, holding its DAG files, its base config in `base.yaml` (not a DAG), and its wiki in `wiki/`. `paths.namespaces_dir` (`DAGU_NAMESPACES_DIR`, or `--namespaces-dir` on `server`, `scheduler`, and `start-all`) defaults to `namespaces` beside the default `dags` directory. A namespace's state lives in `<paths.data_dir>/namespaces/<name>/`, never in its DAG directory; a set `paths.log_dir`, `artifact_dir`, `dag_runs_dir`, or `dag_run_work_dir` holds that kind in `namespaces/<name>/` under it, and that of the library DAG runs the namespace started in `namespaces/<name>.library/`. A namespace made from a v2 workspace reads its v2 base config and wiki pages in place until it has its own. Child DAGs that several namespaces call live in the library, `paths.alt_dags_dir`: library DAGs are not scheduled and are left out of DAG lists, which show them only with `library=true`, and run in the namespace of the run that calls or starts them, with that namespace's settings.

A command addresses the namespace named by `--namespace`, else by `DAGU_NAMESPACE`, else the namespace whose DAG directory holds the current directory, else `default`. Names match without regard to case. A name that no namespace has fails the command with `namespace "<name>" does not exist; --namespace names it` (or `DAGU_NAMESPACE names it`), so a stale `DAGU_NAMESPACE` shows; `dagu namespace list` lists the namespaces.

- A DAG given by name resolves in the addressed namespace. When the namespace lacks it and other namespaces or the library have a DAG of that name, commands that load the DAG by name, such as `start`, `enqueue`, `dry`, `stop` without `--run-id`, `restart`, `validate`, `test`, `backfill`, and `calendar fires`, fail with the API's 404 text and the fix, such as `DAG slow not found in namespace default; namespaces with a DAG of that name: weather. Run the command with --namespace weather`, or the library DAG's file to pass. `status`, `history`, `retry`, `dequeue`, and `stop --run-id` look the name up in the namespace's run history instead. A DAG file given by path must belong to the addressed namespace or lie in the library; a file of another namespace is refused, and the error names that namespace. `dagu test` is the exception: it runs each test file in the namespace of the DAG it tests. A file outside every namespace and the library, such as one in `/tmp`, runs in the addressed namespace.
- A library DAG given by its file's path, as to `dagu start`, `status`, `retry`, or `stop`, runs or reads its runs in the addressed namespace. A start is refused when the namespace has a DAG of the same name.
- `dag.run` resolves its target in the caller's file and namespace, then the library; a target in another namespace fails the step. A path to another namespace's DAG file gets a load error that names both namespaces; a name that only another namespace has fails as missing from the caller's namespace and the library.
- Every step that runs on the server gets `DAGU_NAMESPACE` set to its run's namespace, so a `dagu` command in a step addresses that namespace from any directory. A step on a worker does not.
- `dagu server`, `scheduler`, `coordinator`, `start-all`, and `worker` serve every namespace and refuse `--namespace`.
- With a remote context, `--namespace`, else `DAGU_NAMESPACE`, names the namespace on the server, else `default`; the current directory does not choose. Before it sends any request in a namespace other than `default`, the command checks that the server lists it for the context's API key, and fails otherwise, also against a server without namespaces, which would act on its default namespace; pass `--namespace default` there only when the command means that server's DAGs.
- `dagu sync` works on `git_sync` in `config.yaml`, which syncs the default namespace's DAG directory. An admin gives another namespace a git sync of its own in the UI or API.

```sh
dagu namespace list
dagu namespace create <name>
dagu namespace delete [--yes/-y] <name>
dagu migrate workspaces [--config <file>] [--dagu-home <dir>]
dagu migrate undo [--dry-run] [--yes/-y] [--config <file>] [--dagu-home <dir>]
dagu migrate redo [--config <file>] [--dagu-home <dir>]
```

- `list` — Each namespace with its display name, state, and DAG directory. A `missing` namespace's DAG directory is gone: it is not scheduled, and keeps its runs, settings, and grants until the directory returns or the namespace is deleted. `deleting` marks a delete that is running or stopped partway; deleting the namespace again finishes it
- `create` — Registers a namespace and creates its DAG directory when it does not exist; a directory that is already there, such as from a git checkout, becomes the namespace's. Every server, scheduler, and coordinator starts using it without a restart. A name is 1 to 64 ASCII letters, digits, `-`, and `_`, starting with a letter or digit, unique without regard to case; `default` and Windows device names such as `con` are refused. A name never changes; pages show a display name, which an admin changes in the UI or API
- `delete` — Once every server, scheduler, and coordinator has let go of the namespace, removes its DAG directory, its state, its grants, and each API key and service account left with no role. It first names what it removes and asks `Continue? [y/N]`; any answer but yes prints `Cancelled.` and changes nothing. `--yes` deletes without asking, and is required without a terminal, where it otherwise fails with `no terminal to confirm the delete of namespace <name> on; pass --yes to delete it`. Refused, changing nothing, for the default namespace, while a run of the namespace is queued, running, or waiting, while a git checkout tracks files in its DAG directory, while the namespace has a record of a file that runs in place as its own, even when the file is gone, while the wiki folder of the v2 workspace it came from holds pages, and while the namespace owns connections, which the error names
- `migrate workspaces` — Prints what the first v3 start does to a v2 install: the namespace each workspace becomes, the DAG files that run in place, the state paths that move, and each item that needs attention, with what to do. It changes nothing on disk and takes no lock, so it can run against a live v2 install or a copy; point it at the install with `--config` or `--dagu-home`. Once the install is migrated, it prints the report that the migration recorded, and, while the copy for `dagu migrate undo` exists, until when the undo can give the data back to v2. Exits 0 whether or not items need attention, and non-zero when it cannot read the install or a migration has started and not finished. Local context only
- The first v3 start migrates a v2 install. Only `server`, `scheduler`, `coordinator`, and `start-all` cancel active v2 runs for it. Any other command that reads the local data, a step of a v2 run that calls `dagu` included, exits 1 and migrates nothing while a v2 run, a run on a worker, a v2 scheduler or coordinator, or a run in a v2 namespace is active. The message names them and what to do: wait for the runs or start the server; stop a v2 scheduler or coordinator, and let a run in a v2 namespace finish: the server only waits for them. `migrate workspaces` still works, and so do commands that read no local data, such as `config`, `context list`, `worker`, and `mcp`. While another process migrates, a command waits, and after a second says on stderr what that process does
- Before it changes any data, the first start saves a copy of the v2 settings that it rewrites, for `dagu migrate undo`, for 30 days. While `dagu migrate undo` gives the data back to v2, and after it did, every command that would migrate the data, `server` and `migrate workspaces` included, exits 1, leaves the data as it is, and says what to run
- `migrate undo` — For 30 days after the first v3 start, gives the data back to v2 with what v3 made since: runs, logs, and state are joined into v2's directories; secrets, profiles, notification routes, incident policies, and views come back from the copy the migration saved; each namespace role in a migrated namespace becomes that workspace's role, and an account with no role in the default namespace is disabled (a key expires). What v2 has no place for, such as a namespace created since, goes to `<data_dir>/migration/undone-<time>/`. It prints what goes back and asks; `--dry-run` only prints, `--yes` skips the question, and without a terminal one of them is required. Refuses, naming them, while a server, scheduler, coordinator, or run on this computer uses the data. Can be stopped and run again. Afterwards v3 refuses the data until `migrate redo`, which lets the next start migrate again. Local context only

## Core Commands

### dagu start

Execute a DAG.

```sh
dagu start [flags] <dag> [-- params...]
```

Flags:

- `--params/-p` — Parameters (key=value or positional)
- `--name/-N` — Override DAG name
- `--run-id/-r` — Custom run ID
- `--from-run-id` — Historic dag-run ID to use as the template for a new run; the new run keeps its params and node list
- `--only` — Run only this step (name or ID) in a new run of the current definition; repeatable. Other steps are recorded as skipped. Not with `--from-run-id`
- `--outputs-from` — Finished run of the same DAG whose work directory, and the outputs of the skipped steps that the `--only` steps depend on, feed the run (requires `--only`)
- `--reuse-from` — Finished run of the same DAG whose unchanged steps this run reuses instead of running: a step whose definition, the steps it depends on, the parameters, the runtime profile, the base config, and the DAG's other settings are as they were, and that succeeded there, carries its outputs; the changed steps, the steps after them, and the steps sharing a browser (`browser.share`) with them run. Use it while editing a DAG to rerun only what an edit changed. When nothing changed, or nothing can be reused, every step runs and nothing is carried. Not combinable with `--only` and its output flags
- `--output-from` — Run that gives the outputs of ONE skipped step, as `<step>=<run-id>`; repeatable, takes precedence over `--outputs-from` for that step (requires `--only`). The run must be a finished run of the same DAG, and the step must have succeeded there
- `--output` — Deprecated: use `--output-from`. Output of a step skipped by `--only`, as `<step>.<name>=<value>`; repeatable, takes precedence over `--outputs-from` and `--output-from` (requires `--only`)
- `--allow-changed` — Reuse the outputs of skipped steps that changed since the run they come from (the step, a step it depends on, the parameters, the runtime profile, the base config, or the top-level settings). Without it such a step is refused, and the error names what changed; the run records what changed for each step it reused anyway (requires `--only`)
- `--labels` — Additional labels (comma-separated key=value or key-only)
- `--tags` — Deprecated alias for `--labels`
- `--default-working-dir` — Default working directory for DAGs without explicit workingDir
- `--no-reuse` — Recompute reusable build steps while preserving staged, atomic publication
- `--recursive-output` — Expand sub-DAG runs in the final summary tree, showing each child's steps and output inline. Failed sub-runs are expanded first; when a run has more sub-runs than the limits allow, the rest keep their reference line and a notice counts them. Not supported with a remote context
- `--worker-id` — Worker ID executing this DAG run; auto-set in distributed mode and defaults to `local`
- `--worker-label` — Worker label (`key=value`) this run requires, replacing the DAG's `worker_selector` for this run and kept with the run for retries; repeatable. Not with `--worker-id`
- `--node` — Node to narrow the run to, inventory or worker; repeatable. Steps with `nodes`, in the run and its child runs, run only on listed nodes; a step none of whose nodes is listed is skipped without blocking later steps, and the run fails with `no listed node was selected` when every such step is left without a node. A `node: required` DAG takes exactly one `--node` and runs bound to it; bound to a worker node, it runs on that worker. Each name must be a node; retries, `dagu restart`, and `--from-run-id` keep the list. Not with `--only` or `--from-run-id`
- `--trigger-type` — Trigger source (`scheduler`, `manual`, `webhook`, `subdag`, `retry`, `catchup`, `restart`); defaults to `manual`

A DAG with `restart_policy: always` or `unless-stopped` has one run at a time: while a run is active, `dagu start`, `dagu enqueue` and `dagu retry` are refused. With no active run they work, which is how a stopped service comes back.

A DAG with `disabled: true` gets no new run: `dagu start`, `dagu enqueue`, `dagu retry`, `dagu restart` and `dagu backfill` are refused, as are the API, the UI, webhooks, its schedule and automatic retries. A step that calls it as a sub-DAG fails. Its queued runs are aborted when their turn comes, and its open backfills are cancelled. Runs already in progress keep running until they end or its `schedule.stop` stops them. `dagu test` still runs it. Remove the line, or set `disabled: false` when the base config disables it, to turn it back on.

`dagu start` places a run as the start request and the scheduler do. A run of a DAG with `worker_selector`, a run with `--worker-label`, and every run under `default_execution_mode: distributed` goes to the coordinator, and a run bound to a worker node goes to that worker. `worker_selector: local` and `coordinator.enabled: false` keep any other run on the Dagu host. A run bound to a worker node always needs the coordinator: with `coordinator.enabled: false` it fails before it starts, and it never runs on the host. A dispatched run's command waits for the run to end, shows its progress as a local run's does, and exits as the run ended. Ctrl+C cancels the run on its worker. A Ctrl+C during the dispatch itself stops further retries and the fallback to other coordinators, and waits up to the request timeout (5 minutes) for the coordinator to answer the call in flight, so a run the coordinator took is cancelled too. A second Ctrl+C exits at once; a run the coordinator took may then keep running, and a `--only` run may stay queued. When no coordinator answers, the command fails (`no coordinators available`) and the run does not run on the host. `dagu exec`, `dagu retry` and `dagu restart` place runs the same way.

### dagu enqueue

Enqueue a DAG run for later execution.

```sh
dagu enqueue [flags] <dag> [-- params...]
```

Flags:

- `--params/-p` — Parameters (key=value or positional)
- `--name/-N` — Override DAG name
- `--run-id/-r` — Custom run ID
- `--queue/-u` — Override the DAG-level queue definition
- `--worker-label` — Worker label (`key=value`) this run requires, replacing the DAG's `worker_selector` for this run and kept with the run so queued dispatch and retries route the same way; repeatable
- `--node` — Node to narrow the run to, as for `dagu start`; repeatable, and the queued run keeps the list
- `--labels` — Additional labels (comma-separated key=value or key-only)
- `--tags` — Deprecated alias for `--labels`
- `--default-working-dir` — Default working directory for DAGs without explicit workingDir
- `--no-reuse` — Recompute reusable build steps when the queued run starts
- `--trigger-type` — Trigger source (`scheduler`, `manual`, `webhook`, `subdag`, `retry`, `catchup`, `restart`); defaults to `manual`

### dagu exec

Execute a one-off command as a DAG run without a DAG YAML file.

```sh
dagu exec [flags] -- <command> [args...]
```

Flags:

- `--run-id/-r` — Custom run ID
- `--name/-N` — Override DAG name
- `--workdir` — Working directory for the command (defaults to the current directory)
- `--shell` — Override shell binary for the command
- `--base` — Path to a base DAG YAML whose defaults are applied before inline overrides
- `--env/-E` — Environment variable (`KEY=VALUE`) to include in the run; repeatable
- `--dotenv` — Path to a dotenv file to load before execution; repeatable
- `--worker-label` — Worker label selector (`key=value`) for distributed execution; repeatable

### dagu dequeue

Remove a queued DAG run, or the next run of the addressed namespace in a queue: `dagu dequeue <queue-name> [--dag-run/-d <dag:run-id>]`. The run leaves the queue and the run history; a dequeued retry leaves the run as its earlier attempt ended. A run that a service's restart policy queued stays visible as aborted, and the service stays stopped. A queued run of a distributed DAG is also dropped at the coordinator, so no worker starts it later

### dagu stop

Stop an active DAG run: `dagu stop <dag-name> [--run-id/-r <id>]`

With `--run-id`, a root run waiting for an approval or a human task ends as aborted without running its remaining steps, and a queued run of a distributed DAG that no worker has taken yet, such as one the coordinator holds while no worker matches, ends as aborted with `canceled before the run started`. When the coordinator cannot be reached, the stop is recorded instead, and the coordinator ends the run when a worker claims it.

### dagu restart

Stop and restart a DAG run: `dagu restart <dag-name> [--run-id/-r <id>]`

The command stops the run, on the host or on a worker, and starts the new run where `dagu start` would place it. When the new run goes to the coordinator, the command first checks that the coordinator answers, and the worker too for a run bound to a worker node, so a restart that cannot dispatch stops nothing.

A DAG with `restart_policy: always` or `unless-stopped` is refused: the scheduler starts its runs, so stop the running run instead. With `unless-stopped`, the scheduler starts no run after a stop: start the DAG again with `dagu start`.

### dagu retry

Retry a previous DAG run using the same run ID.

```sh
dagu retry <dag> --run-id/-r <id> [--step <name>] [--downstream] [--bypass-preconditions] [--worker-id <id>]
```

`--step` retries only the selected step. Add `--downstream` to also reset every reachable descendant; unrelated branches keep their current status. `--downstream` requires `--step`. Add `--bypass-preconditions` to skip step precondition evaluation for this retry; it also requires `--step` and a local CLI context. DAG-level preconditions and lifecycle handlers still apply. With `--sub-run-id <child-id>`, the bypass also reaches the selected child retry, including children dispatched to workers.

A retry goes where `dagu start` would place the run, so a retry of a run with a worker selector goes to the coordinator. A retry that resumes an agent session goes to the worker that holds it. A DAG that uses a global queue enqueues the retry instead, and the scheduler places it.

A retried step with `nodes` runs again only on the nodes that did not succeed, keeping the nodes it last recorded, or matching its selector again when it has no readable records; see `nodes:` in the step types reference.

While the run is still running, `--step` retries a failed step in the same attempt, then the steps that its failure blocked; other steps are not touched. The command returns once the run accepts the retry, and fails with one sentence when it refuses: a later step already used the result (named), the failure was already retried, the run is stopping, or a worker or a coordinator is too old for it. Without `--step`, `dagu retry` needs a finished run. The same retry is **Retry step** in the UI, `POST /dag-runs/{name}/{dagRunId}/retry` with `stepName` over REST, and `action=retry` over MCP; for a step of a child run, add the child's run ID (`--sub-run-id`, `subDAGRunId`). Pass the step's `failureId` over REST or MCP so that a repeated request runs the step once. Fix the cause first: earlier side effects remain. A step of a child run that has ended can be retried too, at any depth: only that child runs again, and the parallel step that called it keeps the results of its other children. When a later step in that child, or in an ended run above it, already used the result, add `--downstream` (`includeDownstream`): every step after it in those runs runs again too, also one that succeeded. A later step of a run that still runs keeps the retry refused. The retry is refused when the step that called the child does not meet its preconditions now, unless you pass `--bypass-preconditions`.

### dagu hold and dagu release

Keep a step that has not started from starting, and let it start again:

```sh
dagu hold    --run-id=<run-id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
dagu release --run-id=<run-id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
```

The run must be running or waiting. The status of the step is `on_hold` once the run reaches it. The steps after it wait, and other steps go on. When nothing else is left to do, the run waits without a process, and `dagu release` continues it in the foreground, or leaves it to the scheduler when its queue is configured or it runs on a worker. Failed and aborted steps of other branches do not run again; a retry runs them. A release before the run reaches the step leaves no trace. A retry of the run or of an earlier step, automatic or manual, keeps the hold. A retry of the held step itself removes it and runs the step. Refused with one sentence: a step that has started, a run that has ended, a handler, a step of an agent DAG, a run on a worker that an older version of Dagu runs, and, while the root runs another step, a waiting child run below a call that repeats or has `nodes`. The same is **Hold** and **Release** on a step in the UI, and `PUT /dag-runs/{name}/{dagRunId}/steps/{stepName}/hold` with `{"hold": true}` or `{"hold": false}` over REST, and `dagu_execute` with `action=hold` or `action=release` over MCP; `dagu_read target=run` shows `hold` on a held step.

### dagu human-task complete

Complete a waiting human task in a root DAG run. The run may be local or distributed, but the command operates on the local Dagu data store.

```sh
dagu human-task complete [flags] <root-dag-name>
```

Flags:

- `--run-id/-r` — Root DAG-run ID containing the human task; required
- `--step` — Human task step ID; required and matched against `id`, not the display name
- `--input` — Form input in `key=value` form; repeatable and coerced using the form schema
- `--inputs-json` — Typed form input as one JSON object
- `--expected-iteration` — Fail unless the task is at this push-back iteration; `0` before the first push-back

`--input` and `--inputs-json` are mutually exclusive. Omit both for an acknowledgement-only task. The run can be running or waiting; one of an agent DAG must be waiting. A running run goes on with what the completion allows; a waiting one resumes automatically when a step can start or no other step is waiting, and otherwise keeps waiting. Human tasks cannot be used in sub-DAGs. A distributed run is re-queued, so its scheduler must be running. The command only supports the local context.

```sh
dagu human-task complete --run-id=run-1 --step=review --input environment=production deploy
dagu human-task complete --run-id=run-1 --step=review --inputs-json='{"environment":"production","notify":true}' deploy
```

### dagu human-task push-back

Send a waiting human task that declares `with.push_back` back to its rewind target with feedback. The rewind target and every step that depends on it, directly or transitively, run again, then the task opens again.

```sh
dagu human-task push-back [flags] <root-dag-name>
```

Flags:

- `--run-id/-r`: Root DAG-run ID containing the human task; required
- `--step`: Human task step ID; required and matched against `id`
- `--input`: Feedback in `key=value` form; repeatable and coerced using `with.push_back.form`
- `--inputs-json`: Typed feedback as one JSON object
- `--expected-iteration`: Fail unless the task is at this push-back iteration; `0` before the first push-back

Feedback is limited to 16 KiB as JSON. The push-back is stored before the run is queued. If queueing fails, run the same command again: until the task opens again, an identical repeat only retries the queue and prints `Human task <step> was already pushed back to <target>`. In a running run, a push-back is refused while a step that would run again is still running, or for a build step. After the task reopens, a repeat pushes it back again, so pass `--expected-iteration` when a command may be repeated. The command only supports the local context.

```sh
dagu human-task push-back --run-id=run-1 --step=review --input feedback="Add tests" --expected-iteration=0 deploy
```

### dagu chat

Read, answer, or end a waiting chat step (`with.chat: true`) or `ask_user` step of a local run. Local context only; no server needed.

```sh
dagu chat show --run-id=<run-id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
dagu chat send --run-id=<run-id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file> "<message>"
dagu chat end  --run-id=<run-id> [--sub-run-id=<id>] --step=<step> <dag-name-or-file>
```

- `<dag-name-or-file>` names the root DAG, also with `--sub-run-id`.
- `show` prints the stored, masked `user:` and `assistant:` messages, then the step's state: `Step <step> waits for a message.`, `The chat of step <step> has ended.`, or `Step <step> is <status>.`
- `send` and `end` accept and refuse what `POST …/messages` and `POST …/end-chat` do, and write the same audit entries. When the run resumes, they run it in the foreground until it waits again or finishes; `send` then prints the reply. A run that still runs other steps takes the action itself, and the command returns at once without the reply. A root run whose queue is configured, or that runs on a worker, is queued for resume instead. A resume that must run on a worker and cannot be queued, such as a sub-run's, is refused and leaves the step as it was.
- A library DAG file's run resumes in the library's stores. A resume of it that its queue would hold is refused, as `dagu retry` refuses it, and the step stays as it was: no scheduler reads library queues.
- A resumed run that fails makes the command exit non-zero after it prints the step's state.

### dagu dry

Dry-run a DAG without executing commands: `dagu dry [--params/-p] [--name/-N] [--no-reuse] [--format/-f text|json] <dag> [-- params...]`

`--format json` prints one JSON object on stdout, `{"checks":[...]}`, and omits the run summary. `text` is the default. A check does not change the exit status.

For a build DAG, `--no-reuse` previews the decisions with manifest reuse disabled. Dry-run still creates no locks, staging files, manifests, or run history.

### dagu test

Run workflow tests: `dagu test [--run <regexp>] [--timeout 5m] [--format/-f text|json|junit] [--keep] [--update] [-v] [<test file, DAG file, DAG name, or directory>...]`, or write a test file with `dagu test --init <dag file>` (below). With no argument, it runs every test file under the addressed namespace's DAG directory, and the test files beside the namespace's DAG files that run in place. Each test file runs in the namespace of the DAG it tests. A directory argument, or the DAGs directory with no argument, also loads each DAG file in it that no test file tests, as `go test ./...` builds packages without tests: one that fails to load prints `ERROR  <dag file>: DAG does not load` with its errors and exits 2, and one that loads is counted in the summary as `DAGs: 1 has no tests` (`untested_dags` in JSON). So CI needs only `dagu test workflows/`. The DAG files are the ones the server loads, found by DAG discovery with the `dag_discovery` settings: only the top of the directory unless `dag_discovery.recursive` is on, skipping `skip_directories`, `skills/`, `workspaces/`, nested namespaces, and each namespace's base config, so a Kubernetes manifest in `k8s/` is not checked by default. The child DAGs that those DAGs call (`dag.run`, `dag.enqueue`, `parallel`) by a fixed name are checked the same way wherever they lie, when the name resolves to a file from the caller's directory, so a broken `etl/daily.yaml` that a top-level DAG calls fails the run. A child named by a value reference, or one that resolves to no file, is left to the run and not checked. Test files are found at any depth, skipping directories whose names start with `.` and the `skills/` and `workspaces/` directories directly under the directory, without following symbolic links below it. A directory argument that selects nothing exits 2 with `<dir> has no test file or DAG file`, so a mistyped path fails. A DAG file runs the test files beside it: `dagu test release.yaml` runs `release.test.yaml` and `release.test.yml`, whichever exist, and exits 2 with `release.yaml has no test file; write one with: dagu test --init release.yaml` when neither does. An argument that is not an existing path is a DAG name, resolved as `dagu start` resolves it (`dagu test release` runs the test files of `release.yaml` in the DAGs directory); an existing path wins. Every flag applies to the selected test files as usual. `--run` selects cases by name (RE2, matches anywhere). `--format json` prints one JSON object, `{"cases":[...]}`, once every case has ended. `--format junit` prints one JUnit XML document instead, one `testsuite` per test file and one `testcase` per case, for CI systems that show test results. `--keep` keeps each case's temporary directory, with its logs and redirect files, and prints its path.

A test file sits beside its DAG and ends in `.test.yaml` or `.test.yml`: `release.test.yaml` tests `release.yaml`, or set `dag:` to another file. A file named that way is never a DAG, so never name a DAG `*.test.yaml`: the scheduler and server warn at startup about such a file that holds `steps` and no `cases`, and `dagu test` reports it as invalid, both suggesting a rename such as `smoke-test.yaml`. Each case runs the unchanged DAG through the real runner in a temporary directory, with step actions replaced by mocks. Every step whose action has side effects must be mocked, listed under `real`, or covered by `default_mock`; otherwise the case is invalid and nothing runs. Only `router.route`, `outputs.write`, `log.write`, and `noop` run for real unmocked. Retry and repeat intervals are not waited for, except by steps in `real`. A step or handler in `real` that starts a child run, such as `dag.run` or `parallel`, runs its child in the case. Without a `children` entry for the calling step, the child takes no mocks, so any step or source of it that a case would have to handle makes the case invalid. To mock or run chosen steps of a real child, give the case `children: {<calling step>: {mocks: {...}, real: [...]}}`, keyed by the calling step's name or id, or mock the parent step.

```yaml
# release.test.yaml
default_mock: {}          # covers deploy and any step added later
mocks:
  build:
    outputs:
      image_tag: v1.2.3   # a step that declares outputs gets all of them
cases:
  - name: a failed build stops the deploy
    mocks:
      build:
        results:          # one result per execution: attempt, retry, or repeat
          - exit_code: 1
    expect:
      status: failed
      steps:
        build: failed
        deploy:
          status: aborted
          attempts: 0
```

Start a test file with `default_mock: {}`, so a step added to the DAG later does not make every case invalid. It never runs anything real: each step with side effects succeeds with no stdout and each declared output as `""` (`null` for `type: json`), and side-effect-free steps run as usual. An invalid case still names each step that `{}` cannot handle, such as one whose precondition runs a command; mock that step under `mocks`. Otherwise mock explicitly only the steps whose results a case depends on, such as a failure or an output that decides a branch.

A mock also takes `stdout`, `stderr`, `precondition: met|not_met` for preconditions that run a command, `condition` per result for a command-check repeat condition, and `review: {decision: approve|reject, values: {...}}` for `human.task` and approval steps. A case can set `params`, `env`, `secrets` (needed only with a `real` step), `trigger`, `scheduled_at`, and `precondition` for DAG-level preconditions. Name a handler as `handler_on.failure`.

`expect` checks the run's `status` and `attempts` (DAG-level `retry_policy` retries count), and per step `status`, `attempts` (executions in every run attempt), `outputs`, and `stdout`/`stderr` with `contains` and `matches` (RE2) on the step's last execution. A text output matches a string exactly; a `type: json` output, or any expected value that is not a string, matches when each listed key matches, recursively, with arrays and scalars exact. `notifications: [{kind: mail_on.failure, to: [oncall@example.com]}]` compares the mail the run would have sent in any order (`kind`, optional `step` and `to`); `[]` asserts none.

`called_with` checks what a step's last execution was called with, as Dagu resolved it from params, upstream outputs, env, and secrets, for mocked and real steps alike. `run` is the resolved command or script text of a `run` step (list-form commands joined by line breaks), as in a real run: `${steps.<id>.outputs.<name>}`, `${params.<name>}`, and `${env.<name>}` resolve, while `$NAME` and `${NAME}` stay for the shell, except where Spec 006 has Dagu resolve them, such as inside a single-quoted span (`'{"t":"${TOKEN}"}'`). A string matches exactly, or use `contains`/`matches`. `with` holds the resolved inputs of an `action` step as written under `with` (for a custom action, the inputs passed to it): listed keys only, by the output rule, against the input's text read as JSON, so a map checks fields of a JSON string such as a request `body`. `env` checks listed variables by exact text; it holds the DAG's and the step's `env`, secrets, and only the host variables Dagu passes to steps (its fixed allowlist, such as `PATH` and `HOME`, plus `env_passthrough` and `env_passthrough_prefixes`), so another host variable is not set. A secret compares as its placeholder `<secret:NAME>` when no step is real, and the report masks it. The report also masks host values (below). A step with no execution fails it (`step deploy called_with: expected a call, got none`); `run` on an action step, `with` on a `run` step, or `called_with` on a `human.task`, `foreach`, or `nodes` step makes the case invalid.

```yaml
    expect:
      steps:
        deploy:
          called_with:
            run: ./deploy.sh "v1.2.3"   # ${steps.build.outputs.image_tag} resolved
            env:
              IMAGE_TAG: v1.2.3
        notify:
          called_with:
            with:
              channel: "#releases"
```

Check only what each case is about, so the test survives unrelated edits. Use `run: {contains: 2026-02-28}` or `matches` instead of a whole `run` string unless the whole command is the contract (`contains: prod` also passes `./deploy.sh preprod`). Check one field of a JSON input with a map, such as `body: {total: 200}`. Assert `stdout`, `stderr`, and `outputs` on steps that run for real: on a mocked step they hold only what the mock supplied, so they test nothing.

The report prints one line per case, `PASS   <file>: <case>  0.21s`, `FAIL   ...`, or `ERROR  <file>: <case>` for an invalid case, with every failed assertion and every unhandled source of an invalid case as a sentence under it, such as `Step "deploy": expected status skipped, got aborted.` or `Step "migrate" runs a command but has no mock.` An invalid case ends with `Add this to the case:`, the `params`, `precondition`, and `mocks` that handle every listed source, and `Add this to the test file:` for missing `secrets` (`fix` and `file_fix` in JSON); paste them into the case and the test file. With `-v` (`--verbose`), each case that ran also lists the steps that took the default mock, the waits approved automatically, and the notifications the run would have sent (`default_mocked`, `auto_approved`, and `notifications` in JSON, always). The report ends with `Cases: 2 passed, 1 failed, 1 error`, then `Test files: ...` and `DAGs: 1 does not load, 2 have no tests` when they apply. Exit status: 0 all passed, 1 a case failed, 2 a file or case is invalid.

Start a test file with `dagu test --init [--timeout 5m] <dag file>`: it writes `<name>.test.yaml` (or `.test.yml`) beside the DAG, with `default_mock: {}`, mocks only for the sources the default mock cannot handle (such as a step precondition that runs a command, a command-check repeat condition, a continuous side-effect-free step, or a wait that needs values), the params the fix would print, and one case, `initial`, whose `expect` holds the run status, each step's and handler's status (with `attempts` when above 1), and any notifications of a run with those mocks, then prints the file's path. It never replaces a test file, and exits 2 for a test file, a non-DAG argument, more than one argument, or `--update`, `--run`, `--keep`, or `--format json` or `junit`. When the case is still invalid (such as a form value marked `# replace with a value the form accepts`) or its run does not finish, the file expects `status: succeeded`, which no run observed, the case's report follows the path, and the exit status is 2 or 1. Edit the written case into the scenarios you want to test.

After a change in behavior, `dagu test --update [<test file, DAG file, DAG name, or directory>...]` runs the selected cases (`--run`, `--timeout`, `--keep`, and `--format` apply) and rewrites each `expect` from its run; review the result as a diff. An asserted `status`, `attempts`, output value (only the listed keys of an object), `notifications` list, or `called_with` value (a `run` string, listed `with` keys, listed `env` names) that does not hold takes the run's value, and a step or handler without an assertion gains its status (with `attempts` when above 1) after the last step entry; `called_with` is never added. It never removes an assertion: `stdout`/`stderr` and `called_with.run` `contains` and `matches` stay as written and still fail, as do an output the step did not publish and a `called_with` input or variable the call lacked. It also keeps values from the host out, as best effort by value: a part that a shell-style operator takes from a host value, such as `${HOST_TOKEN#Bearer }`, is not matched, so keep credentials in DAG `secrets` and pin other values under the case's `env`. A host value is the value of a variable the run read from the host, such as `HOST_TOKEN` in a DAG `env` entry `TOKEN: ${HOST_TOKEN}`, or one that `env_passthrough` or `env_passthrough_prefixes` passes to steps; the variables Dagu always passes (`PATH`, `HOME`, `DAGU_*`, `DAG_*`, `LC_*`, `KUBERNETES_*`, and the rest of its allowlist) are not. Each string and number in a JSON host value counts too, in every text a number takes (`7.36491e5` also as `736491`), so a member taken by a JSON path or by an object's listed keys stays out; a host value or part shorter than 4 characters, such as `us` or `482`, counts only where a value or member equals it, not inside text such as `us-east-1`, and booleans do not count. Only the listed keys of an object that hold a host value stay; its other changed keys are written. An output, `run`, `with` input, or variable whose run value holds a host value stays as written, as do `notifications` whose sent recipients hold one, and so does a `called_with` variable the step takes straight from the host, `HOME` included. Each still fails, with host values masked as `*******` in failed output and `called_with` values in the text and JSON reports, and gets a line such as `Step "deploy" variable "TOKEN" kept as written because it holds the value of host variable HOST_TOKEN; set TOKEN under env.` (`update_kept` in JSON, with `step`, `field`, `variables`, and `env`). Set the named variables under the case's `env` to pin them (a variable Dagu always passes, such as `PATH`, is named only when its own value is the host value); an entry built from another, such as `AUTH: Bearer ${TOKEN}`, keeps the value it resolved at load, so the line names it too. Only the changed text is rewritten, so comments and other cases stay. Invalid cases, runs that do not finish, cases written in flow style, and cases that use YAML anchors, aliases, or merge keys keep their `expect`; a flow-style `expect` or list inside a block case is fine. Each rewrite is read back first, and a case whose new text would not read back as the run's facts keeps its `expect` too. Each case's report ends with `Expect updated.`, `Expect unchanged.`, or `Expect kept because <reason>.` (`update` in JSON), and the exit status is that of the rewritten cases. One exception: a test file edited while its cases ran is left unwritten, the other files still run, and the command exits 1 (2 when a case or file is invalid) with an error naming that file, even when its rewritten cases would pass.

`dagu schema test` prints the JSON Schema of test files. Save it with `dagu schema test > workflow-test.schema.json` and map it to `*.test.yaml` and `*.test.yml` in an editor's YAML schema settings to validate and complete test files.

### dagu validate

Validate DAG YAML without executing, for local checks: `dagu validate <DAG file, DAG name, or directory>...`. A directory selects its DAG files by DAG discovery, as the server does: `.yaml` and `.yml` files other than test files (`*.test.yaml`, `*.test.yml`) and the namespace's base config, only at the top unless `dag_discovery.recursive` is on. It then also validates the child DAG files that those call by a fixed name that resolves to a file, wherever they lie; other children are left to the run. A file argument is validated wherever it lies, without its children. A test file argument exits 2 and validates nothing. Every file is validated even after one fails, and each finding prints one line with its file: `ERROR  <file>: <error>` for each error, such as `Step "backup": unknown field "depnds". Did you mean "depends"?`, and `WARN   <file>: <warning>` for each warning, such as `Step "fetch": command is deprecated. Use run.` A step that reads a file beside the DAG with a plain path, such as `run: ./scripts/load.sh`, warns `Step "load": scripts/load.sh is not in the folder of the run. It is beside the DAG.` and `Write "$DAG_DIR/scripts/load.sh".`, unless the step or its DAG has a `working_dir`; the error of such a failed step ends with the same hint. A DAG that uses `DAG_DIR` and has no `dependencies` warns with the error of its run when it runs on a worker, or when a sandboxed step without a `working_dir` reads it, as every step does when the root of the DAG names it; there, the hint also names `dependencies`. The exit status is 1 when any file is invalid, or 2 when the arguments are, such as a directory with no DAG file. A valid DAG prints nothing, or only its warnings; `-v` adds `NOTE` lines such as `build -> deploy is inferred from steps[1].run.`, and `--show-unresolved` adds the references that only a run can resolve. With more than one file validated, the last line counts them, such as `DAGs: 3 valid, 1 invalid, 1 with warnings`. A directory argument that is `paths.a2a_dir` (default `<dags_dir>/a2a`), or a file directly in it, validates A2A publishing files instead of DAGs: strict YAML with `dag`, `name`, `description`, `tags`, `text_param`, `text_output`, `retired`, and `stream_progress`; a file name that is a valid agent ID (`^[A-Za-z0-9_-]+$`, at most 64 characters, `.yaml`); a DAG that exists and is valid; a `text_param` that names one of its parameters; a `text_output` that names its only output, which is a string; and no other file that publishes the same DAG, retired ones included. A file directly in that directory that is not a `.yaml` publishing file, such as `notes.txt`, is an argument error: the command exits 2 and validates and reports nothing, including any valid publishing file named alongside it. A file directly in that directory is checked as a publishing file even when its name ends in `.test.yaml`, so the test-file refusal (exit 2) does not apply to it. Example, with the default directory: `dagu validate <dags_dir>/a2a`. In CI, `dagu test workflows/` already checks every DAG, with or without a test file.

### dagu status

Show DAG run status: `dagu status <dag-name> [--run-id/-r <id>] [--sub-run-id/-s <id>] [--recursive-output]`

- `--recursive-output` — Expand sub-DAG runs in the status tree, showing each child's steps and output inline, for local and remote contexts. Up to 5 levels, 20 failed and 30 other sub-runs are expanded, failed ones first; the rest keep their reference line and a notice counts them, with the `dagu status --sub-run-id` command to inspect one

### dagu history

Show DAG run history.

```sh
dagu history [dag-name]
```

Flags:

- `--from` — Start date/time in UTC (format: `2006-01-02` or `2006-01-02T15:04:05Z`)
- `--to` — End date/time in UTC (same formats as `--from`)
- `--last` — Relative time period (e.g. `7d`, `24h`, `1w`). Cannot combine with `--from`/`--to`
- `--status` — Filter by status: `running`, `succeeded`, `failed`, `aborted`, `queued`, `waiting`, `rejected`, `not_started`, `partially_succeeded`
- `--run-id` — Filter by run ID (partial match supported)
- `--labels` — Filter by labels, comma-separated with AND logic: `key`, `key=value`, globs with `*` and `?`, and `!` to negate any term (e.g., `env=prod,!canary`). An invalid term is an error
- `--tags` — Deprecated alias for `--labels`
- `--format/-f` — Output format: `table` (default), `json`, `csv`
- `--limit/-l` — Max results (default 100, max 1000)

Default: shows runs from the last 30 days, newest first.

### dagu ls

List DAG definitions.

This command is local-only. If a remote CLI context is selected, use `--context local`.

```sh
dagu ls [flags] [pattern]
```

Flags:

- `--next/-n` — Show next scheduled run time
- `--local-time` — Show next scheduled run time in the configured timezone instead of UTC (with `--next`)
- `--last/-l` — Show last run status and time
- `--history/-H` — Show a compact recent-history summary
- `--sort-last/-t` — Sort by last run time, newest first
- `--reverse/-r` — Reverse sort order

### dagu rm

Remove DAG run history and/or the DAG YAML definition. At least one of `--history` or `--definition` is required. Active runs are never deleted from history; definition deletion is refused while the DAG has alive processes. With `--definition`, identify the DAG by filename, stem, or configured path. Deleting all history (no `--older-than`) also clears the browser and computer replay caches of the DAG on this host.

```sh
dagu rm [--history|-H] [--definition|-d] [-t <duration>] [-f] [--dry-run] <dag>
```

Flags:

- `--history/-H` — Delete run history
- `--definition/-d` — Delete the DAG YAML definition
- `--older-than/-t` — With `--history`: delete runs older than a duration (e.g. `10d`, `24h`, `1w`). Omitted = delete all history
- `--force/-f` — Skip confirmation prompt
- `--dry-run` — Preview deletions without removing history or the definition

### dagu browser cache clear

Clear the recorded `act` operations that browser steps replay, so the next run asks the model again. Use it after a site changes its layout. Without `--step`, every step of the DAG is cleared. The cache lives on the host that ran the step; in distributed mode, run it on the worker. REST: `DELETE /api/v1/dags/{fileName}/browser-cache[?step=<id>]`.

```sh
dagu browser cache clear <dag> [--step <id>]
```

### dagu browser session

Work a site in a browser kept open between commands, then turn what worked into a `browser.run` step. Each `do` runs one operation, read from stdin in the form of a `with.do` item, exactly as a step would, and reports what it did, the actions an act performed, what an extract read, and the page next with its outline. `describe` outlines the page without a model: fields with their labels (a field the page labels only by the cell before it in a table row takes that cell's text, numbered in order when fields of one kind share the cell, else its `name` or `id` attribute), selects with their options, file inputs, buttons, links with their addresses, tables and lists, each element with an ID that `do` can act on without a model: `{"click": ID}`, `{"type": {"into": ID, "text": TEXT}}`, `{"select": {"in": ID, "option": OPTION}}`, kept as the act a step writes, and `{"upload": {"into": ID, "files": PATHS}}`, kept as the upload into that element in words, each with its recording. An upload's relative paths are under the current directory, and the exported step uploads the same files until you point `files` at what each run uploads. `export` builds the step from the operations that succeeded and writes their act and upload recordings to the step's replay cache, so its first run on this host replays them without a model request. Variable values go on stdin under `variables`; `{"env": NAME}` is read from the environment on every command and masked, a plain string serves one command. Every command prints one JSON object; a failure prints `{"error": {"code", "message"}}` and exits 1. When the site refused the page, with a bot check or a 403 or 429, `open`, `do`, and `describe` report `refused: {host, status, bot_check, message}`, and the error of an operation that failed on it ends with the message. A session closes its browser when idle past `--idle-timeout` (default `30m`); its history can be exported for a day after. `close --keep` ends it the same way at once, freeing its profile for a step. A `--profile` belongs to the namespace that `--namespace` names, so sign in with the namespace of the DAGs that use it, library DAGs included.

```sh
dagu browser session open [URL] [--provider P --model M | --llm '<llm block>'] [--profile N] [--namespace NS] [--headed] [--viewport WxH] [--allowed-domain D]... [--idle-timeout 30m]
echo '{"act": "Click Sign in"}' | dagu browser session do <id>
echo '{"click": "0-131"}' | dagu browser session do <id>
echo '{"upload": {"into": "0-57", "files": "/path/to/invoice.pdf"}}' | dagu browser session do <id>
dagu browser session describe <id> [--find TEXT] [--format text] [--screenshot NAME]
dagu browser session export <id> --dag <name|file> --step <id> [--skip N]... [--dry-run] [--close] [--format yaml]
dagu browser session close <id> [--force] [--keep]
dagu browser session list
```

### dagu computer check

Check that computer steps can capture the screen and send input in the current session. Run it as the user and in the session of the worker that runs computer steps. On macOS it also asks macOS to show the Screen Recording and Accessibility prompts for missing permissions. Exits nonzero and lists the problems when the desktop cannot be automated. `--format json` prints `{os, width, height, ready, problems}`, each problem with a `code` (such as `screen_recording`, `accessibility`, `screen_locked`, or `session_disconnected` for a Remote Desktop or child session whose client has gone) and a `message`.

```sh
dagu computer check [--format json]
```

### dagu computer elements

List the accessible elements of the window in front on macOS (with the Accessibility permission) or 64-bit Windows: each with `role`, `name`, `id`, `value`, `placeholder` (the hint an empty field shows, on macOS), `label`, `bounds` in display pixels, `window`, and `path` from the window down. `--at-pointer` reports the element under the pointer after `--after`; `--watch` reports it whenever it changes, one JSON object per line, until stdin closes; `--match` reports the elements a selector matches and succeeds only on exactly one, with `-` reading the selector from stdin. A selector is JSON with `role` and `name`, `id`, or `near` (`{label, side}`), optionally `app`, `window`, `in`, and `nth`; names take `*`. `--format json` prints one object; a failure prints `{"error": {"code", "message"}}` and exits 1, with `invalid_input`, `unsupported`, `load_failed`, `no_elements`, `not_found`, `ambiguous`, `failed`, or a `check` problem code.

```sh
dagu computer elements [--format json] [--limit N] [--at-pointer [--after 3s] | --watch | --match '<selector JSON>' | --match -]
```

### dagu computer watch

Watch the windows a running computer step works in, on the host that runs it, as the same user and in the same session. It shows only the windows of the step's applications, also behind other windows, and sends no input. Each change is one JSON line: `width`, `height`, `pointerX`, `pointerY` in display pixels, and `image`, a base64 JPEG absent when only the pointer moved. It ends when the step ends or pauses, or when stdin closes, and exits nonzero when the step works in no application at the start.

```sh
dagu computer watch <dag-run-id> <step-name> [--width N]
```

### dagu computer cache clear

Clear the recorded `act` operations that computer steps replay, so the next run asks the model again. Without `--step`, every step of the DAG is cleared. The cache lives on the host that ran the step; in distributed mode, run it on the worker.

```sh
dagu computer cache clear <dag> [--step <id> [--op <position>]]
```

### dagu computer cache show

Show what a DAG's computer steps recorded on this host in the form a step pins it, to review and write into the step's `recorded` or `fields` so every device of that system runs it with no model. Without `--step`, every step is shown; `--op` keeps one task, counted from 1. A task recorded under several instructions or parameters shows each, newest first. An act with an action that has no pinned form, such as a drag, a click where no element could be read, or one near an element's edge, lists each such action and why instead of steps. An act whose actions never used a variable its task names, as one recorded where a field already showed the value, says so in a comment above its steps, since pinned they leave that field as each run finds it; one recorded by an older version, which did not note them, says to check its steps. `--format json` prints `{operations}`, each with `step`, `op`, `kind`, `system`, `saved_at`, `assumes` (those variables), `assumes_unknown` (recorded before they were noted), and `recorded`, `fields`, or `unpinnable` (`turn`, `action`, `code`, `reason`).

```sh
dagu computer cache show <dag> [--step <id> [--op <position>]] [--format json]
```

### dagu sandbox

Check this host for sandboxes (beta), list, open, stop, and delete its named sandboxes, and list and delete the images and agent CLIs that they use. Each command acts on the host that it runs on; for a run on a worker, run it on the worker's host. `references/sandbox.md` describes the field `sandbox`.

```sh
dagu sandbox check
dagu sandbox ls [--json]
dagu sandbox shell <name> [--image <image>] [-- <command>...]
dagu sandbox stop <name>
dagu sandbox rm <name>
dagu sandbox sign-in [<cli>]
dagu sandbox sign-out <cli>
dagu sandbox cache ls [--json]
dagu sandbox cache rm <id>... | --unused
```

- `check` — Says whether this host can run a sandbox. If not, it lists what the host lacks, with the commands that add it, and exits 1. Where Dagu never runs a sandbox, as in a container or on Windows, the help offers `check` alone
- `ls` — The named sandboxes, with state, image, size, and last use. `--json` adds the image digest, whether a person opened a shell in each, and the steps that use it now
- `shell` — Runs the shell of root, or the command, in the sandbox, and exits with its exit code. Without a sandbox of the name, it makes one from `--image` or the default image. `dagu sandbox shell dev -- copilot` signs in a CLI that `sign-in` does not, for the steps that use `dev`
- `stop`, `rm` — Stop a sandbox and keep its files, or delete it with its files and sign-ins. Each fails, and changes nothing, while a step or a shell uses the sandbox or waits for it
- `sign-in` — Signs Claude Code or Codex in for the agent steps of the namespace that run it in a sandbox on this host without a model connection or a credential of their own. It runs the CLI in a sandbox of its own, which it deletes after: open the link that the CLI shows in any browser. Dagu keeps the credential alone, and every agent that uses it can read it and use it. Without a CLI, lists the CLIs and whether each is signed in
- `sign-out` — Deletes the credential of the CLI for the namespace on this host
- `cache ls` — The images and agent CLIs that this host keeps for the sandboxes of all namespaces, with the start of the ID, names (`node:26`, `claude 2.1.0`), size, last use, and the sandboxes that need each image. `--json` prints `id`, `kind` (`image` or `cli`), `names`, `size`, `lastUsed`, and `neededBy` (`namespace`, and `name` for a named sandbox)
- `cache rm` — Deletes each item by its ID or a start of it that no other ID has, or with `--unused` each that nothing needs, and prints the space freed. It never deletes an image that a sandbox needs, also a stopped one, nor an agent CLI that a step or a shell uses. It deletes what it can, prints why for each other ID, and then exits 1. `--unused` also removes what downloads and deletions that were stopped left on the disk. Dagu downloads a deleted item again when a sandbox needs it, and a tag can then give a newer image. Neither `cache` command takes `--namespace`

### dagu xlsx inspect

Describe every sheet of an `.xlsx` workbook: used range, detected data block, header row, column names and types, a profile of each column, row count, tables, and a few typed sample rows, plus the workbook's named ranges and date system. Types and the profile cover every data row up to 5000: filled and blank counts, distinct count, the values when a few repeat, min and max of number and date columns, and the cells that do not read as the column's type. The text format shows them after each column, as in `状態 (string: 済, 未; 40 blank), 数量 (number; 1..250; 1 odd: D300 "未定")`. It reads the file directly, needs no configuration or engine, and creates no run. `--sheet` describes one sheet only and `--rows` sets the sample size. A hidden sheet is marked `(hidden)` and rows hidden by a filter or by hand are counted, as in `300 rows, 12 hidden`. A protected workbook takes its password from `DAGU_XLSX_PASSWORD`, which keeps it out of the process list; `--password` is a convenience that wins when both are set. `--format json` prints one object: `path`, `date_system`, `sheets` (each with `name`, `hidden`, `used_range`, `range`, `header_row`, `headers`, `types`, `row_count`, `hidden_rows`, `columns`, `profile_truncated`, `tables`, `sample`), `named_ranges`, and `warnings`.

```sh
dagu xlsx inspect <path> [--sheet <name>] [--rows <n>] [--password <password>] [--format json]
```

### dagu xlsx read

Print the typed rows of a sheet the way `xlsx.read` publishes them: numbers stay numbers, dates become ISO 8601 text, text keeps its leading zeros, and each row carries `_row`. The flags mirror the action's fields: `--sheet`, `--range`, `--header` (`true`, `false`, a row number, or `3,4`), `--columns` (comma-separated, with `name:alias` renames), `--types` (`name:type` pairs such as `Amount:number,Due:date`, or a JSON object; Japanese forms such as `１２３,４５６` and `令和8年10月3日` convert as under the action's `types`), `--on-type-error` (`fail`, `warn` to read the cell as null, or `keep` to keep it as read; both warn), `--max-rows`, `--skip-hidden` (leave out rows hidden by a filter or by hand), and `--password` (a protected workbook; prefer `DAGU_XLSX_PASSWORD`, which keeps it out of the process list, and the flag wins when both are set). The text format is tab-separated, with tabs, line breaks, and backslashes inside a cell escaped as `\t`, `\n`, `\r`, and `\\` so one cell stays in one column; `--format json` prints `rows`, `count`, `headers`, `sheet`, `range`, `warnings`, and `truncated`.

```sh
dagu xlsx read <path> [--sheet <name>] [--range A2:F] [--header false] [--columns "a,b:c"] [--types "a:number"] [--on-type-error keep] [--max-rows <n>] [--skip-hidden] [--password <password>] [--format json]
```

### dagu ps

List runs on this host whose process has a fresh heartbeat: every namespace's runs and the library DAG runs each namespace started, whatever the current directory. `--namespace` or `DAGU_NAMESPACE` narrows it to that namespace and its library runs; an empty list then reads `No running processes in namespace <name>`.

```sh
dagu ps [-d <dag-name>] [-r <run-id>] [--format/-f table|json]
```

`-r`/`--run-id` accepts a partial run ID and matches accordingly. The table has `NAMESPACE`, `DAG`, `RUN_ID`, `ATTEMPT`, `STARTED` (UTC), `GROUP`, and `FRESH`; a library DAG's run reads `<DAG> (library)`. JSON is a list, empty when nothing runs; each item carries `namespace`, and `library: true` for a library run.

### dagu cleanup

Remove old DAG run history. Active runs are never deleted.

Deprecated: prefer `dagu rm --history`.

```sh
dagu cleanup <dag-name> [--retention-days <n>] [--dry-run] [--yes/-y]
```

### dagu prune-artifacts

Remove artifact directories and index records that no surviving DAG run points to. Orphans appear when a run record is deleted by a route other than `dagu rm`, or when the artifact root moved. Only the artifact layout is examined: `<root>/YYYY/MM/DD/<run>` directories with their index records, and pre-date `<root>/<dag>/dag-run_<ts>_<id>` directories. Liveness is decided by name: an entry is removed only when no surviving run of any namespace could still claim it, and only when it is older than `--older-than`. A minimum age of 1h is always enforced because a run's artifact directory exists before its record does. Without `--yes`, the command reports how many entries it found before asking to delete them.

```sh
dagu prune-artifacts [--older-than|-t <duration>] [--root <dir>] [--dry-run] [--yes/-y]
```

Flags:

- `--older-than/-t` — Only remove entries older than a duration (e.g. `10d`, `24h`, `1w`). Default `24h`; a minimum of 1h is enforced
- `--root` — Artifact root to prune (default: configured `paths.artifact_dir`). Pass a previous artifacts directory (e.g. `<old data_dir>/artifacts`) or a DAG's `artifacts.dir`. A root that holds the run history or the log directory is refused
- `--dry-run` — Preview removals without deleting
- `--yes/-y` — Skip confirmation prompt

### dagu schema

Show JSON schema documentation. Use a dot-separated path to drill into nested sections.

```sh
dagu schema <dag|config|calendar|test> [path]
```

Examples:

- `dagu schema dag`: All DAG root-level fields
- `dagu schema dag steps`: Step definition structure
- `dagu schema dag steps.container`: Container configuration
- `dagu schema dag steps.retry_policy`: Retry policy fields
- `dagu schema dag steps.harness`: Harness step configuration
- `dagu schema dag handler_on`: Lifecycle event hooks
- `dagu schema config`: All config root-level fields
- `dagu schema config auth`: Authentication configuration
- `dagu schema test`: All workflow test file root-level fields
- `dagu schema test cases.expect`: Assertions of a test case

### dagu config

Show resolved configuration paths.

```sh
dagu config
```

### dagu nodes

Work with nodes: the hosts of node inventories, named lists of SSH hosts with labels stored as JSON records, and the workers that set `worker.id` (Spec 088). Every subcommand also runs against a remote context (`--context`), through the server's API, with the same output; `add` and `test` then connect from the server, and a remote `add` needs a `--key` path the server can read: absolute, or starting with `~` or `$`.

```sh
dagu nodes list [--labels <selector>] [--inventory <name|id>] [--format/-f table|json]
dagu nodes show <name> [--format/-f table|json]
dagu nodes add <name> --host <host> [--inventory <name|id>] [--port N] [--user U] [--key <path>|--key-secret <ref>] [--password-secret <ref>] [--passphrase-secret <ref>] [--bastion <node>] [--labels a,b] [--description <text>] [--no-test]
dagu nodes remove <name>
dagu nodes forget <name>
dagu nodes test [<name>...] [--labels <selector>]
dagu nodes import <file> [--replace] [--dry-run]
dagu nodes export [--inventory <name|id>]
```

- `list` — Nodes the selector matches, in name order, with each inventory's defaults applied; every node without `--labels`. The selector takes the terms of `dagu history --labels`. The table's `KIND` is `ssh` or `worker`. Disabled nodes are listed with status `disabled`. Worker nodes have inventory `-` and status `online` or `offline`, and are left out with `--inventory`; JSON gives them `kind`, `host`, `labels`, `online`, and `last_seen_at`. A worker whose ID names an inventory node is not a node, and `list` says so on stderr
- `show` — One node with its inventory, labels, and connection settings. The name is compared without case
- `add` — Adds a new node; a name the inventory already holds is refused, before any test. It first tests the connection (host key, authentication, `true`); when the host key is unknown it shows the fingerprint and asks, then tests again with that key accepted and saves the node and trusts the key only if that test passes. A node whose test fails is not added unless `--no-test`. `--inventory` may be left out when there is one inventory
- `remove` — Removes a node. Removing, renaming, or adding a node forgets the host key trusted for that name, so the next host of that name is trusted again
- `forget` — Forgets an offline worker node until its worker connects again; refused while the worker is online and for an inventory node. Remotely it needs the admin role
- `test` — Tests the named nodes, the nodes `--labels` selects, or every node: host key, authentication, `true`, printing each result as it ends. It lists unknown keys and asks once before it trusts them, and lists changed keys with the trusted and presented fingerprints and asks again before it replaces them. It then tests again the nodes a trusted key stopped. Fails when any node fails its last test. A key that differs only from the node's `host_key` is not offered; fix `host_key` in the inventory
- `import` — Reads a JSON array of inventories. A new name is created; an existing name is refused unless `--replace`, which replaces it and keeps its ID. When any inventory breaks a rule, nothing is stored and every broken rule is listed. `--dry-run` only checks. A record that sets `id` is refused
- `export` — Prints inventories as a JSON array without IDs, which `import` reads back unchanged
- `--host`, and `host` in an imported record — A DNS name, an IPv4 address, an IPv6 address without a zone, or `vsock/<CID>`: an AF_VSOCK context ID in decimal, the form `systemd-ssh-proxy` takes, dialed at `--port` with no TCP network. A vsock node is reached from a Linux host only, and one with a bastion, its own or the inventory's default, is refused when it is added or imported; it may be another node's bastion
- `--inventory` — Names an inventory by ID, or by name compared without case
- Credentials appear as `{"secret": <ref>}` or `{"file": <path>}`, never as values; `password` and `passphrase` take only secret refs

### dagu connection

While the server sets `experimental_connections: false`, every subcommand fails, saying the server does not serve connections.

Add and manage connections: named OAuth sign-ins, such as a Google Workspace account, any OAuth 2.0 server, or any remote MCP server, that a namespace's DAGs name from `mcp.call`, and, for `mcp` connections only, from `mcp_servers` of AI steps (Spec 107), model connections, which hold a model provider's API key (Spec 093), and identity connections, which hold the settings of a target that trusts the server's workload identity and no secret (Spec 116). `connections` is an alias. Every subcommand calls the server's REST API: a remote context's server, or, with the local context, the server this host's configuration describes (`localhost` when it binds every address), which must be running; with builtin auth, the local context has no API key, so use a remote context, which acts in the namespace on its server that `--namespace` or `DAGU_NAMESPACE` names, else in `default`. No command prints a client secret, API key, refresh token, or access token.

```sh
dagu connection providers
dagu connection add google [<name>] --services gmail,calendar:write [--agent] [--app <id|name> | --client-file <file>] [--no-browser] [--namespace <name>]
dagu connection add oauth2 [<name>] --scopes a,b --bound-host <host> [--bound-host <host>] [--grant authorization_code|client_credentials | --device-code] [--app <id|name> | --token-url <url> [--authorize-url <url>] [--revoke-url <url>] [--device-url <url>] --client-id <id> [--client-secret-stdin] [--client-type web|desktop] [--no-pkce] [--token-auth basic|post] [--auth-param <key>=<value>]...] [--no-browser] [--namespace <name>]
dagu connection add mcp [<name>] --url <url> [--app <id|name> | --client cimd|dcr] [--scopes a,b] [--no-browser] [--namespace <name>]
dagu connection add model [<name>] --preset <preset> [--base-url <protocol>=<url>]... [--auth <protocol>=x-api-key|bearer]... [--allowed-model <id>]... [--key-stdin | --no-key] [--namespace <name>]
dagu connection add aws [<name>] --role-arn <arn> [--region <region>] [--scope dag|namespace|server] [--audience <aud>] [--namespace <name>]
dagu connection add gcp [<name>] --pool-provider <provider> [--service-account <email>] [--gcp-project <project>] [--scope dag|namespace|server] [--audience <aud>] [--namespace <name>]
dagu connection add azure [<name>] --tenant-id <tenant> --client-id <id> [--authority-host <url>] [--scope dag|namespace|server] [--audience <aud>] [--namespace <name>]
dagu connection add vault [<name>] --address <url> --role <role> --audience <aud> [--mount <path>] [--vault-namespace <namespace>] [--ca-cert <file>] [--scope dag|namespace|server] [--namespace <name>]
dagu connection add oidc [<name>] --audience <aud> [--scope dag|namespace|server] [--namespace <name>]
dagu connection import <name> --app <id|name> --scopes a,b --bound-host <host> [--bound-host <host>] [--device-code] [--refresh-token-stdin] [--namespace <name>]
dagu connection list [--namespace <name>]
dagu connection show <name> [--namespace <name>]
dagu connection reconnect <name> [--no-browser] [--namespace <name>]
dagu connection rotate <name> [--key-stdin] [--namespace <name>]
dagu connection test <name> [--namespace <name>]
dagu connection update <name> [--<setting> <value>]... [--namespace <name>]
dagu connection remove <name> [--yes/-y] [--namespace <name>]
dagu connection tools <name> [--server <service>] [--json] [--namespace <name>]
dagu connection call <name> --tool <tool> [--server <service>] [--args <json>] [--yes/-y] [--namespace <name>]
dagu connection apps list
dagu connection apps remove <id|name>
```

- `providers` — The providers the server connects, with their services, whether each has an MCP server, the APIs to enable, and setup pages; and the redirect modes the server offers, in the order they are picked, each with its client type and the redirect URI to register. `Public URL: none` means the server callback needs `public_url`
- `list` — The namespace's connections: name, provider, account (`-` before a sign-in), status (`pending`, `connected`, `needs_reconnect`, or `broken`), and services as `--services` takes them; model connections follow in a table of their own with preset, status, protocols as `protocol=origin`, allowed models (the first three and a count of the rest), and whether and when the key was set
- `show` — One connection: namespace, provider, app (its name when the caller may read apps, else its ID), status with its reason, account, services, extra scopes and bound hosts, granted scopes, last refresh, refresh token expiry, and token export. A service whose scopes were not granted names them and the `reconnect` command that grants them. A model connection shows its preset, each protocol's origin and auth form, allowed models, and when its key was set, never the key, and names `rotate` when the provider rejected the key
- `tools` — The MCP tools of each service, or of the one `--server` names, from the server's tool catalog, relisted when older than 10 minutes: name, `read-only` or `writes` from the tool's `readOnlyHint`, and the description's first line. Control characters in a tool's text are dropped, and tabs become spaces. A listing that takes longer than the server's 60-second answer goes on in the server, so running the command again shortly reads it. `--json` prints the server's response as sent, with each input schema. Fails when a service's tools could not be listed
- `call` — Calls one MCP tool, as an `mcp.call` step with `connection` and `server` does, and prints the step's output as JSON with every control character escaped; `--server` is left out for an `mcp` connection, and `--args` takes a JSON object. A tool the catalog does not mark read-only is called only after a yes, or with `--yes`. When the MCP server asks to confirm the action, its form is shown on a terminal and the answer sent; a choice is picked by its number, several by comma-separated numbers, and a string may be typed as a JSON string, such as `""`. Ctrl-C or the end of the input cancels the form. Without a terminal each form is declined and the command fails with `confirmation_required`. `--yes` never answers the server's form. The server holds a waiting call for at most 10 minutes from its start, and only the server that took the call can answer it. A tool that sends no output or form within 50 seconds fails with `timeout`; an output over 128 KiB, or responses over 192 KiB, fail with `too_large`. A server takes 8 calls at once, 4 per user. Needs developer in the namespace. Fails when the call or the tool reports an error
- `apps list` — The OAuth apps, without secrets: ID, name, provider, client type, agent flag, status, and client ID
- `apps remove` — Removes an app by ID or by name, which must be unique; an app that a connection uses is refused. Needs admin

- `add google` — Creates the connection on an OAuth app and signs in its account. `--app` names an app an admin registered; `--client-file` registers Google's client JSON as a new app named after the connection, which needs admin. Without either, it uses the one Google app whose agent flag matches `--agent`, or asks. `--agent` is for AI agents through `mcp.call`: Google requires a separate client with its agent setting. Without a name or `--services` it asks on a terminal, and fails without one. When the sign-in fails after `--client-file` registered an app, the app stays with the pending connection, and the error names the `apps remove` command that removes it once the connection is gone
- `add oauth2` — Creates a connection to any OAuth 2.0 server. `--scopes` and `--bound-host` are required: Dagu sends the token only over HTTPS to a bound host (`hostname` or `host:port`); a script given an exported token can send it anywhere. `--scopes` separates scopes with commas or spaces, such as `--scopes "openid offline_access"`, and repeats, as it does for `add mcp` and `import`; empty and repeated scopes are dropped. `--app` names an `oauth2` app an admin registered; otherwise the endpoint and client flags register one named after the connection, which needs admin. Every URL is HTTPS, or plain HTTP to a loopback address. The client secret comes from the first line of stdin with `--client-secret-stdin`, or is asked for without echo on a terminal; without one the client is public. With `--client-secret-stdin` and the `authorization_code` grant, the pasted redirect URL and the account question are read from the terminal (`/dev/tty`, or `CONIN$` on Windows), since stdin held the secret; without a terminal the command fails before it registers the app. When the sign-in or token fetch fails after the command registered an app, the app stays with the pending connection, and the error names the `apps remove` command that removes it once the connection is gone. PKCE (S256) is on unless `--no-pkce`. `--token-auth post` sends the secret in the form for a server that refuses HTTP Basic, the default; set it as the client is registered at the server, since Dagu never tries the other way. The default client type is `web` for `client_credentials`; for `authorization_code` it is `web` when the server has a public URL, else `desktop`. With `authorization_code` it signs in as `add google` does; the account comes from the server's ID token when `--scopes` includes `openid`, and otherwise the connection has no account and the sign-in is confirmed as it is. Add the scope the server needs to return a refresh token, such as `offline_access`. `--auth-param key=value`, repeated, adds a parameter that the new app's authorization URL carries, such as Auth0's `audience`; it splits at the first `=` and decodes nothing, so a value may hold `=` and `&`. The server refuses a name it sets or that guards the sign-in, such as `state`, `scope`, `redirect_uri`, or `code_challenge`, and one that holds a credential, such as `api_key` or `access_token`; the values are shown in every sign-in link. A name already in the authorize URL's query keeps that value. An app whose authorization URL is on `accounts.google.com` sends `access_type=offline` and `prompt=consent` unless `--auth-param` or the URL sets them, so Google returns a refresh token; the device code and client credentials grants send no such parameters. `--grant client_credentials`, which needs admin and an app with a secret, fetches the client's own token at once, and the broker fetches a new one at expiry; such a connection has no account and no refresh token. `--device-code` signs in with a code entered on any device (RFC 8628), such as over SSH: it needs a public client and a device authorization URL, so with the endpoint flags it registers a public client with `--device-url` and no secret. The command prints the verification URI and the user code, and the server polls the token endpoint until the person signs in or denies, the code expires, or the sign-in is cancelled; `reconnect` signs in the same way. On a terminal it asks for what is missing
- `add mcp` — Creates a connection to a remote MCP server that follows the MCP authorization spec, from its HTTPS `--url`, and signs in its account. The server reads the MCP server's protected resource metadata and its authorization server's metadata, accepted only for its issuer, then uses this server's Client ID Metadata Document (`<public_url>/oauth/client-metadata.json`) when the authorization server takes one and `public_url` or the tunnel URL is HTTPS, else registers a client for this connection alone. A manager may do either. `--client dcr` registers a client even then, for a public URL the authorization server cannot reach, which a Client ID Metadata Document needs; `--client cimd` insists on the document. Removing the connection deletes its registered client's app in Dagu, as a best effort; the client stays registered at the authorization server. An authorization server that offers neither fails, naming the client to register there; `--app` then names the `mcp` app an admin added for it, which skips discovery, so pass `--scopes` the server needs. Without `--app`, the scopes default to those the MCP server names, with `offline_access` when offered. The sign-in sends PKCE and the URL as `resource`, and refuses an answer from another issuer (RFC 9207). An `mcp` connection has no bound hosts: its token goes only to the MCP server. `mcp.call` then takes `connection: <name>` without `server` or `url`. On a terminal it asks for a missing name or URL
- Sign-in: a web client uses the mode the server picks, the server callback; a desktop client uses a listener on `127.0.0.1` when a browser opens on this host, else paste mode, where the person pastes the address the browser lands on (read without echo). `--no-browser`, and SSH, print the URL instead of opening it. Before consent it prints the redirect URI to register in the client and the client ID, and for Google, where a Workspace admin trusts the client. It then waits, asks to confirm the account, warns about another connection of the namespace on the same account and client, and prints each service with its access and check. Ctrl-C, or a failure, at any point before the confirm cancels the session. The cancel discards the unconfirmed tokens; when it cannot reach the server, the tokens stay until a later sign-in or remove touches the session, and the CLI names the command to run. While the server is unreachable for a moment, the CLI says so once and keeps waiting until the 10-minute session ends. A new connection whose sign-in fails stays `pending`. Hints for the next command keep `--namespace` and `--context`
- `add model` — Creates a model connection: a model provider's API key, which `chat.completion`, `agent.run`, and `harness.run` steps name with `connection` and use without seeing it. `--preset` names the provider, such as `anthropic`, `openai`, or `ollama`, or `custom`. Without `--base-url` or `--auth` the connection serves every protocol of the preset with the preset's base URL and auth form; `--base-url <protocol>=<url>` and `--auth <protocol>=x-api-key|x-goog-api-key|bearer`, repeated, set them for a protocol (`anthropic-messages`, `openai-chat`, `openai-responses`, `gemini-generate-content`), and once either names a protocol the connection serves only the protocols they name, each taking the preset's default for what is not set. The key comes from the first line of stdin with `--key-stdin`, or is asked for without echo on a terminal; no flag takes it as a value. `--no-key` holds no key, for a local-model preset. `--allowed-model`, repeated, limits the model IDs requests may name; without it every model is allowed. Prints the preset, each protocol's origin and auth form, the allowed models, and when the key was set. Needs manager in the namespace
- `add aws|gcp|azure|vault|oidc` — Creates an identity connection, which a DAG, a step, or a secret names with `identity`. It holds the settings of the target alone, signs in no account, and stores no secret. The provider must trust the DAG first: `dagu identity setup <dag>` prints what makes it do so, and `dagu identity test <dag>` tests it. `reconnect`, `rotate`, and `test` of this command refuse an identity connection. `--scope` defaults to `dag`, and to `namespace` for `azure`. See `references/identity.md`
- `update` — Changes the settings of an identity connection, with the flags of `add` for its provider, such as `--role-arn`. A setting without its flag keeps its value, and an empty value, such as `--region ""`, clears an optional one. A flag of another provider is refused, and so is a connection that is no identity. When the provider must trust something else after the change, such as another role or scope, it prints the `dagu identity setup` command to run. Needs manager in the namespace and the right to change DAGs
- `rotate` — Replaces the API key of a model connection, read as `add model` reads it; the base URLs and auth forms stay, and a connection whose key was rejected is connected again. A connection without a key, or another provider's, is refused before the key is read
- `import` — Moves an existing refresh token, such as a mail account's `oauth` block holds, into a new `oauth2` connection with no consent. `--app` names the `oauth2` app an admin registered for the client the token was issued to; `--scopes` and `--bound-host` are as for `add oauth2`, and `--device-code` makes later reconnects use a code. The token comes from the first line of stdin with `--refresh-token-stdin`, or is asked for without echo on a terminal. The server fetches a token with it once and reads the account (from the ID token, with `openid` in the scopes) and the granted scopes. A token that the server refuses fails with 502, and one that a connection on this server stores, or was imported from, also after the provider rotated it, fails with 409; neither stores anything. Replace every `oauth` block that holds the token with `connection:`: a copy left behind refreshes on its own, and a provider that revokes reused tokens can break both. Needs manager in the namespace
- `reconnect` — Signs the account in again; the previous tokens stay live until the confirm. It expects the account the connection holds, so the same account is confirmed without asking, and its services are then tested. A `client_credentials` connection fetches the client's token again instead. A model connection is refused, naming `rotate`
- `test` — Probes each service with the live token; fails when any service fails
- `remove` — Removes the connection with its tokens and revokes its refresh token, unless another connection on the server holds the same account and client. Connections on other servers that use the same client, for Google any client of the same Google Cloud project, may lose access. A model connection's key is deleted from the server and stays valid at the provider. Asks first; without a terminal it needs `--yes`
- `--namespace` — The namespace that owns the connection, as for other commands, also on the server of a remote context. A run uses only its namespace's connections, and a namespace never falls back to another's

### dagu identity

Make AWS, Google Cloud, Azure, Vault, or another OIDC service trust the server's DAGs, and manage the keys that sign their tokens (Spec 116). Every subcommand asks the running server, as `dagu connection` does. To sign a token, the server must be connected to Dagu Cloud with an online license, for which the free plan is enough. No command prints a token or a private key. `references/identity.md` covers `identity` in a DAG

```sh
dagu identity setup <dag> [--format cli|terraform|keys] [--identity <name>] [--library] [--namespace <name>]
dagu identity test <dag> [--identity <name>] [--library] [--namespace <name>]
dagu identity show
dagu identity rotate add|activate|replace [--yes/-y]
```

- `setup` — Prints a script for the provider's CLI that makes the provider trust the DAG, with the settings of the identity in the DAG. It changes nothing itself: an admin of the provider pipes it to `sh`. It can run again, and for another DAG. `--format terraform` prints a Terraform configuration, and `--format keys` a script that only sends the server's public keys to Google Cloud or Vault. The document goes to stdout, and the token's `iss`, `sub`, and `aud` to stderr. An `oidc` identity has no document: the claims are what its service must check. Needs viewer, and manager when it creates the server's first key, for Google Cloud or Vault
- `test` — Sends the provider the token that a run of the DAG gets, without running the DAG, and prints the answer. Fails when the provider refuses. For `oidc` it only prints the claims, so a pass does not show that the service accepts them. Needs developer
- `--identity` — Which identity, when the DAG has several: a connection, or a target such as the ARN of a role. Without a DAG, an identity connection whose scope is `namespace` or `server`
- `<dag>` is the name of the DAG's file without `.yaml`, not a path. A DAG in a subdirectory is not found
- `show` — The issuer, the server ID, each key with its state and age, and whether Dagu Cloud has the keys. Needs admin
- `rotate` — `add` adds the next key, which does not sign yet. `activate` makes it sign, and is refused until Dagu Cloud has had it for one hour. `replace` replaces every key at once, for a key that leaked; it asks first, and without a terminal needs `--yes`. Google Cloud and Vault hold the keys themselves: run `setup <dag> --format keys` after `add` and before `activate`, or right after `replace`, once for each pool provider and each auth mount. Needs admin

## Server & Scheduling

To operate a running server (MCP, REST, remote contexts), see `server-operations.md`.

### dagu start-all

Start server + scheduler + optionally coordinator in one process. Coordinator enabled by default (disable with `DAGU_COORDINATOR_ENABLED=false`).

```sh
dagu start-all [--host/-s <host>] [--port/-p <port>] [--dags/-d <dir>]
```

Also accepts `--coordinator.*` and `--peer.*` flags for distributed setup.

### dagu server

Start web UI + REST API.

```sh
dagu server [--host/-s <host>] [--port/-p <port>] [--dags/-d <dir>] [--tunnel/-t]
```

### dagu scheduler

Start cron scheduler. Monitors DAGs and triggers runs on schedule; also processes queued runs.

```sh
dagu scheduler [--dags/-d <dir>]
```

## Distributed Execution

### dagu coordinator

Start gRPC coordinator: `dagu coordinator [--coordinator.host/-H <host>] [--coordinator.port/-P <port>] [--peer.*]`. `coordinator.require_token: true` limits who may call it to callers with its peer token, a worker certificate, or a client certificate that its `peer.client_ca_file` verified; the default is `false`.

### dagu worker

Start distributed worker: `dagu worker --worker.coordinators <host:port,...> [--worker.id/-w <id>] [--worker.max-active-runs/-m <n>] [--worker.labels/-l <k=v,...>] [--worker.invite <invite>] [--peer.*]`. Coordinator addresses are required. Every worker advertises immutable `os` and `arch` platform labels in addition to configured labels. `worker.labels` takes a comma-separated string, a list of `key=value` entries, or a map. Worker labels follow the DAG label rules: keys and values are lowercased, a label with no value (`gpu`) is kept, and a worker with an invalid label, or with one key given twice in different case, does not start and names the label. `worker_selector` and `--worker-label` match worker labels without case. A worker whose `worker.id` is a valid node name (a letter or digit, then letters, digits, `-`, `_`, or `.`) is a node of kind `worker` that `dagu nodes list` shows with its labels, `online` or `offline` with its last-seen time; without `worker.id` it gets a new `hostname@pid` ID on every start and is not a node.

A worker on another host joins with `worker.invite` (`--worker.invite`, `DAGU_WORKER_INVITE`), an invite from **Add worker** on System Status or `dagu worker invite`. It checks the coordinator against the CA the invite names, enrolls for its own worker certificate, and from then on connects over built-in TLS with it, with no `peer.ca_cert_file` or `peer.token`. A restart reuses the certificate, so it does not use up a single-use invite. One worker uses one data directory, and a single-use invite needs a writable one. The coordinator must serve built-in TLS (no `peer.cert_file`/`peer.key_file`) and listen on an address other hosts reach (`coordinator.host: 0.0.0.0`, port published and open). `worker.invite` with `peer.insecure: true`, own certificate settings, `peer.skip_tls_verify: true`, or a `peer.ca_cert_file` of another CA exits at start. A worker removed from System Status (**Remove**) stops its runs and exits with `This worker was removed from the coordinator`; it joins again only with a new invite. A removal revokes only the certificate the workers list shows. A reusable invite stays valid, so a replacement worker can still join with it; delete the invite to stop further joins. A new dispatch bound to a node being removed fails with `worker node "<node>" is being removed`, while runs the coordinator already accepted and queued stay queued. Once revoked, the worker leaves `GET /api/v1/workers`. Beside `GET /health`, a worker serves `GET /ready` on its health port, which answers `503` until the worker receives its first successful heartbeat response from a coordinator.

`dagu worker --check` loads the worker's configuration, dials each coordinator the worker would use, and prints `Transport`, `Reachable`, `Handshake`, `Credential` (the client certificate and where the peer token comes from, never the token), and `Coordinator answered`; an invite worker also gets `Invite pin`. It registers no worker and takes no task. Exits 0 when every coordinator passes, 1 otherwise. A coordinator older than v3.0 fails with `serving, but the worker takes no task from it: it answers without namespaces, ...`, as the worker would refuse it. Use it on the worker host when a worker does not connect or join.

### dagu worker invite

Create an invite and print the command to run on the worker host. Needs the coordinator's peer token: run it on a host that shares the coordinator's data directory, or with the same `peer.token`. It checks first that each coordinator can accept workers from other hosts; otherwise it prints the change to make on stderr, creates no invite, and exits 1. The invite appears only in this output; never log or store it.

```sh
dagu worker invite --address <host:port> [--reusable] [--expires <duration>]
```

`--address` is the `host:port` workers dial, printed in the start command. The host is a hostname, a dotted IPv4 address, or a bracketed IPv6 address without a zone. Hostname labels contain 1 to 63 ASCII letters, digits, underscores, or hyphens, with hyphens only inside a label; the hostname is at most 253 characters with no trailing dot. The port is decimal, 1 to 65535, without a sign or leading zero. The command trims surrounding whitespace and rejects `localhost`, container IDs, invite strings, and unspecified, loopback, link-local, multicast, or broadcast IP addresses. Without `--reusable` the invite is single use and expires after 24 hours; a reusable invite has no expiry unless `--expires` is given. REST: invite, removal, and join readiness calls are admin only, also for API keys; listing workers (`GET /api/v1/workers`) is open to developers, managers, and admins. The admin calls are `GET /api/v1/workers/join-readiness`, `POST /api/v1/workers/invites` `{"reusable", "expiresIn", "address"}`, `GET /api/v1/workers/invites`, `DELETE /api/v1/workers/invites/{inviteId}`, and `POST /api/v1/workers/removals` `{"workerId", "certificateId", "runs"}` with `runs` `finish` or `stop`. `GET /api/v1/workers` rows carry `connection`, and for an invite worker `certificateId`, `inviteId`, `removing`, and `environment`. A refusal carries `details.reason`, such as `own_certificates`, `peer_token_missing`, `no_coordinator`, `peer_token_worker`, or `certificate_changed`.

### dagu peer init

Write a peer CA certificate, its key, and a peer token into `<dir>` and print their paths, for coordinators that share one CA, as in the Helm chart's `peer.existingCASecret`. Give coordinators the certificate as `peer.ca_cert_file`, the key as `peer.ca_key_file`, and the token as `peer.token`; give other processes the certificate and the token. Writes nothing and exits 1 when any of the files exists.

```sh
dagu peer init --out <dir>
```

## Dagu Desktop

Dagu Desktop runs `dagu start-all` as a per-user service, with a tray icon and a window that shows the web UI. It listens only on `127.0.0.1`, at port 8080 or the port its Settings show. The `dagu` it installs uses the app's profile and ignores `DAGU_HOME` and the `DAGU_*` path variables; pass `--dagu-home` or `--config` for another profile.

### dagu mcp

Relay MCP between stdin and stdout and the server of the resolved profile, over its local socket: Dagu Desktop's service, or a `start-all` or `server` with `server.local_socket: true`. MCP clients run it as a local command; Dagu Desktop writes that entry when it sets up an MCP client. Calls act as the API key, which goes only over the socket.

```sh
DAGU_MCP_API_KEY=<key> dagu mcp [--dagu-home <dir>] [--config <file>]
```

## Git Sync

`dagu sync <subcommand>` — Git sync for workflows, Wiki content, calendars, and supporting files.

| Subcommand | Description |
| ---------- | ----------- |
| `sync status` | Show repository, branch, and per-item status |
| `sync pull` | Pull changes from remote |
| `sync publish [item-id] [--message/-m] [--all] [--force/-f]` | Publish local changes to remote. `--all` also publishes each new file in the DAG directory and its subfolders that no `.gitignore` ignores, so check `sync status` first |
| `sync discard <item-id> [--yes/-y]` | Discard local changes, restore remote version |
| `sync forget <id>... [--yes/-y]` | Remove state entries for missing/untracked items |
| `sync cleanup [--dry-run] [--yes/-y]` | Remove all missing entries from sync state |
| `sync delete <id> [--message/-m] [--force] [--all-missing] [--dry-run] [--yes/-y]` | Delete from remote, local, and sync state |
| `sync mv <old> <new> [--message/-m] [--force] [--dry-run] [--yes/-y]` | Rename across local, remote, and sync state |

## Other Commands

- `dagu example [<number>|<name>] [--connection <name>]` — Show built-in example DAGs. Without an argument it lists each example's number and name; either one shows the example. Names such as `parallel-steps` stay the same as examples are added, while numbers shift. Unless `experimental_connections: false` turns connections off, the `connection-*` examples follow the built-in ones; they are starter DAGs that name the connection `--connection` gives (default `work`), such as `dagu example connection-mcp-call --connection tracker`. `--connection` with another example, or without an example, fails, and while the switch is off the flag is unknown
- `dagu version` — Show version
- `dagu upgrade [--check] [--version/-v <ver>] [--dry-run] [--yes/-y]` — Self-update binary; `--yes` installs a new major version only with `--version`, since its first start can convert the data: read its release notes and back up first; refused for a `dagu` installed by Homebrew, Snap, go install, Dagu Desktop, apt, or dnf, or running in a container, and it prints how to update instead
- `dagu license <activate [key]|deactivate|check>` — Manage license; `activate` without a key prints a Dagu Console approval URL and waits for an owner to approve this server
- `dagu secret resolve <ref>` — Print the plaintext value of the addressed namespace's registry secret to stdout, without a trailing newline, as that namespace's DAGs resolve a `secrets:` entry with that ref. Each read is recorded in the audit log when audit logging is on. Local context only
