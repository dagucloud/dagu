# Spec 003: Value Resolution and Field Evaluation

A workflow is a YAML file, called a DAG. Its fields can hold references, such as `${params.environment}`. Dagu
replaces a reference with its value just before it uses the field. This spec defines how to write a reference, which
fields can hold one, and what happens when a reference has no value.

```yaml
consts:
  - service: api
params:
  - name: environment
    default: staging
steps:
  - id: build
    run: ./build.sh ${consts.service}
    output: IMAGE
  - id: deploy
    depends: build
    run: ./deploy.sh ${params.environment} "${build.output}"
```

When `deploy` starts, its command is `./deploy.sh staging` and the text that `build` printed.

## Kinds of references

| Reference | Value | Where it works | Spec |
| --- | --- | --- | --- |
| `${consts.<name>}` | A constant of the DAG | Fields that can hold references, with a few [exceptions](#dag-level-fields) | [004](004-value-resolution-consts.md) |
| `${params.<name>}` | A parameter of the run | The same, but not in `consts` | [005](005-value-resolution-params.md) |
| `${params}` | All parameters, as JSON | The same, but not in `consts` and not in `eval` of a parameter | [005](005-value-resolution-params.md) |
| `${env.<NAME>}` | An environment variable | Everywhere except in `consts` | [006](006-value-resolution-env.md) |
| `$NAME`, `${NAME}` | An environment variable, in the form that shells use | Most fields. In `run`, the shell replaces it. | [006](006-value-resolution-env.md) |
| `${NAME.<field>}` | A field of a variable that holds JSON | Where `${NAME}` works, and in `run` | [Below](#fields-of-json-variables) |
| `${steps.<id>.outputs.<name>}` | An output that an earlier step published, or a part of it | Fields of steps, but not of handlers | [007](007-value-resolution-steps.md) |
| `${<id>.output}`, `${<id>.exit_code}` and similar | The captured output, the exit code or a log path of an earlier step | Fields of steps, and of handlers except `init` | [Below](#short-step-references) |
| `${context.<group>.<field>}` | A fact about the run, such as `${context.run.id}` | Fields that Dagu uses after the run has started | [017](017-built-in-run-context.md) |
| `${dates.<name>}` | A date computed from the scheduled time of the run | Fields that Dagu uses after the run has started | [097](097-derived-dates.md) |
| `${foreach.item}`, `${foreach.key}`, `${foreach.index}` | The current item of a `foreach` step, its key and its index | Inside that `foreach` | [018](018-parallel-and-foreach.md) |
| `${ITEM}`, `${ITEM.<field>}` | The current item of a `parallel` step | The name, params and worker selector of the child run | [018](018-parallel-and-foreach.md) |
| `${node.<field>}` | The host that the run is bound to | Runs bound to a node | [089](089-node-targeting.md#values-of-the-node) |
| `${inputs.<name>}`, `${outputs.<name>}` | A file path of a build step | The command and the environment of that step | [033](033-build-workflows.md) |

[When Dagu replaces references](#when-dagu-replaces-references) shows which fields Dagu uses before and after the
start of the run. Spec 017 also keeps some older short forms, such as `${run.id}` for `${context.run.id}`.

## Scope

This spec defines:

- how to write a reference, and how to write text that only looks like one
- which fields can hold references, and which references each field can read
- when Dagu replaces a reference, and how it inserts the value
- which fields run commands
- short step references, such as `${build.output}`
- what happens to a reference without a value, and where Dagu reports it

The specs in the table above define where each value comes from. Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Which fields replace `$NAME`, and forms such as `${NAME:-default}` | [Spec 006](006-value-resolution-env.md) |
| How Dagu runs the commands in an `eval` field | [Spec 011](011-dynamic-evaluation.md) |
| How preconditions compare values and check commands | [Spec 023](023-preconditions.md) |
| How a step publishes outputs | [Spec 012](012-step-outputs.md) |
| Which keys a workflow has | [Spec 002](002-yaml-schema.md) |

## Terms

- **Reference**: text in a field that Dagu replaces with a value, such as `${params.name}`.
- **Plain variable**: an environment variable written as `$NAME` or `${NAME}`.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as
  the failure of the run.
- **Child run**: a run of a DAG that a step of another run starts.
- **Base config**: a file with settings that all DAGs inherit.
- **Notice**: a message about a reference that Dagu left in the text. See [Notices](#notices).

## Writing a reference

- Write the reference in braces, without spaces: `${params.name}`. Text without braces, such as `$params.name` or
  `$steps.build.outputs.image`, is not a reference and stays as it is.
- The names of constants, parameters, steps and outputs start with a letter and contain only letters, digits and `_`.
  The name of an environment variable can also start with `_`.
- Other text in braces stays as it is, without a notice. `${step.xxx.foo}` is an example.

### Escaped Dagu references

To write text that looks like a reference, put a backslash before the `$`:

```yaml
steps:
  - id: explain
    run: echo 'Write \${params.name} to read a parameter.'
```

This step prints `Write ${params.name} to read a parameter.`

The number of backslashes decides. After an odd number, Dagu removes the last backslash and keeps the text. After an
even number, Dagu keeps all backslashes and replaces the reference. When `${params.name}` is `prod`:

| Text in the field | Result |
| --- | --- |
| `\${params.name}` | `${params.name}` |
| `\\${params.name}` | `\\prod` |
| `\\\${params.name}` | `\\${params.name}` |

- **YAML.** In a double-quoted YAML string, write `\\${params.name}`, because YAML itself turns `\\` into `\`. All
  other YAML strings pass a backslash on as it is.
- **Shell.** The backslash protects the text from Dagu, but not from the shell. The example above also needs the
  single quotes, which protect the text from the shell.
- **Plain variables.** [Spec 006](006-value-resolution-env.md) defines where `\$NAME` keeps a plain variable.

### Path fields

A path field holds the path of a file or folder. In a path field, a backslash is a part of the path and never
escapes a reference. So a Windows path can have a reference right after a separator.

When `${params.name}` is `prod` and `NAME` is `order-1.txt`:

| Text in a path field | Result |
| --- | --- |
| `C:\out\${params.name}.log` | `C:\out\prod.log` |
| `C:\done\${NAME}` | `C:\done\order-1.txt` |
| `C:\out\\${params.name}` | `C:\out\\prod` |

These workflow fields are path fields:

- `dotenv`
- `working_dir` of the DAG and of a step
- `stdin`, `stdout` and `stderr` of a step, also `stdout.artifact` and `stderr.artifact`
- `path` of an entry of `output`
- `with.artifacts` of `human.task`
- each condition of `wait_for`

These inputs of actions are path fields:

| Actions | Keys of `with` |
| --- | --- |
| `file.*` | `path`, `source`, `destination` |
| `archive.*`, `s3.*` | `source`, `destination` |
| `wait.file` | `path` |
| `template.render` | `output` |
| `http.request` | `output`, every value of `files` |
| `jq.filter`, `data.*` | `input` |
| `js.run` | `input_file` |
| `xlsx.*` | `path`, `input`, `output` |
| `postgres.*` | `output_file`, `import.input_file` |
| `sqlite.*` | `dsn`, `output_file`, `import.input_file` |
| `clickhouse.query` | `file`, `tls_ca` |
| `redis.*` | `script_file`, `tls_cert`, `tls_key`, `tls_ca` |
| `git.*` | `path`, `ssh_key_path` |
| `mail.*` | every entry of `attachments` |
| `kubernetes.run`, `k8s.run` | `kubeconfig` |

In every other field, such as `run` or a value of `env`, a backslash before `$` is an escape. For a Windows path in
such a field, write `/` or `\\` before the reference.

### Single quotes

Single quotes in the text of a field keep a plain variable: `'$NAME'` and `'${NAME}'` stay as they are. They do not
keep the other references: Dagu replaces `'${params.name}'` and `'${env.NAME}'`.
[Spec 006](006-value-resolution-env.md#single-quoted-environment-references) defines the details for `run`.

### Fields of JSON variables

When an environment variable holds JSON, `${NAME.<field>}` reads one field of it. The path can go deeper:

```yaml
env:
  - CONFIG: '{"db":{"host":"db1","port":5432}}'
steps:
  - id: connect
    run: ./connect.sh ${CONFIG.db.host}
```

- An object or a list is inserted as JSON.
- When the JSON does not have the field, Dagu inserts `<nil>`.
- When no variable has the name, the text stays as it is.

## When Dagu replaces references

Dagu never replaces all references of a file at once. It replaces the references of a field when it is about to use
the field. The moment decides which references have a value:

| Fields | When | References that work |
| --- | --- | --- |
| `consts` | Dagu loads the file | Constants listed above the entry |
| `queue` and `worker_selector` of the DAG | Before the run starts | `consts`, `params`, `env` |
| `params[].eval` | The run starts | `consts`, parameters listed above, `context`, `dates` |
| Other DAG-level fields | After the parameters have their values, and before the first step | `consts`, `params`, `env`, `context`, `dates`, `node`. [Some fields](#dag-level-fields) take fewer. |
| Fields of a step | The step starts | The same, and the outputs of the steps that it depends on |
| The key and the steps of a `foreach` | For each item | The same as for a step, and `foreach` |
| Output fields of a step | The step has ended | The same as for the step |
| Fields of the handler `init` | Before the first step | The same as for DAG-level fields |
| Fields of the other handlers | The handler starts | The same as for DAG-level fields, and [short step references](#short-step-references) to every step |

Some values exist only in a part of a run. [Spec 017](017-built-in-run-context.md#availability) defines this for
`context`, and [Spec 006](006-value-resolution-env.md) defines which variables each field sees.

## Fields that can hold references

Dagu treats the text of a field in one of three ways:

- **Replaces references.** This is the rule for the fields in the tables below. Dagu does not run commands in them.
- **Replaces references, then runs commands.** Only the `eval` fields do this. See
  [Commands in a value](#commands-in-a-value).
- **Keeps the text as written.** See [Fields that stay as written](#fields-that-stay-as-written).

A field that this spec does not name keeps its text as written, unless the spec of that field says otherwise.

### DAG-level fields

| Field | What can hold references |
| --- | --- |
| `consts` | Each text value |
| `params` | Only `eval` |
| `env` | Each value, in every form of `env` |
| `dotenv` | Each path, but no `context` and no `dates` |
| `shell`, `shell_args` | The whole text, but no `context` and no output of a step. The same holds in `with` of a step. |
| `working_dir` | The whole text |
| `preconditions` | `condition`, `eval`, and the number of a `num:` comparison in `expected` |
| `container`, `sandbox`, `ssh` | See [Containers, sandboxes and SSH](#containers-sandboxes-and-ssh) |
| `queue`, `worker_selector` | See [Queue and worker selector](#queue-and-worker-selector) |
| `llm` | See [Steps that call a model](#steps-that-call-a-model) |
| `kubernetes`, `redis` | Each text, like `with` of the steps that use them |
| `smtp`, `mail_accounts` in a mail step | The text values, but no output of a step |
| `error_mail`, `info_mail`, `wait_mail`, `s3`, `registry_auths`, `otel`, and `smtp` for mails about the run | The text values, but only environment variables and secrets. The `secret` of a credential takes no reference. |
| `log_dir`, `artifacts.dir` | Only `$NAME` and `${NAME}`, with the variables of the Dagu process |

Where only environment variables work, a parameter or a constant needs a variable. Set it in `env`, such as
`BUCKET: ${params.bucket}`, and refer to the variable.

The number of a `num:` comparison must be one whole reference, such as `num:>=${params.limit}`. All other text in
`expected` stays as written. [Spec 023](023-preconditions.md#expected-value) defines the comparison.

### Queue and worker selector

`queue` and the `worker_selector` of the DAG decide where a run goes, so Dagu needs their values before the run
starts. They can read only `consts`, `params` and `env`. The same rules hold for values from the base config.

In `queue`:

- A resolved name that is empty, is `.` or `..`, or contains a path separator or a control character is an error.
- A name in which a `${...}` stays without a value is an error. An unknown `$NAME` stays in the name.
- `${params.<name>}` is an error when Dagu loads the DAG, if [no run can pass that parameter](#undeclared-params).
- A queue given with the run replaces the field. Dagu uses it as written.

In `worker_selector`, the keys and the values of the map can hold references. The text `local` stays as written.

A run whose queue or worker selector is an error does not start, and Dagu records no run.

In a child DAG in the same file, these fields can read a [computed parameter](#computed-parameters). They then get
their values when a step starts the child run.

### Step fields

The same fields can hold references in a handler and in a step inside `foreach`.

| Field | What can hold references |
| --- | --- |
| `run` | The command or script, or each entry of a list of commands |
| `with` | Each text at any depth, with [a few exceptions](#exceptions-in-with) |
| `env` | Each value, in every form of `env` |
| `working_dir` | The whole text |
| `stdin`, `stdout`, `stderr` | See [Standard streams](#standard-streams) |
| `preconditions` | The same parts as at DAG level |
| `retry_policy` | `limit`, `interval_sec` |
| `repeat_policy` | `condition`, `limit`, `interval_sec`, `max_interval_sec`, and the number of a `num:` comparison in `expected` |
| `container`, `sandbox` | See [Containers, sandboxes and SSH](#containers-sandboxes-and-ssh) |
| `parallel`, `foreach`, `worker_selector` | See [Child runs and loops](#child-runs-and-loops) |
| `nodes` | The selector, as [Spec 089](089-node-targeting.md#references-in-a-selector) defines |
| `output`, `stdout.outputs` | See [Output fields](#output-fields) |
| `inputs`, `outputs` of a build step | `path` |

In `run`, a plain variable belongs to the shell. Dagu leaves `$NAME`, `${NAME}`, `$(date)` and backticks for the
shell, and replaces the other references. To make Dagu insert a variable, write `${env.NAME}`.
[Spec 006](006-value-resolution-env.md) defines the exceptions, such as a step that runs without a shell.

A reference in `retry_policy` or `repeat_policy` where a number belongs must give a number. If it does not, the step
fails.

References in `defaults`, in custom step types and in custom actions follow the rules of the steps that Dagu makes
from them.

### Exceptions in `with`

These parts of `with` stay as written:

| Actions | What stays as written | Spec |
| --- | --- | --- |
| `template.render` | The text of the template | [054](054-template.md) |
| `js.run` | The script | [078](078-js-run.md) |
| `jq.filter` | The filter, when the step has `with.args` | [058](058-jq-filter.md) |
| `human.task` | The form and the settings for push-back | [031](031-human-task.md) |
| `ssh.run`, `sftp.*` | The `secret` of a credential | [042](042-ssh-run.md) |
| Actions that take a connection | The name in `connection`. A reference in it is an error. | [107](107-connections.md) |

### Standard streams

`stdin` holds a path. `stdout` and `stderr` hold a path, or an object whose key `artifact` holds a path.

- The step fails when the path in `stdin` is empty, or still contains a reference without a value.
- Dagu creates the missing folders of a path in `stdout` or `stderr`. The step fails instead when a folder is missing
  and the path contains a reference without a value, starts with `~`, contains `..`, or does not name a file.

### Containers, sandboxes and SSH

- **`container`** of the DAG or of a step: a container given as one text can hold references. In an object, these keys
  can: `exec`, `image`, `name`, `user`, `working_dir`, `network`, `volumes`, `ports`, `env`, `env_file`, `command` and
  `shell`. The contents of an `env_file` stay as written.
- **`sandbox`** of the DAG or of a step: only the keys `image` and `name` can hold references. A sandbox given as
  one text stays as written. [Spec 117](117-sandbox.md) defines the field.
- **`ssh`** of the DAG: `user`, `host`, `port`, `key`, `password`, `passphrase`, `known_host_file` and `shell` can
  hold references. In `bastion`, the first six of these keys can. The path in a `key` of the form `{ file: <path> }`
  can too. `timeout`, `strict_host_key` and the `secret` of a credential stay as written.

### Child runs and loops

| Field | What can hold references |
| --- | --- |
| `with.dag` of `dag.run` and `dag.enqueue` | The whole name |
| `with.params` of `dag.run` and `dag.enqueue` | Each parameter, in every form of `params` |
| `worker_selector` of a step | The keys and the values |
| `parallel` | The source of the items, each item, and each parameter of an item |
| `foreach` | `items`, `key`, each value of `collect`, and the fields of its steps |

- With `parallel`, Dagu first makes the list of items. It then replaces the references in the child DAG name, its
  params and the worker selector once for each item.
- In `foreach`, the keys `as` and `max_concurrent` stay as written.
- The older keys `call` and `params` of a step follow the rules of `with.dag` and `with.params`.

[Params of a child run](#params-of-a-child-run) explains how a value reaches the child run.

### Output fields

| Field | What can hold references |
| --- | --- |
| `output`, in the object form | The text of a fixed value, at any depth, and `path` |
| `stdout.outputs` | The text of a fixed value under `fields` |

```yaml
params:
  - name: version
    default: v1.2.3
steps:
  - id: publish
    output:
      label: "release-${params.version}"
```

The settings that select or decode an output stay as written. So do the `name` and `type` in the declarations under
`outputs`.

### Steps that call a model

The prompts, the messages, the system text, the provider, the model and the `base_url` can hold references. This is
also true for the values that a step takes from the `llm` settings of the DAG. These specs list the keys:
[059](059-chat-completion.md) for `chat.completion`, [091](091-agent-node.md) for `agent.run` and
[067](067-harness.md) for `harness.run`.

- When the provider holds a reference, Dagu checks the name of the provider when the step starts, and not when it
  loads the DAG.
- `api_key_name` holds the name of an environment variable. `KEY`, `$KEY` and `${KEY}` all read the variable `KEY`.
  A reference to a value that holds the name does not work.
- The names of tools stay as written.

### Fields that stay as written

- **Names and texts for people**: `name` and `description` of the DAG and of a step.
- **The structure of the DAG**: `id`, `depends` and `action` of a step. A reference cannot choose a step, a dependency
  or an action.
- **Parameters**: `default` and every other key of a parameter except `eval`. To compute a value, use
  [`eval`](#computed-parameters).
- **Values from the caller**: parameter values that come from the CLI, the API or a parent run.
- **`secrets`** of the DAG: names, providers, keys and options.
- **`dependencies`** of a step. A reference in it is an error ([Spec 035](035-file-dependencies.md)).
- **Limits and times**, such as `timeout_sec`, `delay_sec` and `max_active_steps`. A reference in a field that takes
  only a number is an error when Dagu loads the DAG.
- **Other control fields**: `retry_policy` of the DAG, and `continue_on`, `mail_on_error` and `signal_on_stop` of a
  step.
- **`outputs`** of the DAG ([Spec 106](106-dag-outputs.md)).
- **`tools`** of the DAG.

## String insertion

Dagu inserts values into the text like this:

| Value | Inserted text |
| --- | --- |
| Text | As it is |
| Boolean | `true` or `false` |
| Integer | Its decimal digits, such as `42` |
| Other number | The shortest decimal text that keeps the value: `1.50` becomes `1.5` |

The spec of a reference defines the text for other values, such as lists.

**An inserted value is data.** Dagu does not look for more references or commands in it. When a parameter holds the
text `${env.TOKEN}` or `$(date)`, that text is what the field gets.

There is one exception. When a field holds the plain variable `$TEXT`, and the value of `TEXT` contains another plain
variable, Dagu can replace that one too. `${env.TEXT}` inserts the value as it is.

**Dagu adds no quotes.** It does not escape a value for a shell, for JSON or for a URL. The author adds the quotes
that the field needs. Only the commands of an [`eval` field](#commands-in-a-value) are different.

### Shell commands

In `run`, and in a `condition` that is a command, an inserted value becomes a part of the command. The shell then
interprets spaces, quotes, `;`, `$( )`, `*` and similar characters in it. To pass a value that you do not control, put
it in `env` and use the quoted variable:

```yaml
params:
  - name: message
    type: string
steps:
  - id: notify
    env:
      MESSAGE: ${params.message}
    run: ./notify.sh "$MESSAGE"
```

This does not help for a command that runs in a container or over SSH, or in another shell such as `fish`. There, Dagu
writes the value of `$MESSAGE` into the command too ([Spec 006](006-value-resolution-env.md#plain-variables-in-run)).
Use only values there that [their declaration limits](005-value-resolution-params.md#values-in-a-shell-command).

### Params of a child run

When a reference stands in a param of a child run, the child gets the whole value, with its quotes, backslashes and
line breaks, as one param. This is true for each param with a name, and for each item of a list.

The text form can hold several params, such as `params: "${params.region} mode=fast"`:

- An item without a name, such as `${params.region}`, can give several params. Dagu reads its value as params when the
  item itself contains no space, tab, line break or double quote. To keep the value whole, give the item a name.
  Quotes around the item do not help.
- Double quotes around an item mark where it starts and ends. They are not a part of the value.

A plain variable can have a default that contains a space, such as `${NAME:-a b}`. The result is not defined when the
default also contains an apostrophe or another `${...}`. It is also not defined when the default contains `=` and the
variable stands in an item without a name.

## Commands in a value

Dagu runs commands in three fields only: `eval` of a parameter, `eval` of a DAG precondition and `eval` of a step
precondition. It first replaces the references, and then runs each command in backticks or `$( )`. A value inserted
into such a command reaches the shell as plain text, so it cannot add a command of its own.
[Spec 011](011-dynamic-evaluation.md) defines how the commands run.

In every other field, Dagu treats `$(date)` as text. This is not an error. When the field goes to a shell, the shell
runs the command. Examples are `run`, and a `condition` that is a command.

### Computed parameters

`eval` computes the value of a parameter when the caller gives none:

```yaml
params:
  - name: build_date
    type: string
    eval: $(date +%Y%m%d)
    default: unknown
steps:
  - id: print
    run: echo ${params.build_date}
```

- A value from the caller wins, and Dagu does not evaluate `eval`.
- If `eval` fails, the parameter gets its `default` as written. Without a `default`, the run fails before any step
  starts.
- An `eval` can read the parameters listed above it. A reference to its own parameter or to a later one stays as it is.
- An `eval` reads the environment variables of the Dagu process. It does not read `env` of the DAG or a dotenv file.

**Once per run.** Dagu evaluates `eval` when the run starts, on the host that runs it. Until then the parameter has
no value, so a queued run shows only the parameters that the caller gave. `dagu dry` evaluates `eval` too.

**Retries.** A retry keeps the values of the run. If the run failed before it had them all, the retry evaluates each
`eval` again. [Spec 013](013-step-run.md#computed-parameters) defines the values of a run that reuses steps of
another run.

**Earlier evaluation.** Some fields need the parameters before the run starts. The host that places the run then
evaluates them, and the run keeps the values. This happens when one of these fields reads anything other than a
constant:

- `queue`, or the `worker_selector` of the DAG
- `working_dir`, when Dagu sends [files that the steps depend on](035-file-dependencies.md) to a worker

An `eval` that reads `dates` or `context` still waits for the start of the run, and so does every `eval` after it. So
`queue` and `worker_selector` cannot read those parameters.

### Preconditions

`eval` of a precondition computes the value that Dagu compares with `expected`:

```yaml
steps:
  - id: report
    preconditions:
      - eval: $(date +%u)
        expected: "1"
    run: ./weekly-report.sh
```

- `eval` needs `expected`, and it cannot stand next to `condition`.
- If `eval` fails, the check fails with an error. This is different from a condition that is not met. There is no
  `default`.
- Dagu uses the value only for this check and does not store it.

## Short step references

A short step reference reads the result of a step by the ID of the step:

| Reference | Value |
| --- | --- |
| `${<id>.output}` | The output that the key `output` of the step captured |
| `${<id>.outputs}` | The outputs that the step published, as JSON |
| `${<id>.exit_code}`, `${<id>.exitCode}` | The exit code |
| `${<id>.stdout}`, `${<id>.stderr}` | The path of the log file |

The words after the dot, such as `output`, are the properties of a step. A longer path reads one field, such as
`${build.output.image}` or `${build.outputs.image}`, by the rules for [JSON variables](#fields-of-json-variables).
When the text of an output holds a JSON object or list, as an output in `$DAGU_OUTPUT_FILE` can, the path reads into it
([Spec 007](007-value-resolution-steps.md#reading-a-part-of-a-value)).

- A step can read only the steps that it depends on, directly or through other steps. A short reference does not add
  the dependency, while `${steps.<id>.outputs.<name>}` does ([Spec 007](007-value-resolution-steps.md)).
- A handler can read every step. The handler `init` cannot, because it runs before the steps. There, `exit_code` is
  `0`, and the other references stay as text.
- When the reference cannot read a step, it reads a JSON variable with the name `<id>`. Without such a variable, the
  text stays as it is.

### Mistakes in short step references

Dagu reports a short step reference only when it is almost certainly a mistake, since the text can also belong to a
variable that only a run has. This DAG has three mistakes:

```yaml
type: graph
params:
  - name: env
    type: string
steps:
  - id: build
    run: ./build.sh
    output: IMAGE
  - id: test
    run: ./test.sh "${build.output}"
  - id: deploy
    depends: build
    run: ./deploy.sh "${params.evn}" "${biuld.output}"
```

`dagu validate` warns about each of them:

- `${build.output}`: `test` does not depend on `build`.
- `${params.evn}`: the DAG does not declare the parameter. The warning suggests `${params.env}`.
- `${biuld.output}`: no step has this ID. The warning suggests `${build.output}`.

Dagu reports an unknown ID only when a similar ID exists. It reports an unknown field only when it knows all fields of
the output:

- for `output` in the object form
- for a step with an `output_schema` that lists its properties and allows no others
- for `outputs` with names that are known before the run

It reports nothing in these cases:

- A parameter, a secret, an environment variable or an output variable has the name `<id>`.
- A step refers to itself.
- The reference is in a DAG-level field or in the handler `init`.

A missing dependency is not reported in a handler, in `key` and `collect` of a `foreach`, in an
[agent DAG](032-agent-dag.md) and in a [build workflow](033-build-workflows.md). An unknown ID is not reported inside
a `foreach`.

### Unknown step properties

A frequent mistake is to leave out `output`. Here `${get_pvc.summary.succeeded}` does not read the step, because
`summary` is not a property of a step:

```yaml
steps:
  - id: get_pvc
    run: echo '{"summary":{"succeeded":2}}'
    output: PVC
  - id: read
    depends: get_pvc
    run: echo "${get_pvc.summary.succeeded}"
```

The text stays as it is, and `dagu validate --show-unresolved` reports it. When the step captures its output, as here,
the notice suggests `${get_pvc.output.summary.succeeded}`.

Dagu gives this notice only for text that goes to a shell or a script interpreter, such as `run`. It gives none inside
a `foreach`, or when a parameter, a secret, an environment variable or an output variable has the name of the step.

## Unresolved references

A reference without a value stays in the text as it is, and the run goes on. This happens to `${params.name}` when
the run has no such parameter, for example. The missing value itself is not an error, neither when Dagu validates the
DAG nor in a run.

There is one exception. A reference to an output that a step did not publish, although the step succeeded, fails the
step with the reference ([Spec 007](007-value-resolution-steps.md#outputs-without-a-value)).

The text that stays can still cause a failure:

- In `run`, the shell sees the text. It can refuse it with an error such as `bad substitution`.
- A field that needs a number, a queue name or an existing path fails, as
  [Fields that can hold references](#fields-that-can-hold-references) describes.
- A `num:` comparison in `expected` fails with an error.
- Inside `foreach`, some unresolved references fail the item ([Spec 018](018-parallel-and-foreach.md#collect)).
- In a run bound to a node, an unknown `${node.<field>}` fails the run
  ([Spec 089](089-node-targeting.md#values-of-the-node)).

### Notices

Dagu reports the references that it cannot resolve as notices. Each notice names the field and the reference. There
are two classes:

- A **defect** is a mistake in the DAG that no run can repair, such as the name of a constant that does not exist.
- A **runtime-only** notice is about a value that only a run can have, such as the ID of the run.

| Where notices appear | Which notices |
| --- | --- |
| `dagu validate` | Defects, as warnings |
| `dagu validate --show-unresolved` | Both classes |
| The DAG editor in the Web UI, and the API that checks a DAG | Both classes, marked as such |
| `warnings` of the MCP tool `dagu_change` ([Spec 022](022-mcp-change-tool.md)) | Defects |

Notices do not change the exit code of `dagu validate`. [Escaped references](#escaped-dagu-references) get no notice.

A run reports only one kind: its log has a warning for each reference to a [step
output](007-value-resolution-steps.md#outputs-without-a-value) that stays as text. The events and the details of the
run have no notices.

### Reasons

| Reason | Class | Meaning |
| --- | --- | --- |
| `unknown_const_name` | Defect | The DAG has no such constant. |
| `unknown_date_name` | Defect | The DAG has no such date. |
| `unknown_context_field` | Defect | `context` has no such field. |
| `unknown_param_name` | Defect | [No run can pass the parameter.](#undeclared-params) |
| `unknown_step_id` | Defect | No step has the ID. |
| `unknown_output_name` | Defect | The step does not publish the output. |
| `self_reference` | Defect | A step reads its own output. |
| `missing_dependency` | Defect | The step does not depend on the step that it reads. |
| `unknown_step_property` | Runtime-only | [The word after the ID is not a property of a step.](#unknown-step-properties) |
| `unknown_env_binding` | Runtime-only | No environment variable with the name is known before a run. |
| `namespace_unavailable` | Both | The field cannot read this kind of reference, or not before a run. |

`namespace_unavailable` is a defect for `${steps.<id>.outputs.<name>}` in a DAG-level field or a handler, and for
`${foreach...}` outside a `foreach`. For other references it is runtime-only. A runtime-only notice about a parameter
has no reason.

### Undeclared params

A run refuses a parameter that its DAG does not take. So Dagu can tell when `${params.<name>}` is a mistake: when the
DAG declares at least one parameter by name, and `<name>` is none of these:

- a parameter of the DAG or of its base config
- a parameter that Dagu passes itself, such as `WEBHOOK_PAYLOAD`

The notice is then a defect, and it suggests a declared name that is similar.

In these cases, the notice is runtime-only:

- The DAG declares no parameter by name.
- Its parameters come from a schema in another file, or from a schema that allows other properties, has
  `patternProperties` or combines several schemas.

A reference in `eval` of a parameter gets no notice.
