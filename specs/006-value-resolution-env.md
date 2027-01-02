# Spec 006: Environment Variables

An environment variable is a text value with a name, such as the address of a server. A workflow sets it once, and its
commands and fields read it by the name. This spec defines where a workflow can set a variable, which value a step
gets, and who replaces `$NAME`: the shell or Dagu.

```yaml
env:
  - SERVICE: api
  - API_HOST: ${env.SERVICE}.internal

steps:
  - id: check
    run: curl "https://$API_HOST/health"
  - id: report
    action: file.write
    with:
      path: report.txt
      content: Checked ${env.API_HOST}
```

In `check`, the shell replaces `$API_HOST` when it runs the command. No shell runs in `report`, so Dagu puts the value
into the text before it writes the file.

## Scope

This spec defines:

- where a workflow can set a variable, and how to write `env`
- which value wins when several places set the same name
- which steps, programs and child runs get a variable
- which variables of the host reach a step
- where the shell replaces `$NAME` and `${NAME}`, and where Dagu does
- forms such as `${NAME:-default}` in the fields that Dagu replaces

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| All kinds of references, which fields can hold them, and the notices about references without a value | [Spec 003](003-value-resolution.md) |
| Parameters | [Spec 005](005-value-resolution-params.md) |
| Outputs of steps, and `${steps.<id>.outputs.<name>}` | [Spec 012](012-step-outputs.md), [Spec 007](007-value-resolution-steps.md) |
| How the shell of a `run` step is chosen | [Spec 013](013-step-run.md#shell-selection) |
| The variables that Dagu sets, and what they hold | [Spec 017](017-built-in-run-context.md) |
| Variables inside `parallel` and `foreach` | [Spec 018](018-parallel-and-foreach.md) |
| Where secrets come from, and how Dagu masks them | [Spec 069](069-secrets-providers.md) |
| Giving a secret to some steps only | [Spec 103](103-step-secrets.md) |
| Runtime profiles | [Spec 070](070-runtime-profiles.md) |
| The `PATH` that the Dagu process takes from the login shell | [Spec 109](109-login-shell-path.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. Its **root** is the top level of the file.
- **Base config**: a file with settings that all DAGs inherit.
- **Host**: the computer on which Dagu runs the step. For a run on a worker, it is the computer of the worker.
- **Worker**: a Dagu process that runs steps on another computer.
- **Child run**: a run of a DAG that a step of another run starts. The other run is its **parent**.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as the
  failure of the run.
- **Reference**: text in a field that stands for a value, such as `${env.NAME}`.
- **Plain variable**: a variable written as `$NAME` or `${NAME}`.

## Where to set a variable

| Place | What it sets |
| --- | --- |
| `env` in the base config | Variables for all DAGs |
| `env` in the root | Variables for all steps |
| `dotenv` in the root | Variables for all steps, from files |
| `params` | One variable for each parameter |
| `secrets` | Variables that Dagu masks in logs |
| A runtime profile | A set of variables that is chosen for a run |
| `env` of a step | Variables for this step |
| `output: NAME` of a step | One variable for later steps, with the output of this step |
| `env` and `env_file` of a `container` | Variables for the programs in this container |
| `pass_env` of a step | Variables for the [child run](#variables-of-a-child-run) that this step starts |

Two more sources need no key: Dagu sets [variables of its own](#variables-that-dagu-sets), and it passes on
[some variables of the host](#which-host-variables-reach-a-step).

### Entries of `env`

`env` is a map, or a list like this one, which can mix both ways to write an entry:

```yaml
env:
  - REGION: eu-west-1
  - SERVICE=api
  - BUCKET: ${env.SERVICE}-${env.REGION}
```

- **Names** contain only letters, digits and `_`, and do not start with a digit.
- **`NAME=value`** ends the name at the first `=`. So `OPTS=a=b` sets `a=b`, and `OPTS=` sets an empty text.
- **Values** are text. YAML can change a value without quotes: `1.50` becomes `1.5`. Put quotes around a value such as
  `"1.50"`, `"0"`, `"false"` or `"null"` to keep it exactly.
- **Order.** Dagu reads the entries from top to bottom, and an entry can use the entries above it. When a name occurs
  twice, the last entry wins.
- **Its own name.** In `LEVEL: ${env.LEVEL}-x`, the reference reads the value that `LEVEL` had before, from a
  [weaker place](#which-value-wins). The same is true for the name of an entry further down. Without such a value, the
  reference stays as text.

What an entry can refer to depends on the place:

| `env` of | An entry can refer to |
| --- | --- |
| The root | Constants, parameters, the variables that Dagu sets for the run, and [host variables](#using-another-host-variable). Not secrets or variables from `dotenv` files. |
| A step | All variables of the run, the outputs of earlier steps, and `PWD`, `DAG_RUN_STEP_NAME` and `DAG_RUN_STEP_REPEAT_INDEX` |
| A container | The same as the root or the step that has the container |

### Files with variables

- **`dotenv`** lists files for the whole run. Dagu first reads the file `.env`, and then the files of the list. It
  skips a file that does not exist.
- **`env_file`** of a container lists files for this container. When a file is missing or cannot be read, the step
  fails. When the container belongs to the root, the run fails.

In both lists, a later file wins over an earlier one. The files use dotenv syntax, with a line `NAME=value` for each
variable. A file cannot refer to variables of the workflow.

### Output variables

`output: NAME` stores what a step prints in a variable:

```yaml
steps:
  - id: version
    run: git describe --tags
    output: VERSION
  - id: publish
    depends: version
    run: ./publish.sh "$VERSION"
```

- The value is the standard output, without spaces and line breaks at its start and end.
- The variable is also set when the step fails. A skipped step sets none.
- Only steps that [depend on the step](#which-steps-get-a-variable) get the variable. Its use does not add the
  dependency.
- The other ways to publish an output, such as the key `outputs`, set no variable
  ([Spec 012](012-step-outputs.md)).

## Which value wins

When several places set the same name, the strongest place wins. This list goes from the weakest to the strongest:

1. the host
2. in a child run: the variables that it [takes over from its parent](#variables-of-a-child-run)
3. `DAG_DIR`, the [folder of the DAG](017-built-in-run-context.md#the-folder-of-the-dag)
4. the default runtime profiles
5. parameters
6. `env` in the root: first the base config, then the DAG
7. `dotenv` files
8. the variables of the runtime profile that is selected for the run
9. in a child run: `pass_env` of the step that started it
10. the variables that Dagu sets for the run, such as `DAG_RUN_ID`
11. secrets: first those of the selected profile, then `secrets` of the DAG
12. the variables that Dagu sets for the step, such as `DAG_RUN_STEP_NAME`
13. output variables of earlier steps
14. `env` of the step
15. the container that the step uses: first `env_file`, then `env`
16. the paths of the files that Dagu creates each time it executes the step, such as `DAGU_OUTPUT_FILE`

Places 1 to 11 set the variables of the run. Places 12 to 16 add to them for one step only.

The same order decides which value `$NAME` and `${env.NAME}` have in the fields of a step.

References must match the name exactly, also in upper and lower case. On Windows, programs treat `Path` and `PATH` as
one variable, and the value from the stronger place wins.

### Variables that Dagu sets

The order above has these results for the names that Dagu uses itself:

| Names | Can the workflow set another value? |
| --- | --- |
| `DAG_NAME`, `DAG_RUN_ID`, `DAG_RUN_LOG_FILE`, `DAG_RUN_WORK_DIR`, `DAG_RUN_ARTIFACTS_DIR`, `DAG_PARAMS_JSON` and other names of the run | Not for the run. A step can, for itself only. |
| `PWD`, `DAG_RUN_STEP_NAME`, `DAG_RUN_STEP_REPEAT_INDEX`, `DAG_RUN_STATUS` | A step can, for itself only. |
| `DAG_DIR` | Yes, for the run or for one step. `${context.paths.dag_dir}` keeps the value of Dagu. |
| `TRACEPARENT`, `TRACESTATE` | A step can, for itself only. When it sets one of them, Dagu sets neither, since the two belong together. |
| `DAG_RUN_STEP_STDOUT_FILE`, `DAG_RUN_STEP_STDERR_FILE`, `DAGU_OUTPUT_FILE`, `DAG_RUN_IDENTITY_TOKEN_FILE` | No |

"A step" here means its `env`, the `env` of its container, or an output variable that it gets. A workflow should use
these names only when it wants to hide the value from Dagu.

The variables of the last row get their values just before the step executes. So `env` of the step cannot refer to
them, but the command can. `DAG_RUN_IDENTITY_TOKEN_FILE` exists only for a step with an
[`oidc` identity](116-workload-identity.md).

### One output variable from several steps

When a step depends on several steps that set the same output variable, Dagu goes through them in this order, and the
last one wins:

1. the steps in `depends`, as written
2. the steps that those depend on, in the same way, and so on

With `depends: [a, b]`, the value of `b` wins over the value of `a`. When `b` depends on `c`, the value of `c` wins
over both. Different names avoid the question.

### Handlers

In a handler, an output variable wins over `env` of the handler. In a step, it is the other way round. Entries in
`env` of a handler cannot refer to output variables, but its command and its other fields can.

## Which steps get a variable

| Set in | Who gets it |
| --- | --- |
| `env`, `dotenv`, `params` or `secrets` in the root, the base config, a runtime profile, the host | All steps and handlers |
| `output: NAME` | The steps that depend on the step, directly or through other steps, and the handlers that run after the steps |
| `env` of a step | This step. For a `foreach` step, also [the steps in it](018-parallel-and-foreach.md). |
| `env` and `env_file` of a container | The programs in this container |

Fields can refer to every variable that their step gets. The program that the step starts does not always get all of
them:

| The program runs | Variables that it gets |
| --- | --- |
| On the host | All variables of the step |
| In the `container` of the step | Those of the image, `env` of the step, and `env_file` and `env` of the container |
| In the `container` of the root | Those of the image, and `env_file` and `env` of the container |
| On another computer, through SSH | None from Dagu |
| In a sandbox | See [Spec 117](117-sandbox.md#environment-and-user) |

To give another variable to such a program, write `${env.NAME}` into its command, or into `env` of the container:

```yaml
env:
  - SERVICE: api
steps:
  - id: build
    container:
      image: node:22
      env:
        - SERVICE: ${env.SERVICE}
    run: node -e 'console.log(process.env.SERVICE)'
```

For a value that you do not control, use `env` of the container, as here, and let the program read the variable. In the
text of a command, the shell can [run a part of the value](003-value-resolution.md#shell-commands).

## Which host variables reach a step

The Dagu process has variables of its own, often with passwords and settings of other programs. A step gets only these
of them:

| Purpose | Linux and macOS | Windows |
| --- | --- | --- |
| Programs | `PATH`, `SHELL`, `LD_LIBRARY_PATH` | `PATH`, `PATHEXT`, `COMSPEC`, `PSMODULEPATH`, `PROGRAMFILES`, `PROGRAMFILES(X86)`, `PROGRAMDATA`, `SYSTEMROOT`, `SYSTEMDRIVE`, `WINDIR` |
| User and folders | `USER`, `HOME`, `TMPDIR`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_CACHE_HOME`, `XDG_STATE_HOME`, `XDG_RUNTIME_DIR` | `USERNAME`, `USERDOMAIN`, `USERPROFILE`, `HOME`, `TEMP`, `TMP`, `APPDATA`, `LOCALAPPDATA` |
| Language, time and terminal | `LANG`, `TZ`, `TERM`, `EDITOR`, `VISUAL` | `TZ` |
| Desktop session | `DISPLAY`, `XAUTHORITY`, `DBUS_SESSION_BUS_ADDRESS` | None |
| SSH agent and Docker | `SSH_AUTH_SOCK`, `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH`, `DOCKER_API_VERSION` | The same, and `SSH_AGENT_PID` |
| Proxy | `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`, and the same names in lowercase | `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY` |
| Names that start with | `DAGU_`, `DAG_`, `LC_`, `KUBERNETES_` | The same |

The URL of a proxy can include a password. Every step can then read it, and Dagu does not mask it in logs.

An operator can add names with `env_passthrough` in the configuration file, and beginnings of names with
`env_passthrough_prefixes`. The variables `DAGU_ENV_PASSTHROUGH` and `DAGU_ENV_PASSTHROUGH_PREFIXES` do the same.

Two groups never reach a step, whatever the configuration says:

- **Credentials of Dagu**, such as `DAGU_AUTH_BASIC_PASSWORD`, `DAGU_SECRETS_VAULT_TOKEN` and `DAGU_ENCRYPTION_KEY`, and
  the API key of an MCP client in `DAGU_MCP_API_KEY`. No field can read them either.
- **Variables that Dagu sets for a run or a step**, such as `DAG_RUN_ID`. When the Dagu process has one, it belongs to
  another run. The step gets the value of its own run.

### Using another host variable

`env` in the root can read every host variable but those two groups. Of the second group, it reads only `PWD`, which a
shell sets too. An entry there gives the variable to all steps:

```yaml
env:
  - AWS_REGION: ${AWS_REGION}
steps:
  - id: sync
    run: ./sync.sh --region "$AWS_REGION"
```

For a password or a token, use `secrets` with the provider `env` instead, so that Dagu masks the value
([Spec 069](069-secrets-providers.md)).

### Host variables in other fields

In most fields of a step, `${env.NAME}` can read the host variables that reach the step, but a plain variable reads no
host variable at all. So `$HOME` in an input of an action stays as text, and `${env.HOME}` gives the folder. To
extend `PATH` in `env` of a step, write `${env.PATH}`.

In these fields, a plain variable can read every host variable except the credentials of Dagu:

- `env`, `dotenv` and `params[].eval` in the root. There, `${env.NAME}` can do so too. `env` reads none of the
  variables that Dagu sets for a run or a step but `PWD`.
- `eval` of a precondition
- `working_dir` of a step
- the numbers of `retry_policy` and `repeat_policy`
- a `condition` that is a command, for a shell in which Dagu [replaces the variables](#plain-variables-in-run), such as
  `fish`
- the command and the arguments of a program that Dagu starts on the host without a shell, as `action: exec` does

## Variables of a child run

A child run has its own variables, from its own DAG and parameters. What it gets from its parent depends on where it
runs:

| The child run runs | It gets from the parent |
| --- | --- |
| In the process of the parent | The variables of the parent run: `env`, `dotenv`, parameters and secrets. With `pass_env`, also the passed ones. |
| On a worker | Only what `pass_env` passes |

A child run never takes over runtime profile values or the variables that Dagu sets, such as `DAG_NAME`. It gets `env`
of the calling step and output variables only through `pass_env`.

The steps of the child run can use the variables from the parent. The root `env` of the child DAG cannot refer to them.

### The key `pass_env`

`pass_env` belongs to a step that runs a child DAG with `dag.run` or `call`:

```yaml
steps:
  - id: version
    run: git describe --tags
    output: VERSION
  - id: deploy
    depends: version
    action: dag.run
    with:
      dag: deploy-service
    pass_env: [VERSION, REGION]
```

| Value | What it passes |
| --- | --- |
| A list of names | The listed variables, with the values that the step sees. They can come from `env` of the step and from output variables. |
| `true` | The variables of the run that come from `env` and `dotenv`. No parameters, secrets, runtime profile values or host variables, and nothing that only the step sees. |
| `false`, or no `pass_env` | Nothing |

- `pass_env` adds variables and never removes any. A list does not hide the other variables from a child run in the
  process of the parent.
- A passed variable wins over `env` of the child DAG.
- A listed name without a value gives a warning in the log. The child run starts without this variable.
- A listed host variable is passed only when it [reaches the step](#which-host-variables-reach-a-step).
- With `parallel`, every child run gets the same variables.
- To pass a parameter of the parent, prefer `with.params`. The child DAG then declares it.

These entries are errors when Dagu loads the DAG:

- `pass_env` on a step without a child run, or with `dag.enqueue`
- a name that is not a [valid name](#entries-of-env), or that starts with `_DAGU_`
- a name that [Dagu sets itself](#variables-that-dagu-sets), except `TRACEPARENT` and `TRACESTATE`
- a name from `secrets` of the DAG

`PATH` and the variables of the key `tools` (`AQUA_*` and `DAGU_TOOLS_MANIFEST`) belong to the host of the parent. Dagu
does not pass them, and logs a warning when a list names one.

### Secrets for a child run

`pass_env` never passes a secret. When a listed name turns out to be a secret only during the run, for example from a
runtime profile, the step fails.

A child DAG that needs a secret lists it in its own `secrets`. The child run then gets it on every host, and masks it.

### Child runs that go on later

Dagu does not store the passed variables with the child run. When the step of the parent runs again, it passes them
again.

A child run that goes on by itself does not get them again. This happens after an approval or a push-back of one of
its steps, or when it resumes an agent session. References to the variables then stay as text. When a child run can
wait like this, pass the value as a parameter.

## Who replaces a variable: the shell or Dagu

| Written as | In `run` | In all other fields that can hold references |
| --- | --- | --- |
| `$NAME`, `${NAME}` | The shell, while the command runs | Dagu, before it uses the field |
| `${env.NAME}` | Dagu, before the command starts | Dagu, before it uses the field |

[Spec 003](003-value-resolution.md) lists the fields that can hold references. `$env.NAME` without braces is not a
reference, and neither is `$env:NAME` of PowerShell.

A [`condition` that is a command](023-preconditions.md#command-check-conditions) follows the rules for `run`, here and
in the sections below. A `condition` with `expected` is one of the other fields.

The difference shows in `run` when the script changes the variable:

```yaml
env:
  - STAGE: dev
steps:
  - id: show
    run: |
      STAGE=prod
      echo "$STAGE ${env.STAGE}"
```

This step prints `prod dev`.

A variable without a value has different results too:

| Written as | Without a value |
| --- | --- |
| `$NAME`, `${NAME}` in `run` | Empty, as the shell defines it |
| `$NAME`, `${NAME}` in another field | The text stays as it is |
| `${env.NAME}` | The text stays as it is. In `run`, most shells then fail with `bad substitution`. |

### Plain variables in `run`

Dagu leaves `$NAME` and `${NAME}` in the command for the shell. So the shell decides about quotes, defaults such as
`${NAME:-default}`, and all its other forms. This holds for `sh`, `bash`, `zsh`, `ksh`, `ash`, `dash` and `nix-shell`,
on the host and in a [sandbox](117-sandbox.md).

In these cases, Dagu replaces a plain variable in `run` itself:

| Case | What Dagu does |
| --- | --- |
| `"${NAME}"` inside single quotes or a here-document | Replaces it, but not a secret. See [below](#single-quoted-environment-references). |
| A value that is a simple path in the home folder, such as `~/data`, for a variable without quotes | Replaces the variable, but not a secret, so that the shell can expand `~` |
| Another shell or interpreter, such as PowerShell, `cmd`, `fish` or `python3` | Replaces every variable that the workflow sets, also secrets |
| A command in a container, or on another computer through SSH | Replaces every variable that the workflow sets, also secrets. The rest stays for the shell there. |

In the last two cases, a host variable is never put into the command.

For another interpreter, the safest way to read a variable is the way of the language, such as
`os.environ["NAME"]` in Python. Dagu then writes nothing into the script.

A script that starts with a line such as `#!/usr/bin/env python3` differs when no other interpreter is chosen in the
workflow: nobody replaces `$NAME` in it, as long as the default shell of the host is one of the shells above.

### Plain variables in other fields

Outside `run`, Dagu replaces each plain variable that the workflow sets. Host variables have
[their own rules](#host-variables-in-other-fields). No shell sees the field afterwards, so a variable without a value
reaches the program as text:

```yaml
steps:
  - id: print
    action: exec
    with:
      command: /usr/bin/printf
      args: ["%s", "${MISSING}"]
```

This step prints `${MISSING}`.

A backslash keeps a plain variable: `\$NAME` gives the text `$NAME`. In `run`, the backslash stays for the shell. In
[path fields](003-value-resolution.md), it is a part of the path.

### Single-quoted environment references

As in a shell, single quotes keep a plain variable as text, in `run` and in all other fields. They do not keep
`${env.NAME}`. When `CITY` is `Oslo`:

| Text in the field | Result |
| --- | --- |
| `'$CITY'`, `'${CITY}'`, `'{"city":"$CITY"}'` | The text stays as it is |
| `'{"city":"${CITY}"}'` | `'{"city":"Oslo"}'` |
| `'{"city":"${env.CITY}"}'` | `'{"city":"Oslo"}'` |

The second row is an exception for JSON in commands: Dagu replaces `"${NAME}"`, with braces and directly between
double quotes, also inside single quotes. In `run`, it does the same in a here-document.

```yaml
steps:
  - id: notify
    env:
      - TITLE: Friday's report
    run: |
      curl -d '{"title":"${TITLE}"}' https://example.com/hook
```

- **The value is data.** For `"${NAME}"` in `run`, Dagu writes the value so that the JSON stays valid and the shell
  runs no part of the value. An apostrophe does not end the single quotes. For `${env.NAME}`, Dagu inserts the value as
  it is, and an apostrophe breaks the command.
- **Another shell** that gets the text can run a part of the value. In `bash -c 'echo "${NAME}"'`, write `"$NAME"`
  without braces, so that this shell reads the variable itself.
- **Secrets.** Where [the shell reads plain variables](#plain-variables-in-run), Dagu does not replace `"${NAME}"` with
  a secret. End the single quotes around it, so that the shell reads it: `'{"token":"'"${TOKEN}"'"}'`. In a container,
  through SSH and in another interpreter, Dagu does replace it, and the value becomes a part of the text.
- **Quotes of YAML** do not count. In `content: '$CITY'`, YAML removes the quotes, and Dagu replaces the variable.
- **Apostrophes in a sentence** count as quotes. In `don't tell $CITY it's late`, the variable stays as text. Write
  `${env.CITY}` there.

## Forms with an operator

In a field in which Dagu replaces plain variables, it also understands these forms of the shell. In `run`, the shell
handles them.

| Form | Result when `NAME` has a value | Result when `NAME` is empty |
| --- | --- | --- |
| `${NAME:-word}` | The value | `word` |
| `${NAME-word}`, `${NAME?word}`, `${NAME=word}` | The value | Empty |
| `${NAME:+word}` | `word` | Empty |
| `${NAME+word}` | `word` | `word` |
| `${NAME:?word}`, `${NAME:=word}` | The value | The text stays as it is |
| `${NAME:offset}`, `${NAME:offset:length}` | A part of the value | Empty |
| `${#NAME}` | The number of characters | `0` |
| `${NAME#pattern}`, `${NAME##pattern}` | The value without the shortest or the longest match at its start | Empty |
| `${NAME%pattern}`, `${NAME%%pattern}` | The value without the shortest or the longest match at its end | Empty |

**A variable that does not exist** differs from the shell: the whole text stays as it is, also for
`${MISSING:-default}`. To use a default, set the variable to an empty text first, for example in the root `env`.

- **Parts.** `offset` starts at `0`. A negative `offset`, written after a space as in `${NAME: -3}`, counts from the
  end. A negative `length` leaves out as many at the end. Both count bytes, so use them only for ASCII text.
- **Patterns** use the wildcards of the shell, such as `*` and `?`. They are not regular expressions, and do not search
  for files. An invalid pattern removes nothing.
- **`word` and `pattern`** can refer to other variables. Write `$OTHER`, not `${OTHER}`. Dagu runs no command in them:
  with a command, all forms with an operator in the field stay as text.
- **`:?` and `:=`.** They neither fail the step nor set the variable. When `NAME` is empty, all other forms with an
  operator in the same field stay as text too.
- `${NAME/old/new}` replaces the first match, and `${NAME//old/new}` every match. Other forms of the shell, such as
  `${NAME^^}`, are not supported.

These places replace plain variables but leave forms with an operator as text: fixed values in `output` and
`stdout.outputs`, and commands over SSH without a chosen shell.

## Secrets in commands and fields

A secret is a variable like any other. What matters is whether its value becomes a part of the text:

```yaml
secrets:
  - name: API_TOKEN
    provider: env
    key: PROD_API_TOKEN
steps:
  - id: call_api
    run: ./call-api.sh
```

- **As a variable.** Here the script reads `API_TOKEN` from its environment. The value is never in the command.
- **`$API_TOKEN` in `run`.** Dagu does not write the value into the command, but the shell does when it starts a
  program with it. Other users of the host can see the arguments of a program.
- **`${env.API_TOKEN}`, and each plain variable that Dagu replaces.** The value becomes a part of the command or the
  field. It then goes wherever that text goes, such as to another computer or a service.

Dagu masks secrets in its logs, as [Spec 069](069-secrets-providers.md) defines. It cannot protect a value in a
program, a container or a remote service that receives it.

## Validation

These mistakes are errors when Dagu loads the DAG:

- an `env` that is neither a map nor a list
- an entry in a list that has no `=` and is not a map
- a name in `env` that is not [valid](#entries-of-env)
- a secret whose name starts with `DAGU_`, or is a name with `DAG_` that [Dagu sets](017-built-in-run-context.md),
  such as `DAG_RUN_ID`, other than `DAG_DIR`
- the mistakes in `pass_env` that [its section](#the-key-pass_env) lists

A variable without a value is never an error, since many values exist only in a run.
[Spec 003](003-value-resolution.md) defines the notices about them. A plain variable without a value gets a notice only
in `env`.
