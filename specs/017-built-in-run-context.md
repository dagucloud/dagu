# Spec 017: Built-In Run Context

A step can read facts about its own run, such as the ID of the run, the time that it was scheduled for, or the folder
for its files. Dagu sets these values. A field reads one with a reference such as `${context.run.id}`, and a program
reads the most common ones as environment variables, such as `DAG_RUN_ID`.

```yaml
steps:
  - id: export
    run: ./export.sh --out "$DAG_RUN_WORK_DIR/orders.csv"
handler_on:
  failure:
    run: ./alert.sh "${context.dag.name}" "${context.run.id}" "${context.run.status}"
```

## Scope

This spec defines:

- the values that Dagu sets for a run and its steps, with their references and variables
- when a value exists, and which fields can read it
- the scheduled time of a run, and how a person chooses it
- the data that a webhook request or a push-back gives to the steps

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| All kinds of references, which fields can hold them, and references without a value | [Spec 003](003-value-resolution.md) |
| Which programs get a variable, and which value wins when a workflow sets the same name | [Spec 006](006-value-resolution-env.md) |
| Dates that a run computes from its scheduled time | [Spec 097](097-derived-dates.md) |
| The variables of a watched folder, `WATCH_FILE` and `WATCH_NAME` | [Spec 082](082-watch.md) |
| `DAGU_NAMESPACE` | [Spec 102](102-namespaces.md) |
| `DAG_RUN_IDENTITY_TOKEN_FILE` | [Spec 116](116-workload-identity.md) |
| `${node.<field>}`, the values of the host that a run is bound to | [Spec 089](089-node-targeting.md#values-of-the-node) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Attempt**: one execution of a run. When the run is retried, or goes on after a person decided something, this is
  a new attempt of the same run.
- **Child run**: a run of a DAG that a step of another run starts. The other run is its **parent**.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as the
  failure of the run.
- **Scheduled time**: the time that a run is for, which is usually a time of the schedule of its DAG. The run can
  start later. Other specs also call it the **slot** of the run.
- **Window**: the time from the previous time of the schedule to the scheduled time.
- **Push-back**: a decision of a person who reviews a run and sends the work back. Some steps then run again.

## Reading a value

- **A reference**, such as `${context.run.id}`, works in fields that can hold references. Dagu puts the value into the
  text before it uses the field.
- **A variable**, such as `DAG_RUN_ID`, is there for the programs that the step starts. It holds the same text as the
  reference in the same row of the tables below.

Some values have no variable. To give such a value to a program, set a variable in `env`:

```yaml
steps:
  - id: load
    env:
      - SINCE: ${context.run.interval_start}
    run: ./load.sh --since "$SINCE"
```

- **No value.** The tables below say when a value does not exist. The reference then stays in the text as it is, and
  the variable is not set.
- **Misspelled names.** A reference such as `${context.run.idd}` also stays as it is. `dagu validate` warns about it
  ([Spec 003](003-value-resolution.md#notices)).
- **Text from outside.** The sender of a webhook request chooses the data of the request, and an A2A client chooses
  its context ID. In `run`, read such a value from a quoted variable and not from a reference, so that the shell does
  not run a part of it ([Spec 003](003-value-resolution.md#shell-commands)).

## Run

| Reference | Variable | Value | No value |
| --- | --- | --- | --- |
| `${context.dag.name}` | `DAG_NAME` | The name of the DAG | Never |
| `${context.run.id}` | `DAG_RUN_ID` | The ID of the run | Never |
| `${context.attempt.id}` | None | The ID of the attempt | Never |
| `${context.attempt.started_at}` | None | The time at which the attempt started | Never |
| `${context.run.root_name}` | None | The DAG name of the root run | Runs that are not child runs |
| `${context.run.root_id}` | None | The ID of the root run | Runs that are not child runs |
| `${context.profile.name}` | None | The [runtime profile](070-runtime-profiles.md) of the run | Runs without a profile |
| `${context.profile.resolved_at}` | None | The time at which Dagu read the profile for this attempt | Runs without a profile |
| None | `DAG_PARAMS_JSON` | All parameters as JSON, the same text as `${params}` ([Spec 005](005-value-resolution-params.md)) | Runs without parameters |

- **Times** are in UTC and in RFC 3339 format, such as `2026-10-05T02:00:03Z`. This is true for all references in this
  spec.
- **Attempts.** Each attempt has a new attempt ID, while the ID of the run stays the same. When the `retry_policy` of a
  step runs the step again, neither changes.
- **The root run** is the first run of the chain. When a child run starts a child run of its own, both have the same
  root run. A run that `dag.enqueue` started is independent and has no root run.

## Trigger

These values tell who or what started the run. They have no variable.

| Reference | Value | No value |
| --- | --- | --- |
| `${context.trigger.type}` | How the run was started, as listed below | Never |
| `${context.trigger.actor}` | The name of the user who started the run | Runs that no signed-in user started, such as runs of the schedule |

`${context.trigger.type}` is one of these words:

| Value | Started by |
| --- | --- |
| `scheduler` | The schedule of the DAG |
| `catchup` | The scheduler, for an earlier time that it missed |
| `manual` | A person or a program, with the CLI, the web UI, the API or MCP |
| `webhook` | A webhook request |
| `file` | A file that arrived in a [watched folder](082-watch.md) |
| `subdag` | A step of another run |
| `backfill` | A [backfill](086-backfill.md) |
| `restart` | The [restart policy](080-restart-policy.md) of the DAG |
| `a2a` | An [A2A client](111-a2a-agents.md) |
| `retry` | A retry, or the decision of a person that a waiting run needed |
| `unknown` | Something that Dagu did not record, such as `dagu restart` without `--scheduled-at` |

- **Retries.** Every later attempt has the type `retry`, whatever started the run before. A backfill run is the
  exception: its retries stay `backfill`.
- **The actor of a retry** is the user who asked for it. An automatic retry keeps the actor of the run.
- **The actor of a child run** is the actor of its parent.
- **API keys.** For a request with an API key, the actor is `apikey:` and the name of the key.

## Schedule

A scheduled run often loads the data that arrived since the previous time of the schedule. These values tell the run
which time it is for. They have no variable. A child run has the values of its parent, whatever the schedule of its
own DAG.

| Reference | Value | No value |
| --- | --- | --- |
| `${context.run.scheduled_at}` | The scheduled time | Runs without a [scheduled time](#which-runs-have-a-scheduled-time) |
| `${context.run.interval_start}` | The start of the window: the last time of the schedule before the scheduled time | Runs without a scheduled time, and DAGs without a repeating schedule |
| `${context.run.interval_end}` | The end of the window, which is the scheduled time | Runs without a scheduled time |
| `${context.run.next_scheduled_at}` | The first time of the schedule after the scheduled time | The same as for `interval_start` |
| `${context.run.timezone}` | The [time zone of the schedule](#the-window-and-its-time-zone), such as `Asia/Tokyo` | Runs without a scheduled time |

This DAG runs each night at 02:00 in Tokyo:

```yaml
schedule: "CRON_TZ=Asia/Tokyo 0 2 * * *"
steps:
  - id: load
    run: ./load.sh --from "${context.run.interval_start}" --to "${context.run.interval_end}"
```

The run for 2026-10-05 gets these values, also when it starts late or runs again a week later:

| Value | Text |
| --- | --- |
| `scheduled_at` and `interval_end` | `2026-10-04T17:00:00Z` |
| `interval_start` | `2026-10-03T17:00:00Z` |
| `next_scheduled_at` | `2026-10-05T17:00:00Z` |

Several runs can have the same scheduled time. To tell runs apart, use `${context.run.id}`.

### Which runs have a scheduled time

| Run | Scheduled time |
| --- | --- |
| Started by the schedule, also by a single time with `at` | The time of the schedule |
| Catch-up run, backfill run | The past time that it runs for |
| Started by hand | The time that the person [chooses](#choosing-the-scheduled-time). Without a choice, none. |
| Started again with `dagu restart`, `dagu start --from-run-id` or a reschedule | That of the earlier run, unless the person chooses another |
| Child run | That of its parent |
| Started by a webhook, a watched file or an A2A client | None |
| Started by the restart policy | The time at which the scheduler started it again |

A run keeps its scheduled time and its window in every later attempt, even when somebody changed the schedule in the
meantime. A run that is started again also gets the window of the earlier run. The one exception is a reschedule with
the current DAG file, which computes the window from the current schedule.

**DAGs with `dates`.** The key [`dates`](097-derived-dates.md) computes dates from the scheduled time. So a run of
such a DAG that would have no scheduled time gets a default: the last time of the schedule before the run was created.
The run counts as a run for this time, and its details say that the time is the default. A DAG with `dates` but
without a repeating schedule has no default.

### Choosing the scheduled time

`dagu start`, `dagu enqueue` and `dagu restart` have the option `--scheduled-at`:

```sh
dagu start etl --scheduled-at 2026-10-05
```

The run gets the same scheduled time and window as a run that the schedule started for this time. The option takes
these values:

| Value | Scheduled time |
| --- | --- |
| `latest` | The last time of the schedule up to now |
| A date, such as `2026-10-05` | The time of the schedule on this day. It is an error when the schedule has none or several on this day. |
| A time without an offset, such as `2026-10-05T02:00` | This time in the time zone of the schedule |
| An RFC 3339 time, such as `2026-10-05T02:00:00+09:00` | Exactly this time. The seconds must be `00`. |

- `latest` and a date need a repeating schedule.
- When the schedules of a DAG use different time zones, only `latest` and an RFC 3339 time work.
- A time later than now is an error. Only `dagu dry` accepts it, to show a future run.
- A time that is not in the schedule is accepted. A warning names the nearest times of the schedule.

The API and the MCP tools take the same values in `scheduleTime`
([Spec 036](036-mcp-execute-tool.md#schedule-time)).

A run started by hand does not replace the run of the schedule. The scheduler can still start its own run for the same
time, for example when it catches up on missed times.

### The window and its time zone

Dagu computes the window from the schedule, and not from earlier runs. So a run that failed or never started does not
make the window of the next run longer.

These schedules of the DAG count:

- the repeating schedules that start runs. A single time with `at` does not count.
- of the schedules with a `profile`, only those for the profile of the run
- only the times that remain when a [business calendar](084-business-calendars.md#fire-times) removes some

When several schedules count, the window starts at the nearest time before the scheduled time, whichever schedule it
comes from.

The time zone is one of these:

| Schedule | `${context.run.timezone}` |
| --- | --- |
| With `CRON_TZ` or `TZ` | This zone |
| Without a zone, or a DAG without a repeating schedule | The time zone of the server. When it has no name, the offset, such as `UTC+09:00`. |
| `@every` | `UTC` |

When the schedules of a DAG use different zones, the first schedule that has the scheduled time decides. When none has
it, the one with the last time before it decides.

## Step

| Reference | Variable | Value | No value |
| --- | --- | --- | --- |
| `${context.step.id}` | None | The `id` of the step or handler | It has no `id` |
| `${context.step.name}` | `DAG_RUN_STEP_NAME` | The name of the step. Without `name`, this is its `id`. | Never |
| `${context.step.repeat_index}` | `DAG_RUN_STEP_REPEAT_INDEX` | `0` in the first execution of a repeating step, `1` in the second, and so on | Handlers, and steps without `repeat_policy` |
| None | `PWD` | The working directory of the step | Never |

The name of a handler is always `onInit`, `onSuccess`, `onFailure`, `onAbort`, `onExit` or `onWait`.

A step with a [`repeat_policy`](075-repeat-policy.md) sees its index like this:

- `run`, `with`, `stdin` and `env` see the index of the current execution.
- `condition` of the `repeat_policy` sees the index of the execution that has just ended.
- `stdout`, `stderr`, `preconditions` and the numbers in `repeat_policy` and `retry_policy` always see `0`, since Dagu
  reads them only once.
- When an execution fails and the step retries it, the index stays the same.

## Files and folders

| Reference | Variable | Value | No value |
| --- | --- | --- | --- |
| `${context.paths.work_dir}` | `DAG_RUN_WORK_DIR` | The folder for the files of this run | Dry runs |
| `${context.paths.dag_dir}` | `DAG_DIR` | The folder with the files beside the DAG | [The folder of the DAG](#the-folder-of-the-dag) |
| `${context.paths.artifacts_dir}` | `DAG_RUN_ARTIFACTS_DIR` | The folder for the [artifacts](051-artifact.md) of the run | Artifacts are off |
| `${context.paths.wiki_dir}` | `DAG_WIKI_DIR` | The folder of this DAG in the [wiki](102-namespaces.md#steps) | Never |
| `${context.paths.log_file}` | `DAG_RUN_LOG_FILE` | The log file of the run | Never |
| `${context.paths.step_stdout_file}` | `DAG_RUN_STEP_STDOUT_FILE` | The log file with the standard output of the step | Handlers |
| `${context.paths.step_stderr_file}` | `DAG_RUN_STEP_STDERR_FILE` | The log file with the standard error of the step | Handlers |
| `${context.paths.step_output_file}` | `DAGU_OUTPUT_FILE` | The file into which the step writes its [outputs](012-step-outputs.md) | Never |

- **Artifacts** turn on by themselves when the DAG file contains `${context.paths.artifacts_dir}` or
  `$DAG_RUN_ARTIFACTS_DIR`. Dagu does not look into other script files. With `artifacts.enabled: false`, artifacts stay
  off.
- **The host.** All paths are absolute, on the host that runs the step. A container, or a command on another computer
  through SSH, does not see the files by itself. The exception is `${context.paths.step_output_file}`: where a program
  gets an output file of its own, it names that file ([Spec 012](012-step-outputs.md#output-file-lifecycle)). Only in
  the `output` fields of the step, which Dagu reads on the host, it names the file there.
- **On a worker**, a path can lead to a temporary folder. Dagu moves the files to their final place later. So do not
  store the path or give it to a person as a link.

### The folder of the DAG

A step starts in the folder of its run, so a plain path such as `scripts/load.sh` does not lead to the files beside
the DAG. `DAG_DIR` does:

```yaml
steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh" > out.csv
  - id: report
    depends: load
    run: psql -f "$DAG_DIR/sql/daily.sql"
```

| The run | Value |
| --- | --- |
| On the Dagu host | The folder of the DAG file, from which a relative `working_dir` starts, also when the file is a symbolic link |
| With [`dependencies`](035-file-dependencies.md) on any step, on any host | The folder with the copies, the same as `DAG_RUN_WORK_DIR` |
| On a worker, without `dependencies` | No value |
| Of a backfill | The folder of the DAG file whose text the backfill pinned |
| Of a text edited for a retry | The folder of the DAG file of the run whose text was edited; none when that run had none |
| Of a DAG without a file, such as one sent over the REST API | No value |

- **Quotes.** The path can hold a space, so always quote it: `"$DAG_DIR/scripts/load.sh"`. In PowerShell, write
  `"$env:DAG_DIR\scripts\load.ps1"`, and in `cmd`, `"%DAG_DIR%\scripts\load.cmd"`.
- **No value.** When a step reads `DAG_DIR` or `${context.paths.dag_dir}` and the run has no value, the run fails
  before its first step. The error says why and what to write. A step reads the name when its own text names it, or
  the root of the DAG does, such as its `env`. Dagu finds the name anywhere in that text except in a YAML comment, also
  in a comment of a script, in single quotes, and as `$env:DAG_DIR` or `%DAG_DIR%`. It does not look into the scripts.
  `DAG_DIRECTORY` is another name.
- **A sandbox** does not have the folder. [Spec 117](117-sandbox.md#files) says when a sandboxed step can use it.
- **Child runs.** A child run gets the folder of its own DAG file. A child DAG in the file of its parent gets the folder
  of that file. An action gets the folder with its own files.
- **Retry.** A retry reads the files that the folder holds at that time, so it runs a fixed script. When the DAG file is no
  longer where the run found it, the retry fails before its first step. Start a new run of the DAG from where it is now.
- **Your own `DAG_DIR`.** When the DAG or its runtime profile sets a variable with this name, it keeps its value
  ([Spec 006](006-value-resolution-env.md#which-value-wins)), and a run without a folder does not fail for `$DAG_DIR`.
  A value in `env` of a step holds for that step, and for the body of a `foreach` step. A value in `env` of a
  `container` counts the same way: in the root for every step, in a step for that step. An output variable exists
  only once its step has run, so it does not count. `${context.paths.dag_dir}` always holds the value of Dagu. The
  `DAG_DIR` of the Dagu process or of a parent run never reaches a run.

## Status in handlers

A handler can read how the run ended, and which steps were the reason:

| Reference | Variable | Value | Exists in |
| --- | --- | --- | --- |
| `${context.run.status}` | `DAG_RUN_STATUS` | The status of the run | All handlers |
| None | `DAG_FAILED_STEPS` | The names of the failed steps, with commas between them | `success`, `failure`, `abort` and `exit` |
| None | `DAG_WAITING_STEPS` | The names of the steps that wait for a person or are [on hold](118-step-hold.md), with commas between them | `wait` |

The status depends on the handler:

| Handler | Status |
| --- | --- |
| `init` | `running` |
| `success` | `succeeded` or `partially_succeeded` |
| `failure` | `failed` or `rejected` |
| `abort` | `aborted` |
| `exit` | Any status of the three rows above |
| `wait` | `waiting` |

- **A normal step** has no status of the run, because the run has not ended.
- **`DAG_FAILED_STEPS`** also names steps that failed while the run went on, because of `continue_on: failed`. It does
  not name a step that was stopped, by a person or by the timeout of the DAG. When no step failed, it is empty.

## Push-back

A person can push back an approval or a [human task](031-human-task.md#push-back-effects) and say what should change.
Some steps then run again. These values tell them why:

| Reference | Variable | Value |
| --- | --- | --- |
| `${context.pushback.iteration}` | `DAG_PUSHBACK_ITERATION` | `1` after the first push-back, `2` after the second, and so on |
| `${context.pushback.previous_stdout_file}` | `DAG_PUSHBACK_PREVIOUS_STDOUT_FILE` | The log file with the standard output of the step before the push-back |
| None | `DAG_PUSHBACK` | The push-backs so far, as JSON |
| None | The name of each declared input | One input of the last push-back, such as `FEEDBACK` |

The values exist only in a step that runs again because of a push-back. The path of the earlier output does not exist
when the step had not run before.

This step makes a new draft from the old one and the feedback of the person:

```yaml
steps:
  - id: draft
    run: |
      if [ -n "$DAG_PUSHBACK_ITERATION" ]; then
        ./revise.sh "$DAG_PUSHBACK_PREVIOUS_STDOUT_FILE" "$FEEDBACK"
      else
        ./write.sh
      fi
    approval:
      prompt: Is the draft good?
      input: [FEEDBACK]
```

`DAG_PUSHBACK` holds the last push-back, and in `history` all of them, from the oldest to the newest:

```json
{
  "iteration": 1,
  "by": "alice",
  "at": "2026-10-05T06:12:10Z",
  "inputs": { "FEEDBACK": "Too long" },
  "history": [
    { "iteration": 1, "by": "alice", "at": "2026-10-05T06:12:10Z", "inputs": { "FEEDBACK": "Too long" } }
  ]
}
```

- **Long histories.** `DAG_PUSHBACK` has at most 30 KiB. When the history is longer, the oldest entries are left out.
  The details of the run keep all of them.
- **Large inputs.** The inputs of one push-back can have at most 16 KiB as JSON. A larger push-back is refused, and
  the run does not change.
- **Declared inputs.** Only an input that the pushed-back step declares becomes a variable of its own. An approval
  declares inputs with `approval.input`, and a human task with `push_back.form`. An approval without `approval.input`
  takes any input, and the steps that run again find it in `DAG_PUSHBACK` alone.
- **Which inputs a step gets.** After the push-back of an approval, a step with `approval.input` gets only the inputs
  that this list names. After the push-back of a human task, every step that runs again gets all inputs.

## Webhook data

A run that a webhook request started gets the data of the request in variables:

| Variable | Value |
| --- | --- |
| `WEBHOOK_PAYLOAD` | The data that the request sent, usually JSON |
| `WEBHOOK_PAYLOAD_FILE` | The path of a file with the same data. Dagu removes the file when the run ends. |
| `WEBHOOK_HEADERS` | Headers of the request, as a JSON object |

```yaml
webhook:
  forward_headers: [X-GitHub-Event]
steps:
  - id: build
    env:
      - BRANCH: ${WEBHOOK_PAYLOAD.branch}
    run: ./build.sh "$BRANCH"
```

- **Large data.** An environment variable cannot hold 128 KiB or more, and on Windows not more than 32,767 characters.
  `DAG_PARAMS_JSON` contains the data too, where each quote and line break takes more space. When one of the two
  variables would be too large, the data is only in the file. `WEBHOOK_PAYLOAD` is then not set, and `DAG_PARAMS_JSON`
  does not contain the data. The file always has it.
- **Headers.** `WEBHOOK_HEADERS` holds only the headers that the DAG lists in `webhook.forward_headers`. Each name is
  in lower case and has a list of values, such as `{"x-github-event":["push"]}`.
- **Credentials.** The header `Authorization` can never be forwarded. Do not list another header that carries a
  credential, such as `Cookie`.
- **As parameters.** Dagu passes `WEBHOOK_PAYLOAD` and `WEBHOOK_HEADERS` like parameters. So a variable with the same
  name in `env` of the DAG replaces them. A DAG can also declare them under `params`, for example with a default for
  runs by hand.

## A2A conversation

| Reference | Variable | Value |
| --- | --- | --- |
| `${context.a2a.context_id}` | `DAGU_A2A_CONTEXT_ID` | The ID of the conversation that the message belongs to |
| `${context.a2a.context_key}` | None | A key for the data of this conversation |

Only runs that an A2A client started have these values. Their child runs do not. A run that waited for a person keeps
them when it goes on. [Spec 111](111-a2a-agents.md#conversations) defines the two values and when to use which.

## Trace context

With OpenTelemetry tracing, each step is a span: one part of the trace of the run. Dagu gives the programs of a step
two variables, so that their own spans appear below the span of the step:

| Variable | Value |
| --- | --- |
| `TRACEPARENT` | The trace of the run and the span of this step, in the W3C Trace Context format |
| `TRACESTATE` | More data about the trace. It exists only when the span of the step has such data. |

- The variables exist only when tracing is on for the DAG. Handlers do not get them, because they have no span.
- To run a program outside the trace, set `TRACEPARENT` to an empty text in `env` of the step.

## Availability

The fields of the DAG, such as its `env`, get their values before the first step starts. So they cannot read
everything that a step can read:

| Values | Fields of the DAG | Fields of a step | Fields of a handler |
| --- | --- | --- | --- |
| `dag`, `attempt`, `trigger`, `profile`, `a2a`, and `run` without `run.status` | Yes | Yes | Yes |
| `paths.work_dir`, `paths.dag_dir`, `paths.artifacts_dir`, `paths.wiki_dir`, `paths.log_file` | Yes | Yes | Yes |
| `step.id`, `step.name` | No | Yes | Yes |
| `step.repeat_index` | No | Yes | No |
| `run.status` | No | No | Yes |
| `paths.step_stdout_file`, `paths.step_stderr_file`, `pushback` | No | Not in early fields | No |
| `paths.step_output_file` | No | Only in `run`, `with` and `output` | Only in `run`, `with` and `output` |

- **Some fields of the DAG** cannot read these values as references, such as `shell`, `dotenv`, `s3` and `error_mail`.
  [Spec 003](003-value-resolution.md#dag-level-fields) lists them.
- **Early fields** are `env`, `working_dir`, `stdout`, `stderr` and the numbers in `retry_policy` and `repeat_policy`.
  Dagu reads them before it prepares the files of the step. A program of the step can still read the variables, such
  as `DAG_PUSHBACK_ITERATION`.
- **`eval` of a parameter** is computed even earlier. It can read only `dag.name`, `run.id` and the values of the
  [schedule](#schedule).

## Older names

These older names still work. New workflows should use the names above, and new values get no short form.

A short form leaves out `context.`, so `${run.id}` is the same as `${context.run.id}`. Only these exist:

| Group | Short forms |
| --- | --- |
| DAG, run and attempt | `dag.name`, `run.id`, `run.status`, `run.scheduled_at`, `run.root_name`, `run.root_id`, `attempt.id` |
| Step and trigger | `step.id`, `step.name`, `trigger.type`, `trigger.actor` |
| Files and folders | All fields of `paths` except `dag_dir` |
| Profile and push-back | All fields of `profile` and `pushback` |

`${run.started_at}` is the same as `${context.attempt.started_at}`.

- **Variables with the same name.** `${run.id}` always reads the ID of the run, even when a variable with the name
  `run` holds JSON with a field `id`. A parameter with the name `run` is read with `${params.run}`.
- **Misspelled short forms**, such as `${run.idd}`, get no warning.

Some values have a second name:

| Older name | Name to use |
| --- | --- |
| `DAGU_PARAMS_JSON` | `DAG_PARAMS_JSON` |
| `DAG_DOCS_DIR` | `DAG_WIKI_DIR` |
| `${context.paths.docs_dir}` | `${context.paths.wiki_dir}` |
