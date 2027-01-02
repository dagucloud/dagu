# Spec 013: Step Run

`run` is the key of a step that holds a shell command or a script. This spec defines how Dagu runs it, and when the
step fails. It also defines what a failed step means for the whole run, and how to run only some steps of a DAG.

```yaml
steps:
  - id: build
    run: make build
  - id: test
    depends: build
    run: |
      cd tests
      ./prepare.sh
      ./run-all.sh
```

`build` runs one command. `test` runs a script, so `./prepare.sh` starts in the folder `tests`.

## Scope

This spec defines:

- the forms of `run`, and which shell runs them
- where a step starts, and what it reads from its standard input
- when a step fails
- how failed and aborted steps decide the status of the run
- how to start a run of only some steps, and which values these steps get
- how to retry from a step, and how to set the status of a failed step by hand

The first three topics are about steps with `run`. The others are about steps of any kind.

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Commands and lists of commands: how Dagu calls each shell, and which options it adds | [Spec 014](014-step-run-command.md) |
| Scripts: how Dagu calls each shell, and scripts that name their own interpreter | [Spec 015](015-step-run-script.md) |
| References such as `${params.name}` | [Spec 003](003-value-resolution.md) |
| Environment variables | [Spec 006](006-value-resolution-env.md) |
| Outputs of a step | [Spec 012](012-step-outputs.md) |
| The working directory of a child run | [Spec 019](019-sub-dag-working-directory.md) |
| Retries through MCP, and retries in a run that is still running | [Spec 036](036-mcp-execute-tool.md#retrying-a-run) |
| Setting the status of a step through MCP | [Spec 036](036-mcp-execute-tool.md#setting-the-status-of-a-step) |
| Commands in a container, over SSH and in a sandbox | [Spec 037](037-docker-run.md), [Spec 042](042-ssh-run.md), [Spec 117](117-sandbox.md) |
| Waiting for the internet, a service or a file before each attempt, with `wait_for` | [Spec 119](119-wait-for.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. Its **root** is the top level of the file.
- **Run**: one execution of a DAG.
- **Attempt**: one pass through a run. A retry of the run starts a new attempt.
- **Child run**: a run that a step of another run starts. That step is its **calling step**. The run at the top, which
  no step started, is the **root run**.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as the
  failure of the run.
- **Base config**: a file with settings that all DAGs inherit.
- **Runtime profile**: a set of variables that is chosen for a run ([Spec 070](070-runtime-profiles.md)).
- **Worker**: a Dagu process that runs steps on another host.

## Forms of `run`

| Value of `run` | What Dagu does | Details |
| --- | --- | --- |
| Text without a line break | Runs it as one command | [Spec 014](014-step-run-command.md) |
| Text with a line break | Runs it as one script | [Spec 015](015-step-run-script.md) |
| A list | Runs each entry as a command of its own, in order, and stops at the first one that fails | [Spec 014](014-step-run-command.md#array-form) |

```yaml
steps:
  - id: checks
    run:
      - go vet ./...
      - go test ./...
```

- **A script with one line.** In `run: |`, the text ends with a line break. So it is a script, even with a single line.
- **Entries of a list** are texts, numbers or booleans. Dagu ignores an entry with an empty text, such as `""`. An entry
  without a value is an error.
- **A colon in an entry.** YAML reads `- echo status: ok` as a map. Dagu turns a map with one key and a simple value
  back into the text `echo status: ok`.

These are validation errors:

- a `run` that is neither a text nor a list
- a text or a list that is empty or has only spaces
- an entry that is a list, a map with several keys, or a map that contains another map or a list

Validation runs nothing. It does not check whether a command exists. An entry of a list that contains a line break fails
the step when it starts.

A step cannot have both `run` and `action`. To start a program without a shell, use `action: exec`:

```yaml
steps:
  - id: process
    action: exec
    with:
      command: /usr/bin/python3
      args: [-u, app.py]
```

## Shell selection

Dagu uses the first shell that it finds in this order:

1. `with.shell` of the step
2. `shell` in the root of the DAG
3. the default shell of the host: `default_shell` in the configuration of Dagu, or the variable `DAGU_DEFAULT_SHELL`
4. the shell of the system

On Linux and macOS, the shell of the system is the one in the variable `SHELL`, or `sh` without this variable. On
Windows, it is the first of PowerShell Core (`pwsh`), Windows PowerShell and `cmd` that is installed.

The last two places can differ between hosts. Set `shell` in the DAG when its commands need a certain shell.

A script can also name its own interpreter in its first line, such as `#!/usr/bin/env python3`.
[Spec 015](015-step-run-script.md#shebang) defines when Dagu follows this line.

### Shell of one step

```yaml
steps:
  - id: export
    run: ./export.sh | gzip > orders.gz
    with:
      shell: bash
      shell_args: [-e, -o, pipefail]
```

In a step with `run`, `with` takes only these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `shell` | string | The shell of this step. It replaces `shell` and `shell_args` of the DAG. |
| `shell_args` | list | Arguments for this shell. It needs `shell`. |
| `shell_packages` | list | Packages that the shell provides to the command, for a shell that has packages, such as [`nix-shell`](014-step-run-command.md#nix-shell) |

Any other key is a validation error, and so is `shell_args` without `shell`.

The name `direct` stands for no shell at all, so a step with `run` cannot use it. It is a validation error in
`with.shell` and in `shell` of the DAG. When it is the default shell of the host, a script fails before it starts. A
command then runs without a shell, as one program with its arguments.

## References and shell syntax in `run`

Dagu handles one part of the text, and the shell handles the rest:

| Text in `run` | Who handles it |
| --- | --- |
| References such as `${params.version}`, `${env.NAME}` and `${steps.build.outputs.image}` | Dagu, before the command starts |
| `$NAME` and `${NAME}` | The shell, with [a few exceptions](006-value-resolution-env.md#plain-variables-in-run), such as for `python3` |
| `$(date)` and backticks | The shell, while the command runs |
| Pipes, redirects, `&&`, `;`, `&` and all other syntax | The shell |

Dagu does not check the syntax of the shell, because each shell has its own. A mistake shows only when the step runs,
and the step then fails.

**Values from outside.** Dagu inserts a value as it is, without quotes, so the shell can run a part of it as code. Pass
a value that you do not control through `env`, and quote the variable:

```yaml
params:
  - name: version
    type: string
steps:
  - id: build
    env:
      VERSION: ${params.version}
    run: ./build.sh "$VERSION"
```

This does not help for a command that runs in a container or over SSH, or in another shell such as `fish`
([Spec 003](003-value-resolution.md#shell-commands)).

`dagu validate` warns when a command contains the output of a step that calls a model
([Spec 067](067-harness.md#model-output-in-shell-commands)).

Spec 003 defines three related cases:

- [a reference without a value](003-value-resolution.md#unresolved-references), which stays in the text
- [text that only looks like a reference](003-value-resolution.md#escaped-dagu-references)
- [a value that Dagu computes with a command](003-value-resolution.md#computed-parameters) before the steps run

## Working directory

A command starts in the first directory that is set in this order:

1. `working_dir` of the step
2. `working_dir` in the root of the DAG
3. the work directory of the run, a folder for the files of this run. Its path is in
   [`DAG_RUN_WORK_DIR`](017-built-in-run-context.md#files-and-folders).

When a step of the DAG file has the key `dependencies`, the second one does not count. Steps then start in the work
directory, next to the copies of the files ([Spec 035](035-file-dependencies.md#where-the-files-land)).

```yaml
working_dir: /srv/shop
steps:
  - id: test
    working_dir: backend
    run: make test
```

Here, `make test` starts in `/srv/shop/backend`.

- **Relative paths.** In the root, a relative path starts from the folder of the DAG file. In a step, it starts from the
  directory that the step would have without its own `working_dir`.
- **Missing directories.** Dagu creates the directory when it does not exist. The step fails when Dagu cannot use it.
- **References.** The path can hold references, as a [path field](003-value-resolution.md#path-fields).

### Files beside the DAG

A plain path such as `./scripts/load.sh` leads to the work directory of the run, not to the folder of the DAG file. A
command reads a file beside the DAG through [`DAG_DIR`](017-built-in-run-context.md#the-folder-of-the-dag):
`sh "$DAG_DIR/scripts/load.sh"`. When a command reads such a file with a plain path, Dagu says what to write:

```text
scripts/load.sh is not in the folder of the run. It is beside the DAG.
Write "$DAG_DIR/scripts/load.sh"
```

- **A failed step.** The error of the step ends with this hint for each path that its working directory lacks, that
  the folder in `DAG_DIR` has, and that the error names whole: as the command writes it, or below the work directory of
  the run, also with its links resolved, as Python does in `can't open file '/…/scripts/load.py'`. So the hint shows in
  the terminal, on the page of the run, and in the API. A step that is stopped or times out gets none.
- **Before a run.** `dagu validate` warns for each such path that is beside the DAG file. The editor gives the same
  warning, from the folder of the DAG on the server, and only to a person who may edit the DAG. For the first such path
  of a step, its quick fix writes `"$DAG_DIR/scripts/load.sh"` in place of the path. A `run` in one line that then
  starts with a quote becomes a block, `run: |`. There is no fix when the path stands more than once in the commands of
  the step, or when the YAML would not read back as the new command, such as in a flow list or before a comment.
- **A worker or a sandbox.** There `DAG_DIR` holds the files only with `dependencies`, so the hint and the warning add
  `Name the files that the DAG needs, such as: dependencies: [scripts]`, and the editor offers no fix.
- **Plain paths.** A path is a relative word without quotes, references, globs, braces, `~`, escapes, or `..`. The
  program counts when its name has a `/`. An argument, or the file of an input redirect such as `< sql/daily.sql`,
  counts when it has a `/` or an extension: `sql/daily.sql` and `data.csv` do, `build` in `npm run build` does not. No
  argument of `cp`, `mv`, `rm`, `rmdir`, `mkdir`, `touch`, `tee`, `ln`, `install`, `rsync`, `chmod`, `sed`, `tar`,
  `unzip`, `curl`, `wget`, or `find` counts, also when `env`, `command`, `exec`, `sudo`, `nohup`, `nice`, `timeout`, or
  `xargs` runs it, so that a hint never leads to a write beside the DAG. Nor does the argument after `-o`, also
  joined to other short options as in `sort -uo`, or after `--output`, or a path after `cd`, `pushd`, or `popd`.
- **Which steps.** Only a step with `run` whose shell is `sh`, `bash`, `zsh`, `dash`, `ksh`, `ash`, or `mksh`, on the
  host or in a sandbox. A script with a `#!` line does not count. A step gets no hint when it starts in another folder
  than the work directory of the run, as with a `working_dir` on it or on its DAG, when a step of the DAG or of a DAG in
  its file has `dependencies`, or when its `DAG_DIR` is not the one of Dagu, as when the DAG, the step, or its `foreach`
  step sets its own. So `working_dir: .` on a step turns the warning off, for example when an earlier step makes the
  file.

`dagu validate` and the editor also warn, in the words of its error, about a run that fails before its first step
because a step reads `DAG_DIR` and no DAG of the file has `dependencies`: when the DAG runs on a worker, or when the
step runs in a sandbox and neither the step nor the DAG has a `working_dir`. A step reads `DAG_DIR` when its own text or
the root of the DAG names it ([Spec 017](017-built-in-run-context.md#the-folder-of-the-dag),
[Spec 117](117-sandbox.md#files)).

The hint and the warnings never change what a run does.

## Standard input

`stdin` of a step names a file. The command reads its content from the standard input:

```yaml
steps:
  - id: fetch
    run: ./fetch-orders.sh
  - id: summarize
    depends: fetch
    stdin: ${fetch.stdout}
    run: ./summarize.sh
```

`${fetch.stdout}` is the path of the log file with everything that `fetch` printed.

- **Without `stdin`**, the standard input is empty.
- **Path.** A relative path starts from the working directory of the step. A `~` at the start is the home folder of the
  user that runs Dagu.
- **List of commands.** Each command reads the file from its start.
- **Where it works.** `stdin` works in a `run` step and with `action: exec`. In a container, and with an action that
  cannot read a standard input, such as `ssh.run`, it is a validation error.
- **Failures.** The step fails when the file cannot be read. Validation does not check whether the file exists. The step
  also fails when the path [still contains a reference](003-value-resolution.md#standard-streams).

## Environment and logs

- A command gets the [environment variables of its step](006-value-resolution-env.md).
- Dagu saves the standard output and the standard error in two log files. The command finds their paths in
  [`DAG_RUN_STEP_STDOUT_FILE` and `DAG_RUN_STEP_STDERR_FILE`](017-built-in-run-context.md#files-and-folders).
- A log is not an output. To give a value to later steps, the step must publish it
  ([Spec 012](012-step-outputs.md)).

## When a step fails

A step with `run` succeeds when its command exits with the code 0. In a list, every command must do so.

The step fails in these cases:

- The exit code is not 0.
- A signal that does not come from Dagu ends the command.
- The shell or the command does not exist or cannot start.
- The working directory or the file in `stdin` cannot be used.
- The step reaches its `timeout_sec`. Dagu then ends the command. The `retry_policy` of the step runs it again only with
  [`on_timeout: true`](#retrying-a-step-that-timed-out).
- The command exits with 0, but its [outputs](012-step-outputs.md) are not valid, or a condition in `fail_on` of the
  step is met.

When the run is stopped, or reaches the timeout of the DAG, Dagu ends the command too. The step is then `aborted`, not
`failed`. After a stop, a step with a [`repeat_policy`](075-repeat-policy.md) can first finish the execution in
progress. When this succeeds in time, the step is `succeeded`
([Spec 083](083-continuous-runs.md#what-ends-a-continuous-step)).

A step gets its final status only after its command has ended. A command that was stopped or timed out publishes no
[outputs](012-step-outputs.md).

### Retrying a step that timed out

With `on_timeout: true` in its `retry_policy`, a step that reaches its own `timeout_sec` is retried like any other
failure, within `limit`:

```yaml
steps:
  - id: publish
    run: ./publish.sh
    timeout_sec: 300
    retry_policy: {limit: 3, interval_sec: 60, on_timeout: true}
```

- **Default.** `on_timeout` is `false`. Without it, a step is not retried after its `timeout_sec`.
- **Exit codes.** `on_timeout` applies whatever `exit_code` lists. `exit_code` still decides on the other failures.
- **Only the step's own timeout.** When the timeout of the DAG or the deadline of the run ends the step, there is no
  retry. Dagu tells these apart from the `timeout_sec` of the step by what ended the step, not by the clock, so this
  holds also when both end at nearly the same moment. A time limit of the action itself, such as that of a request, is
  not the `timeout_sec` of the step either.
- **Decided when the action ends.** An action that ends before the `timeout_sec` keeps its result, also when the cleanup
  of the step goes on past it.
- **No retry after the run ends.** Once the run is stopped, or the timeout of the DAG or the deadline of the run has
  passed, no retry starts.
- **Unsettled attempts.** An attempt that may have changed something it could not confirm is never retried, also with
  `on_timeout`. This includes an attempt with a child run that failed unsettled, that ended with no result, or that did
  not stop within `max_clean_up_time_sec` after the timeout.
- **Where it applies.** `on_timeout` works in `defaults.retry_policy`. For a step with `nodes`, it applies to the child
  run of each node ([Spec 089](089-node-targeting.md)). A [handler](#retries-of-a-handler) applies it to its own
  `timeout_sec` too, also after a stop.

## Failed steps and run status

After a failed step, the steps that depend on it do not run, and get the status `aborted`. The key `continue_on` of a
step changes this: it names failures after which the run goes on. Such a failure is **covered**.

A run that waits for a person has the status `waiting`. A run that a person rejected or stopped is `rejected` or
`aborted`, unless all its steps had succeeded when it stopped. For any other run, the first row that is true decides:

| At the end of the run | Status |
| --- | --- |
| A step failed, and `continue_on` does not cover it. | `failed` |
| A step failed, every failure is covered, and no step succeeded. | `failed` |
| The timeout of the DAG left a step `aborted`. | `failed`, or `aborted` when the run then waited for a [held step](118-step-hold.md#time-limits) |
| A step is `aborted` for another reason. | `aborted` |
| A step failed or partially succeeded, and every failure is covered. | `partially_succeeded` |
| None of these. | `succeeded` |

- **`mark_success`** in `continue_on` turns a covered failure into a success. The step is then `succeeded`, and does not
  count as failed.
- **Exceptions.** Some failures never become a success, such as a timeout of the step. With `mark_success`, the step
  then stays `failed`. When no other step failed, the run is `failed` too.
- **Agent DAGs.** In a DAG with `type: agent`, an `aborted` step does not decide the status. The agent decides whether
  the work is done ([Spec 032](032-agent-dag.md#terminal-status)).

### Incomplete runs

A retry can run some steps again and keep the others, as in [Retrying from a step](#retrying-from-a-step). A retry in a
child run does the same in the runs above it. A kept step does not run again:

- When it had failed, it still counts as failed. `continue_on` covers it if it did so when the step failed.
- When it is `aborted`, its work is still missing. So a run that would succeed is `aborted` instead, although nobody
  stopped it. Such a run is called **incomplete**.

The error of an incomplete run names the `aborted` steps. It says that they run with a retry of the whole run, or with a
step retry with `--downstream`. After a retry that leaves no `aborted` step, the table above decides again.

A command that waits for the run, such as `dagu retry`, exits with a code other than 0. The `retry_policy` of the DAG
does not retry a run that is `aborted`.

### Failures in child runs

**Retries.** When a step calls its child run again, for example because of its `retry_policy`, the child run gets a new
attempt. It goes on from its failed steps. The status and the logs of the earlier attempt stay. This holds on a worker
too.

**Incomplete child runs.** The calling step is `aborted`, not `failed`. So neither its `retry_policy` nor the one of the
root DAG starts anything. When the step has several child runs, one that failed still fails the step, and one that waits
keeps the step waiting.

**Rejected child runs.** When a person rejected a child run, no `retry_policy` or `repeat_policy` runs it again. This
holds for the policies of the calling step, of every step above it, and of the root DAG. When one of several child runs
of a step was rejected, the step is not retried for the others either. A person can still retry it.

### Handler for each status

| Status of the run | Handler that runs |
| --- | --- |
| `succeeded`, `partially_succeeded` | `handler_on.success` |
| `failed`, `rejected` | `handler_on.failure` |
| `aborted` | `handler_on.abort` |
| `waiting` | `handler_on.wait` |

`handler_on.exit` runs last, after every status except `waiting`.

A DAG can have a `retry_policy` that retries the whole run. For a root run, `handler_on.failure` then runs only when no
automatic retry follows. This is true in these cases:

- The last attempt failed.
- A step failed in a way that Dagu must not repeat, such as a
  [computer action without a confirmation](074-computer.md#actions-without-a-confirmation).
- A person rejected a child run.

The timeout of the DAG ends only the handler that runs when it passes. The handlers after it still run.

### Retries of a handler

A handler follows its `retry_policy` as a step does, also a `retry_policy` that it takes from `defaults`. Only its last
attempt decides its status, and what this status means for the run.

A stop does not end a handler, so a handler retries after a stop too. This matters for `handler_on.abort`, which runs
after a stop. A stop only ends the wait of a handler with `wait_for`
([Spec 119](119-wait-for.md#a-handler-after-a-stop)).

## Running only some steps

There are four ways to run a part of a DAG:

| Goal | Way | Where the steps run |
| --- | --- | --- |
| Run the steps that you choose | [`dagu start --only`](#selected-step-runs) | In a new run |
| Run only what changed since an earlier run | [`dagu start --reuse-from`](#reusing-unchanged-steps) | In a new run |
| Run a step of an earlier run again | [`dagu retry --step`](#retrying-from-a-step) | In the same run |
| Go on after a failed step whose work you did by hand | [Set the status of the step](#setting-the-status-of-a-failed-step) | In the same run |

A new run uses the DAG as it is now. A retry uses the DAG and the parameters of its run.

These terms are used below:

- **Skipped step**: a step that a new run does not execute, because it was not chosen. Its status is `skipped`.
- **Source run**: a finished run of the same DAG, from which a new run takes the outputs of skipped steps.
- **Reused step**: a skipped step whose outputs come from a source run. The API also calls it a carried step.

## Selected step runs

This command runs the step `report` alone:

```sh
dagu start --only report --outputs-from 20260101_120000 sales.yaml
```

`report` finds the outputs of the steps before it, and their files, as the run `20260101_120000` left them.

The web UI, the CLI and the API can start such a run. In the API, `POST /api/v1/dags/{fileName}/start` and
`POST /api/v1/dag-runs` take these fields:

| Field | Option of `dagu start` | Meaning |
| --- | --- | --- |
| `steps` | `--only <step>` | The steps to run. A list with at least one step. |
| `outputsFromRunId` | `--outputs-from <run-id>` | The source run for all skipped steps |
| `outputsFromRuns` | `--output-from <step>=<run-id>` | The source run for single steps. An object with a run ID for each step. |
| `outputs` | `--output <step>.<name>=<value>` (deprecated) | Values that the request itself gives. See [Supplied outputs](#supplied-outputs). |
| `outputsSources` | None | Where the values in `outputs` come from |
| `allowChangedSteps` | `--allow-changed`, for all steps | Reused steps to accept although they changed. See [Refused starts](#refused-starts). |

- Each field except `steps` needs `steps`. In the same way, each option needs `--only`.
- `--only`, `--output-from` and `--output` can be repeated.
- A step is given by its name or its ID.
- A step that is selected to run cannot be in `outputsFromRuns` or `outputs`.
- `--only` cannot be used together with `--from-run-id`.
- A DAG with `type: agent` cannot run selected steps.

### Values that the selected steps get

**Parameters** come from the start, as in any run. Only a [computed parameter](#computed-parameters) can take its value
from the source run.

**Outputs** of a skipped step come from the first of these places that has them:

1. `outputs` of the request
2. the run that `outputsFromRuns` names for the step
3. the run in `outputsFromRunId`

**Files.** The new run starts with a copy of the work directory of the run in `outputsFromRunId`. The runs in
`outputsFromRuns` give no files.

**Missing outputs** are not an error. When no place has an output, a reference to it
[stays as text](003-value-resolution.md#unresolved-references), and the selected step runs with this text.

Dagu takes outputs only for steps that a selected step depends on, directly or through other steps, and for steps that
the request names in `outputs` or `outputsFromRuns`. The steps after the selected steps get none.

### Which steps can be reused

A skipped step can take its outputs from a source run when all of this is true:

- The source run is a finished run of the same DAG. It can be an [ephemeral run](#ephemeral-runs) that still exists.
- The step succeeded there, or was a skipped step with outputs.
- The step has not [changed](#changed-steps) since then.

Otherwise [the start is refused](#refused-starts). There is one exception: when only `outputsFromRunId` names the run,
and the step neither succeeded nor had outputs there, the new run starts without its outputs.

### Supplied outputs

A client that already has the values can send them in `outputs`:

```json
{
  "steps": ["report"],
  "outputs": {"fetch": {"count": "42"}},
  "outputsSources": {
    "fetch": {"runId": "20260101_120000", "capturedAt": "2026-01-01T12:03:00Z"}
  }
}
```

`outputs` has an object for each step, with a text for each output:

- The name of a published output sets `${steps.<id>.outputs.<name>}`.
- For a step with `output: NAME`, the name `NAME` sets this variable and `${<id>.output}`.

The start fails with HTTP 400 when a value does not fit the type of its output, or when the step declares `outputs`
without this name.

`outputsSources` is optional. It only tells the [record of the run](#record-of-the-reused-outputs) where the values come
from. `runId` must be a valid run ID, but the run does not need to exist. `capturedAt` is an optional RFC 3339 time. An
entry for a step that is not in `outputs` fails with HTTP 400.

`--output` is deprecated in favor of `--output-from`, and still works.

### Refused starts

Dagu checks every reused step before the run starts. When a step cannot be reused, no run starts. `dagu start` fails,
and the API answers with HTTP 400:

```json
{
  "code": "bad_request",
  "message": "step fetch cannot be reused from run 20260101_120000: the step changed since that run",
  "details": {
    "refusedSteps": [
      {
        "step": "fetch",
        "runId": "20260101_120000",
        "status": "changed",
        "changes": ["step"],
        "message": "step fetch cannot be reused from run 20260101_120000: the step changed since that run"
      }
    ]
  }
}
```

`message` has all refused steps, with `; ` between them. The steps that their run cannot give come first, and then the
changed steps. `refusedSteps` has the same order, and these fields:

| Field | Meaning |
| --- | --- |
| `step` | The name of the step |
| `runId` | The source run |
| `status` | `changed`, or `unavailable` when the run cannot give the step |
| `changes` | What [changed](#changed-steps). Empty for `unavailable`. |
| `changedParams` | The names of the changed parameters, when Dagu knows them |
| `unavailable` | Only for `unavailable`: why the run cannot give the step |
| `startedAt`, `finishedAt` | The times of the step in the source run, if known |
| `message` | The part of the message about this step |

`unavailable` has one of these values:

| Value | Cause |
| --- | --- |
| `gone` | The DAG has no such run. It was removed, or belongs to another DAG. |
| `unfinished` | The run has not finished. |
| `noStep` | The run does not have the step. |
| `failed` | The step did not succeed in the run, and had no outputs from elsewhere. |

**Accepting changed steps.** `allowChangedSteps` names changed steps that the run reuses anyway. On the CLI,
`--allow-changed` does this for all of them, and prints a line for each:

```text
reusing step fetch from run 20260101_120000 although the step changed since that run
```

Without `--allow-changed`, the error of `dagu start` about a changed step names this option. A name in
`allowChangedSteps` has no effect for a step that did not change. Neither way helps when a run cannot give a step.

**Wrong requests.** These mistakes fail too, without `refusedSteps`:

| Mistake | HTTP status |
| --- | --- |
| The run in `outputsFromRunId` or `reuseFrom` does not exist for the DAG. | 404 |
| The run in `outputsFromRunId` or `reuseFrom` has not finished. | 400 |
| A step does not exist, or a name or a run ID is empty or not valid. | 400 |
| `outputsFromRuns` or `outputsSources` has the same step twice, once by its name and once by its ID. | 400 |

### Checking a selection

A client can ask what a start would reuse, without starting anything:

| Preview | Start |
| --- | --- |
| `POST /api/v1/dags/{fileName}/start-preview` | `POST /api/v1/dags/{fileName}/start` |
| `POST /api/v1/dag-runs/preview` | `POST /api/v1/dag-runs` |

Both previews take `steps`, `outputsFromRunId`, `outputsFromRuns`, `params` and `profile`, and `steps` is required. The
second one also takes `spec`, which is required, and `name`. All fields mean the same as in the start, and a preview
needs the same rights.

The response has these fields:

| Field | Meaning |
| --- | --- |
| `carried` | The reused steps, and the entries of `outputsFromRuns` whose run cannot give the step |
| `missing` | The steps that a selected step depends on and that get no outputs |
| `profile` | The runtime profile that the run would use. Empty for none. |

Both lists have the order of the DAG. An entry of `carried` has the fields of a refused step. Its `status` can also be
`unchanged`. The entry then has no `message`.

A request that the start would refuse for another reason fails in the same way.

## Reusing unchanged steps

This command runs only the steps that changed since an earlier run, and the steps after them:

```sh
dagu start --reuse-from 20260101_120000 sales.yaml
```

In the API, it is the field `reuseFrom` of the two start endpoints. The earlier run is the source run, and Dagu reuses
every step that [can be reused](#which-steps-can-be-reused) from it. These steps run:

- every other step
- every step after a step that runs, so that it reads the new result
- every step with the same `browser.share` as a step that runs, since each of them starts on the page that the one
  before it left

The new run also gets a copy of the work directory of the source run.

**Nothing to reuse.** When no step can be reused, or no step changed, all steps run, and the new run takes nothing from
the source run. When a parameter differs, `dagu start` prints the reason:

```text
reusing no step from run 20260101_120000: the parameters (MAX) changed since that run
```

**Limits.** `reuseFrom` cannot be combined with any field of a [selected step run](#selected-step-runs), and
`--reuse-from` with none of its options or `--from-run-id`. A DAG with `type: agent` cannot use it.

## Changed steps

A step has changed since the source run when one of these things differs:

| Name in `changes` | What differs |
| --- | --- |
| `step` | The definition of the step |
| `dependency` | The definition of a step that it depends on, directly or through other steps |
| `params` | The value of a parameter |
| `profile` | Which runtime profile the run uses |
| `baseConfig` | A value in the base config |
| `settings` | Another part of the DAG file: a key in the root, or a child DAG in the same file |
| `carried` | In the source run, the step or one that it depends on used outputs of a changed step, because the request allowed it |
| `unknown` | Dagu cannot compare, because the source run has no usable definition |

The message of a refused start names the changes in this order, such as
`the step and the parameters (MAX) changed since that run`. A parameter without a name is `$1`, `$2` and so on.

### What does not count as a change

- comments and spacing
- the definition of a parameter, since only its value counts
- every handler except `init`, because the others run after the steps
- these keys in the root of the DAG, since they cannot change the result of a step:

| Purpose | Keys |
| --- | --- |
| Description | `group`, `description`, `labels`, `tags`, `disabled` |
| Schedules and triggers | `schedule`, `skip_if_successful`, `catchup_window`, `overlap_policy`, `webhook`, `watch` |
| Mail | `smtp`, `mail_accounts`, `mail_on`, `error_mail`, `info_mail`, `wait_mail` |
| History and logs | `hist_retention_days`, `hist_retention_runs`, `slot_retention_days`, `log_dir`, `otel` |
| Limits, delays and retries | `queue`, `max_active_runs`, `max_active_steps`, `timeout_sec`, `delay_sec`, `retry_policy`, `restart_policy`, `restart_wait_sec`, `max_clean_up_time_sec` |

The same handlers and keys do not count in the base config.

### Computed parameters

A parameter with `eval` gets its value from a command ([Spec 003](003-value-resolution.md#computed-parameters)). A new
value would count as a change. So a run that reuses steps takes the value from its source runs, when all of this is
true:

- The caller gives no value.
- All source runs have the same value.
- The definition of the parameter has not changed since then, and neither has the value of a parameter above it.
- `eval` does not read `dates` or `context`. Such a value belongs to its own run.

Otherwise the new run computes the parameter when it starts. Until then it has no value, so it counts as changed. A run
that reuses nothing computes every parameter.

## Handlers of a selected step run

A run of selected steps may not reach the end of the DAG. So its handlers depend on the **end steps** of the DAG. An end
step is a step that no other step depends on. A step depends on another one through `depends`, through a
[reference to its outputs](007-value-resolution-steps.md#inferred-dependencies), or as the target of a router.

| Selected steps | Handlers |
| --- | --- |
| At least one end step | All, as in any run |
| No end step | Only `init` |

The rule is the same for every way to start the run, and also for its retries. The run details do not show a handler
that was left out. The status of the run comes from the selected steps, as [in any run](#failed-steps-and-run-status).

## Record of the reused outputs

The run details of the API have the list `reusedInputs`. It tells where each skipped step got its outputs, in the order
of the DAG:

| Field | Meaning |
| --- | --- |
| `step` | The name of the step |
| `via` | `run` for outputs from a source run, `cache` for [supplied outputs](#supplied-outputs) |
| `runId` | The source run. For `cache`, the `runId` in `outputsSources`. |
| `startedAt`, `finishedAt` | Only for `run`: the times of the step in the source run |
| `capturedAt` | For `run`, the same as `finishedAt`. For `cache`, the time in `outputsSources`. |
| `changes` | What had [changed](#changed-steps), when the request allowed a changed step |

- A field without a value is absent, and so is the whole list when it is empty.
- A skipped step without outputs has no entry.
- A step in `outputs` has an entry only when it is also in `outputsSources`. This holds even when a source run gives it
  other outputs.
- Retries of the run keep the list.

## Ephemeral runs

An ephemeral run leaves no trace in the history. It is made for trying out a step. In the API, `ephemeral: true` starts
one, together with `steps` or `reuseFrom`. For a whole DAG, it fails with HTTP 400. `dagu start` has no option for it.

The run itself works like any other, with the same logs, outputs, status and handlers. Dagu removes it 10 minutes after
its end. When the server starts, it removes every ephemeral run that has ended.

While the run exists:

- With its ID and the usual rights, a person can read its details, logs, outputs and spec, and follow it live.
- The run details have `ephemeral: true`. For other runs, the field is absent.
- It can be the source run of another start.
- It is not in the list of runs, the history or the latest run of its DAG, the queues, the counters of the dashboard,
  the list of artifacts, or the events. It does not count for the retention of the history.
- It creates no event, so no notification rule or incident policy reacts to it.
- Through the API, it cannot be retried, rescheduled or edited. Such a request fails with HTTP 409. The command
  `dagu retry` does not refuse it.

The audit log keeps the start, marked as `ephemeral`.

`GET /api/v1/dags/{fileName}/dag-runs` shows ephemeral runs only with the query parameter `includeEphemeral=true`. Its
first page then also has those of its time span, sorted by start time. They do not count for `limit`.

## Retrying from a step

This command runs a step of an earlier run again, and then the steps after it:

```sh
dagu retry --run-id 20260101_120000 --step transform --downstream sales.yaml
```

It starts a new attempt of the same run. The steps get the same values as before:

- The definition of the DAG is the one that the run used. A later change of the file has no effect.
- The parameters keep their values.
- The outputs and files of the steps that do not run again stay in place.

In the API, this is `POST /api/v1/dag-runs/{name}/{dagRunId}/retry`:

| Field | Option of `dagu retry` | Meaning |
| --- | --- | --- |
| `dagRunId` | `--run-id` | Required. The run, as in the path |
| `stepName` | `--step` | The step to run again |
| `includeDownstream` | `--downstream` | Also run every step after it |
| `bypassPreconditions` | `--bypass-preconditions` | Skip the preconditions of the steps that run again |
| `subDAGRunId` | `--sub-run-id` | The child run that has the step |

With `--downstream`, a later step that calls a DAG starts its child runs over, as new runs.

Without `--downstream`, the later steps stay as they are. If one of them is `aborted`, the run is
[incomplete](#incomplete-runs).

A failed step can also be retried while its run is still running.
[Spec 036](036-mcp-execute-tool.md#step-retries-in-a-running-run) defines when this works.

## Setting the status of a failed step

Sometimes a person does the work of a failed step by hand. While the run is still running, this request then lets it go
on:

```text
PATCH /api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/status
```

```json
{
  "status": 4,
  "outputs": {"count": "42"},
  "failureId": "eb8606.1"
}
```

The steps that the failure blocked now run, as if the step had ended with this status. The status of the run and its
handler follow from it too.

| Field | Meaning |
| --- | --- |
| `status` | Required. `4` for `succeeded`, `6` for `partially_succeeded` or `5` for `skipped`. |
| `failureId` | Required while the run is running. The failure that this request replaces, from the step in the run details. |
| `outputs` | Outputs that the step publishes, by name. Only with the status `4`. An output without a value here keeps its stored value. See [which ones](#outputs-that-can-be-set). |

`failureId` must be the latest result of the step. So a repeated or an outdated request changes nothing.

**Child runs.** The path `/api/v1/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/status` sets a
step in a child run at any depth, also on a worker. The child run must be running, and no step above it may repeat.
Otherwise, the step cannot be set until the root run ends.

**Steps that cannot be set** while the run is running:

- a step that has not failed, or that already waits to run again
- a step whose result a later step has used. The message names the later step. When `continue_on` covers the failure,
  the result counts as used once a step after it starts.
- a human task, a `router.route` step, a handler, and a step of a DAG with `type: build` or `type: agent`

These answers mean that the request did not succeed:

| HTTP status | Cause | Effect |
| --- | --- | --- |
| 400 | The step is a human task, or the run is `queued` or `waiting`. Or the request has `outputs` that the step cannot publish, or that do not go with the status. | Nothing changes. |
| 404 | The run or the step does not exist. | Nothing changes. |
| 409 | The run refuses the request. `message` tells why. This also happens when the run, its worker or the coordinator has an older version that does not know the request. | Nothing changes. |
| 504 | The run did not answer in time. | The run can still set the status. Read the run before you try again. |

### Outputs that can be set

This request lists the outputs that `outputs` can name, also after the run has ended:

```text
GET /api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/settable-outputs
```

They are the output variable of the step and its declared outputs. For a step that declares none, they are the names
that other steps, handlers and the root `outputs` read from it. The answer has a list `outputs` with these fields:

| Field | Meaning |
| --- | --- |
| `name` | The name of the output |
| `json` | Whether the value must be valid JSON |
| `stored`, `value` | Whether the step has a stored value, and this value. `value` is absent when it has a masked secret or more than 65,536 bytes. |
| `readBy` | The steps and handlers that read the output |
| `workflowOutput` | Whether the root `outputs` read it |

For a step of a child run, the path starts as in the request that sets its status.
