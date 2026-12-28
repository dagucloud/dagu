# Spec 002: YAML Schema

A workflow is a YAML file, called a DAG. This spec defines what makes such a file valid, and the command
`dagu validate`, which checks files without running them.

This is a complete workflow:

```yaml
steps:
  - name: say-hello
    run: echo hello
```

## Scope

This spec defines:

- the documents of a workflow file, and the fields at the top level of a document
- which files `dagu validate` checks, what it prints, and its exit code
- what a validation error looks like
- how to get the JSON Schema of workflow files for an editor

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| How a root field works | The spec that [Root fields](#root-fields) links for it |
| What an action accepts in `with` | The spec of the action |
| References such as `${params.name}`, and the notices about them | [Spec 003](003-value-resolution.md) |
| Test files, and the command `dagu test` | [Spec 101](101-workflow-tests.md) |
| The files that publish a DAG as an A2A agent, which `dagu validate` also checks | [Spec 111](111-a2a-agents.md#invalid-files) |
| Namespaces, and the library of shared DAGs | [Spec 102](102-namespaces.md) |

## Terms

- **Document**: one part of a YAML file. A line with `---` separates two documents.
- **Field**: a key in the file, together with its value. A **root field** stands at the top level of a document.
- **Child DAG**: a DAG that a step of another DAG starts.
- **Handler**: a step under `handler_on`, which runs at an event such as a failure.
- **Base config**: a file with settings that all DAGs inherit.
- **DAGs directory**: the directory where the server looks for DAG files.

## Valid workflow files

A file is valid when:

- it is valid YAML, and no field appears twice in the same place
- its documents follow the [rules for documents](#documents)
- Dagu knows every field, and every value is one that the field accepts

A run of an invalid file fails before the first step starts. Some [older files](#older-files-that-still-run) are an
exception.

### Documents

A file has one document or more. The first one is the entrypoint: the DAG that runs when you start the file. Each
later document defines a child DAG. It runs only when a step calls it by its name:

```yaml
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - name: child-step
    run: echo child
```

These rules apply:

- The file has at least one document, and no document is empty.
- The first document has no `name`. The DAG takes the name of the file, without `.yaml` or `.yml`.
- Every later document has a `name`, and each name is used only once in the file.
- Every document has `steps`, a list with at least one step.

### Older files that still run

`dagu validate` is stricter than a run, so that DAGs from before these rules keep running. It rejects a file with one
of these problems, but the file can still run:

- The first document has a `name`. The run then uses it as the name of the DAG.
- A document is empty.
- `steps` is missing or empty, or is a map instead of a list.

The REST API and the web editor also save such a file. The MCP tool `dagu_change` rejects it, unless the stored DAG
already breaks the same rule ([Spec 022](022-mcp-change-tool.md#older-dags-that-break-a-rule)).

## Root fields

The names of fields are in `snake_case`. Write field names in lower case, as the tables show them. Dagu refuses
`Steps`, but it does not notice every other spelling with capital letters. A document can have the root fields below,
and any other one is an [error](#unknown-fields-and-names). Only `steps` is required, and `name` in a later document.
A DAG with `type: agent` also needs [`tasks` and `llm`](032-agent-dag.md#keys).

**Description of the DAG**

| Field | Meaning |
| --- | --- |
| `name` | The name of a child DAG. Only a [later document](#documents) has it. |
| `description` | A text for people. |
| `group` | The group in which the web UI shows the DAG. |
| `labels` | Labels for finding the DAG with a [label filter](087-label-filters.md). |
| `tags` | Deprecated. Use `labels`. |

**Steps and results**

| Field | Meaning |
| --- | --- |
| `steps` | The steps. |
| `type` | How the steps run. See the [types](#types) below. |
| `tasks` | The goals of a DAG with `type: agent`, which must have them ([Spec 032](032-agent-dag.md)). |
| `handler_on` | The handlers: `init`, `success`, `failure`, `abort`, `wait` and `exit`. |
| `preconditions` | Conditions that a run checks before its steps ([Spec 023](023-preconditions.md)). |
| `defaults` | Values that the steps inherit for some of their fields, such as `retry_policy`. |
| `actions` | Custom actions for the steps of the DAG. |
| `step_types` | Deprecated. Use `actions`. |
| `outputs` | Named results of the DAG, taken from outputs of its steps ([Spec 106](106-dag-outputs.md)). |

**Values**

| Field | Meaning |
| --- | --- |
| `params` | Parameters that the caller of a run can set ([Spec 005](005-value-resolution-params.md)). |
| `consts` | Fixed values ([Spec 004](004-value-resolution-consts.md)). |
| `env` | Environment variables ([Spec 006](006-value-resolution-env.md)). |
| `dotenv` | Files with more environment variables ([Spec 006](006-value-resolution-env.md)). |
| `secrets` | Secrets that a run reads from a provider ([Spec 069](069-secrets-providers.md)). |
| `dates` | Dates computed from the schedule time ([Spec 097](097-derived-dates.md)). |

**Where the steps run**

| Field | Meaning |
| --- | --- |
| `working_dir` | The directory in which the steps run. |
| `shell`, `shell_args` | The shell for the commands of the steps, and its arguments. |
| `container` | A container in which the steps run ([Spec 037](037-docker-run.md)). |
| `registry_auths` | The sign-in for container registries. |
| `sandbox` | A sandbox in which the steps run ([Spec 117](117-sandbox.md)). |
| `ssh` | The host on which the steps run over SSH ([Spec 042](042-ssh-run.md)). |
| `node` | `required` binds each run to one node ([Spec 089](089-node-targeting.md)). |
| `worker_selector` | The labels of the workers that can take a run, or `local` for no worker. The labels of a DAG add to those of its base config. If one has labels and the other `local`, the DAG decides. |
| `queue` | The queue in which the runs wait. |
| `resources` | Limits for the CPU and the memory of a run. |
| `identity` | Workload identities for the steps ([Spec 116](116-workload-identity.md)). |
| `tools` | Command-line tools that Dagu installs before the first step. |

**Starting runs**

| Field | Meaning |
| --- | --- |
| `schedule` | The times at which runs start ([Spec 063](063-schedule.md)). |
| `calendar` | The business calendar of the schedule ([Spec 084](084-business-calendars.md)). |
| `catchup_window` | How far back the scheduler [makes up for runs](085-scheduler-ha.md#missed-slots) that it missed, such as `6h`. |
| `overlap_policy` | What happens to a missed run while another run is active: `skip`, `all` or `latest`. |
| `skip_if_successful` | `true` skips a scheduled run when the DAG has already succeeded since the last scheduled time. |
| `disabled` | `true` refuses every new run. |
| `restart_policy`, `restart_wait_sec` | Start a new run each time one ends ([Spec 080](080-restart-policy.md)). |
| `watch` | A folder in which each new file starts a run ([Spec 082](082-watch.md)). |
| `webhook` | Which headers of a webhook request a run gets. |
| `run_config` | What a person can change when starting a run. |

**Limits and retries**

| Field | Meaning |
| --- | --- |
| `timeout_sec` | The longest time for a run, in seconds. |
| `delay_sec` | The seconds that a run waits after the start of each step before it starts the next one. The first step starts at once. |
| `max_active_steps` | How many steps can run at the same time. |
| `max_clean_up_time_sec` | The seconds that steps get to end when a run is stopped. |
| `max_output_size` | The most bytes of output that Dagu captures from a step. |
| `retry_policy` | When Dagu retries a failed run. |
| `max_active_runs` | Deprecated and ignored. Use `queue`. |

**Settings for actions**

| Field | Meaning |
| --- | --- |
| `llm` | The model for the steps that call one ([Spec 093](093-model-connections.md#keys)). |
| `harness`, `harnesses` | Settings for `harness.run`, and more agent CLIs ([Spec 067](067-harness.md)). |
| `kubernetes` | Settings for `kubernetes.run` ([Spec 038](038-kubernetes-run.md)). |
| `redis` | Settings for the `redis.*` actions ([Spec 057](057-redis.md)). |
| `s3` | Settings for the `s3.*` actions ([Spec 056](056-s3.md)). |
| `smtp` | The mail server ([Spec 044](044-mail-send.md)). |
| `mail_accounts` | Mail accounts for the mailbox actions ([Spec 073](073-mailbox-actions.md)). |

**Mails, logs and history**

| Field | Meaning |
| --- | --- |
| `mail_on` | The events that send a mail: `success`, `failure` and `wait`. |
| `error_mail`, `info_mail`, `wait_mail` | The sender and the recipients of the mails after a failure, after a success, and when a run waits. |
| `log_dir` | The directory for the logs. |
| `log_output` | `separate` writes stdout and stderr to two files, `merged` to one. |
| `artifacts` | Whether a run keeps artifacts, and where ([Spec 051](051-artifact.md)). |
| `hist_retention_days`, `hist_retention_runs` | How long, or for how many runs, Dagu keeps the history. A DAG sets only one of them. |
| `slot_retention_days` | How long Dagu remembers which scheduled runs took place ([Spec 086](086-backfill.md)). |
| `otel` | Tracing with OpenTelemetry. |

[`dagu schema dag`](#json-schema-for-editors) shows the values that a field accepts, and the fields of a step.

### Types

| `type` | How the steps run |
| --- | --- |
| `graph` | A step starts when the steps that it depends on have ended. This is the default. |
| `chain` | The steps run one after the other, in the order of the file. |
| `agent` | A model chooses the next step ([Spec 032](032-agent-dag.md)). `controller` is a deprecated name for it. |
| `build` | As `graph`, but a step does not run again when its files are up to date ([Spec 033](033-build-workflows.md)). |

## Command

```sh
dagu validate [options] <argument>...
```

`dagu validate` checks files. It starts no step, records no run, and needs no server.

| Argument | What it checks |
| --- | --- |
| A file, such as `workflows/release.yaml` | This file, wherever it is |
| A directory | The [DAG files in it](#files-in-a-directory) |
| A DAG name, such as `release` or `etl/daily` | The file `release.yaml` or `etl/daily.yaml` in the DAGs directory. For a file that ends in `.yml`, the name needs the ending. |

The name of an existing file or directory is never read as a DAG name.

| Option | Meaning |
| --- | --- |
| `--show-unresolved` | Also prints the references whose value only a run can have ([Spec 003](003-value-resolution.md#notices)). |
| `--verbose`, `-v` | Also prints the dependencies that a step has because of its references ([Spec 007](007-value-resolution-steps.md)). |
| `--quiet`, `-q` | Prints only errors. |

- An invalid file does not stop the check of the others.
- A file that several arguments select is checked once, also when one of them is a symbolic link to it.
- Dagu checks a file together with the base config that a run of it uses. With namespaces, this is the one of
  [the file's namespace](102-namespaces.md#base-config).

### Files in a directory

A directory is read like the DAGs directory of a server. So `dagu validate` checks the files that a server would load
as DAGs, by the rules that `dagu test` also uses.

**It checks:**

- the files at the top of the directory whose names end in `.yaml` or `.yml`
- with `dag_discovery.recursive` in the configuration, also those in its folders, at any depth
- the files of the child DAGs that these DAGs call, and of their child DAGs, wherever they are. A call in the body of
  a `foreach` step does not count.

**It skips:**

- test files, whose names end in `.test.yaml` or `.test.yml`
- the base config
- a symbolic link to a file outside the directory, unless `dag_discovery.symlinks` is on

**With `dag_discovery.recursive`, it also skips:**

- every symbolic link to a file, unless `dag_discovery.symlinks` is on
- folders whose names start with `.`
- the folders `skills` and `workspaces` at the top of the directory
- the folders that `dag_discovery.skip_directories` names
- the DAGs directory of another namespace, and the library
- the folder of the published [A2A agents](111-a2a-agents.md)

A child DAG that has no file, or whose name holds a reference, is not an error. Its run can still fail. A child file
that Dagu cannot read is an error of the DAG that calls it.

With a file or a DAG name as the argument, Dagu does not check the child DAGs in other files.

### Wrong arguments

With a wrong argument, no file is checked, and the exit code is 2. Besides a missing argument and an unknown option,
these are wrong:

- a test file. The error says to run it with `dagu test`.
- a directory without a DAG file, so that a typing mistake does not pass as a success
- a directory with a folder or a symbolic link that Dagu cannot read

A file or a DAG name that does not exist is not a wrong argument. It counts as an invalid file.

### Output

`dagu validate workflows/` prints:

```text
ERROR  workflows/cleanup.yaml: Step "backup": unknown field "depnds". Did you mean "depends"?
WARN   workflows/legacy.yaml: Step "fetch": command is deprecated. Use run.

DAGs: 4 valid, 1 invalid, 1 with warnings
```

All of this goes to stderr. Stdout stays empty.

| Label | Meaning |
| --- | --- |
| `ERROR` | The file is invalid. See [Errors](#errors). |
| `WARN` | The file is valid, but needs attention. See [Warnings](#warnings). |
| `NOTE` | Information about a valid file. Only `--show-unresolved` and `-v` print it. |

- Each error, warning and note starts on its own line, with the label, the file and a text. When the text has more
  lines, they are indented by seven spaces.
- The file is named as in the argument. For a file in a directory, the path starts with the directory, as in
  `workflows/etl/daily.yaml`. A child DAG outside the folder of the DAG that calls it has its absolute path.
- The files come in the order of their paths, and the files of child DAGs after them.
- The last line counts the files. A file with warnings counts as valid too. With a single file, there is no such line,
  so a valid file with nothing to report prints nothing.

### Warnings

A file gets a warning for:

- most deprecated fields and notations, with what replaces them. There is no warning for `tags`.
- each reference that is a mistake in every run, such as the name of a constant that does not exist
  ([Spec 003](003-value-resolution.md#notices))
- a `schedule` in a DAG of the library, because the scheduler never runs these DAGs
  ([Spec 102](102-namespaces.md))

The spec of a field or an action can add other warnings. A warning about a later document ends its place with the name
of the DAG, as in `Step "fetch" of DAG "child"`.

### Exit code

| Code | Meaning |
| --- | --- |
| 0 | Every file is valid. Warnings do not change this. |
| 1 | A file is invalid or does not exist. |
| 2 | An argument or an option is wrong. No file was checked. |

### Color

These rules hold for `dagu validate`, and for the text report of `dagu test`. The first row that applies decides:

| Condition | Color |
| --- | --- |
| `NO_COLOR` is set | Off |
| `FORCE_COLOR` or `CLICOLOR_FORCE` is set, and is not `0` or `false` | On |
| The output goes to a file or a pipe, as in most CI systems | Off |
| `TERM` is `dumb` | Off |
| The output goes to a terminal | On |

An empty variable counts as not set. Color never changes the text.

## Errors

An error names the place of the mistake, and then says what is wrong:

```text
ERROR  workflows/cleanup.yaml: Step "backup" retry_policy: unknown field "limt". Did you mean "limit"?
```

| Place | Meaning |
| --- | --- |
| `DAG` | The top level of a document |
| `smtp` | A field outside the steps, by its path |
| `Step "backup"` | A step, by its `id`. Without one, by its `name`, or else by its number in `steps`, starting at 1. |
| `Step "backup" retry_policy` | A field of a step |
| `Step "each" foreach: Step "fetch"` | A step in the body of a `foreach` step |
| `handler_on.failure` | A handler |

Some errors name the step in their text instead, such as the error about an unknown step in `depends`. An error about
the [rules for documents](#documents) calls the first document `entrypoint document`, and the others `document 2`,
`document 3` and so on.

One error can hide others. After you fix a file, check it again.

### Unknown fields and names

A field that Dagu does not know is an error, and so is the name of an action, a provider or a step that does not
exist. When a known name is spelled almost the same, the error suggests it.

| Mistake | Error |
| --- | --- |
| A misspelled field | `Step "backup": unknown field "depnds". Did you mean "depends"?` |
| A field in the older camelCase form | `DAG: unknown field "maxActiveSteps". Did you mean "max_active_steps"?` |
| A field that was removed | `DAG: unknown field "precondition". It is no longer supported; use "preconditions".` |
| A misspelled field in `with` that the action requires | `Step "fetch" with: unknown field "metod". Did you mean "method"?` |
| A misspelled action | `Step "fetch": unknown action "http.reqest". Did you mean "http.request"?` |
| An action in the older field `type` | `Step "fetch": unknown type "http.request". Use action: http.request` |
| A misspelled provider of `harness.run` | `Step "review" with: unknown provider "claud". Did you mean "claude"?` |
| A misspelled step in `depends` | `field 'depends': step deploy depends on non-existent step biuld. Did you mean "build"?` |

- `rewind_to` and the routes of a router also suggest a step.
- A suggestion for `depends` is never the step itself, or a step that depends on it.
- For a known action, its spec defines which other fields in `with` are errors.

### Unknown DAG names

This is the error for a DAG name that has no file:

```text
ERROR  relaese: no workflow named relaese exists in /home/me/dags. Did you mean "release"? Run "dagu ls" to list workflows
```

In an [older file](#older-files-that-still-run), the `name` of the DAG can differ from the name of the file. When you
use the `name`, the error says which file has it, and which argument to use.

`dagu start` and every other command that loads a DAG fail with the same text.

### Secrets in errors

Errors often end up in CI logs, so they leave out values that can hold a secret:

- An error about an unknown field never shows its value.
- Some errors end with the wrong value, as in `(value: transform)`. They leave out a value that is or contains a
  map, such as the `with` of a step.

## JSON Schema for editors

With the JSON Schema of workflow files, an editor can check and complete a DAG while you write it. This command saves
it to a file:

```sh
dagu schema dag > dag.schema.json
```

- `dagu schema dag <path>` prints one part of it, such as `dagu schema dag steps.retry_policy`. For a path that does
  not exist, the exit code is 1.
- A server offers the same schema at `/assets/dag.schema.json`, below its base path. The editor in the web UI already
  uses it.

The schema knows the fields and their types, but does not replace `dagu validate`. It accepts, for example, a step
that depends on a step that does not exist.

There are also schemas for [test files](101-workflow-tests.md#json-schema-for-editors) and for
[business calendars](084-business-calendars.md).
