# Spec 023: Preconditions

`preconditions` lists conditions for a step or for a whole run. Dagu checks them first. When one of them is not met,
Dagu skips the step, or ends the run before its first step.

This DAG deploys only to production:

```yaml
params:
  - name: environment
    type: string
    default: staging
steps:
  - id: build
    run: ./build.sh
  - id: deploy
    depends: build
    preconditions:
      - condition: ${params.environment}
        expected: production
    run: ./deploy.sh
```

- When `environment` is `production`, the condition is met, and `deploy` runs.
- With any other value, the condition is not met. `deploy` does not run, and gets the status `skipped`.

A skipped step is not a failure. In both cases, the run is `succeeded` when the steps that run succeed.

## Scope

This spec defines:

- how to write a condition, how to combine several, and how to turn one around
- how Dagu compares a value, and how it uses a command as a condition
- what happens to a step, to the steps after it and to the run when a condition is not met
- how an error differs from a condition that is not met
- which conditions Dagu checks again in a retry

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Choosing between several steps, and when a router is better than `preconditions` | [Spec 040](040-router-route.md#router-or-preconditions) |
| Waiting until a file exists or a time has come | [Spec 039](039-wait.md) |
| Repeating a step until a condition is met. It uses the conditions that this spec defines. | [Spec 075](075-repeat-policy.md) |
| References such as `${params.environment}` | [Spec 003](003-value-resolution.md) |
| Environment variables | [Spec 006](006-value-resolution-env.md) |
| How Dagu runs the commands in `eval` | [Spec 011](011-dynamic-evaluation.md) |
| The status of steps and runs, and retries | [Spec 013](013-step-run.md) |
| Conditions in a dry run, and in a workflow test | [Spec 064](064-dry-run-step-checks.md), [Spec 101](101-workflow-tests.md#preconditions) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Attempt**: one pass through a run. A retry of the run starts a new attempt.
- **Handler**: a step under `handler_on`, which runs before the other steps (`init`) or after an event, such as the
  failure of the run.
- **Child run**: a run of a DAG that a step of another run starts.
- **Condition**: one entry of `preconditions`.
- **Value match**: a condition that compares a value with `expected`.
- **Command check**: a condition that runs a command and looks at its exit code.

## Writing a condition

`preconditions` can stand in the root of the DAG, in a step of any kind and in a handler. It is a list, and each entry
takes these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `condition` | string | The value to compare, or the command to run. |
| `eval` | string | A value to compare that Dagu computes with a command. It takes the place of `condition`. |
| `expected` | string | What the value must be. See [Expected value](#expected-value). |
| `negate` | boolean | `true` [turns the condition around](#turning-a-condition-around). The default is `false`. |

The key `expected` decides what Dagu does with `condition`:

- With `expected`, the entry is a [value match](#value-match-conditions).
- Without it, the entry is a [command check](#command-check-conditions). Dagu runs the text of `condition` as a command.

A command check can also be a plain text. When it is the only condition, it needs no list. These two mean the same:

```yaml
preconditions: test -f ready.flag
```

```yaml
preconditions:
  - condition: test -f ready.flag
```

An empty list means that there are no conditions.

### Several conditions

All conditions must be met. This step runs only in production, and only when the file exists:

```yaml
steps:
  - id: deploy
    preconditions:
      - condition: ${params.environment}
        expected: production
      - condition: test -f release.tar.gz
    run: ./deploy.sh
```

- **Order.** Dagu checks the conditions in the order of the list. It checks all of them, also after one that is not met.
  So every command in the list runs.
- **Alternatives.** There is no key for "one of these". Use a pattern such as `re:^(staging|production)$`, or `||` in a
  command.
- **No shared data.** A condition cannot read what the command of another condition printed.

### Turning a condition around

With `negate: true`, a condition is met when it would otherwise not be met:

```yaml
steps:
  - id: publish
    preconditions:
      - condition: test -f maintenance.lock
        negate: true
    run: ./publish.sh
```

`publish` runs when the file `maintenance.lock` does not exist, and is skipped when it exists.

`negate` does not change an [error](#not-met-or-an-error). An error stays an error.

## Value-match conditions

A value match compares the text in `condition` with `expected`. Dagu first replaces the references in `condition`, as
[Spec 003](003-value-resolution.md) defines. It also replaces variables such as `$REGION`, as
[Spec 006](006-value-resolution-env.md#who-replaces-a-variable-the-shell-or-dagu) defines.

The result is data, and Dagu never runs it. So `$(date)`, `|`, `*` and quotes are ordinary characters here.

A reference without a value [stays in the text as it is](003-value-resolution.md#unresolved-references). Dagu then
compares this text with `expected`. This is not an error, unless `expected` asks for a number.

### Expected value

`expected` has one of three forms:

| Form | The condition is met when | Example |
| --- | --- | --- |
| Plain text | One line of the value is exactly this text. | `production` |
| `re:` and a regular expression | The expression fits a part of one line of the value. | `re:^v\d+$` |
| `num:`, an operator and a number | The whole value is a number, and the comparison is true. | `num:>=0.8` |

These examples show the differences:

| Value | `expected` | Result |
| --- | --- | --- |
| `production` | `prod` | Not met. Plain text must be the whole line. |
| `production` | `Production` | Not met. Upper and lower case count. |
| `production` | `re:^prod` | Met |
| `ready` with a space before it | `ready` | Not met. Spaces count. |
| The lines `alpha` and `beta` | `beta` | Met. One line is enough. |
| The lines `alpha` and `beta` | `re:alpha.*beta` | Not met. The expression sees one line at a time. |
| An empty text | `re:^$` | Met |
| `0.85` | `num:>=0.8` | Met |
| `n/a` | `num:>=0.8` | [Error](#not-met-or-an-error). The value is not a number. |

**Quotes.** `expected` must be a text. Put quotes around values such as `"true"`, `"1"` and `"1.10"`. Without them, YAML
reads a boolean or a number, which is a validation error.

**References.** `expected` stays as written. Dagu replaces no reference in it and runs no command. The only exception
is [the number after `num:`](#numbers).

**Empty values.** `expected` itself cannot be empty. To ask for an empty value, write `re:^$`.

**Regular expressions.** They use the [syntax of Go](https://pkg.go.dev/regexp/syntax). Upper and lower case count,
unless the expression starts with `(?i)`. Without `^` and `$`, an expression also fits in the middle of a line.

**Several lines with `negate`.** The condition is met only when no line fits.

### Numbers

This step runs only when an earlier step was confident enough. `classify.sh` prints JSON, such as
`{"confidence": 0.93}`:

```yaml
steps:
  - id: classify
    run: ./classify.sh
    output: RESULT
  - id: accept
    depends: classify
    preconditions:
      - condition: ${RESULT.confidence}
        expected: num:>=0.8
    run: ./accept.sh
```

- **Operators.** They are `>`, `>=`, `<` and `<=`. To ask for one exact value, use plain text.
- **Spaces** around the operator, the number and the value do not matter.
- **The value** must be a single number, such as `42`, `-0.5` or `1e6`. Anything else is an error, for example an empty
  value, `12%`, `NaN` or several lines. So a wrong value never passes as "not met".
- **The number** can be a reference, such as `num:>=${params.limit}`. It must then be one reference and nothing else:
  `num:>=0.${params.digits}` is a validation error.

Two kinds of references do not work as the number, and are validation errors:
[short step references](003-value-resolution.md#short-step-references) such as `${classify.output}`, and
[fields of JSON variables](003-value-resolution.md#fields-of-json-variables) such as `${RESULT.confidence}`. Both work in
`condition`.

### Comparing the output of a command

`eval` computes the value with a command. This step runs only on Mondays:

```yaml
steps:
  - id: weekly_report
    preconditions:
      - eval: $(date +%u)
        expected: "1"
    run: ./weekly-report.sh
```

Dagu first replaces the references in `eval`. Then it runs each command in `$( )` or backticks, and puts its output in
the text, without the spaces and line breaks around it. [Spec 011](011-dynamic-evaluation.md) defines the details.

- `eval` always needs `expected`.
- The commands use the [same shell, directory and variables](#where-the-command-runs) as a command check.
- A command that fails is an [error](#not-met-or-an-error). It does not mean "not met".
- A command must be quick. Dagu ends it after a few seconds, which is an error too.

## Command-check conditions

A condition without `expected` is a command. Its exit code decides:

| The command | The condition is |
| --- | --- |
| Exits with 0 | Met |
| Exits with any other code | Not met |
| Does not exist or cannot start | Not met |

```yaml
steps:
  - id: report
    preconditions:
      - condition: test -f orders.csv && grep -q complete status.txt
    run: ./report.sh
```

The command gets the same [shell](013-step-run.md#shell-selection) as `run`, and the same rules decide who replaces what.
Dagu replaces references such as `${params.region}`. It leaves `$REGION`, `$( )`, `&&` and pipes to the shell, with
[a few exceptions](006-value-resolution-env.md#plain-variables-in-run) for `$REGION`.

A value that you do not control goes into `env`, and the command reads it from a quoted variable:

```yaml
params:
  - name: branch
    type: string
steps:
  - id: deploy
    env:
      BRANCH: ${params.branch}
    preconditions:
      - condition: git show-ref --verify --quiet "refs/heads/$BRANCH"
    run: ./deploy.sh "$BRANCH"
```

- **Mistakes look like "no".** Dagu cannot tell a misspelled command from a command that answers "no". Both skip the
  step. With `negate: true`, both let it run. When a failing command must be an error, use
  [`eval`](#comparing-the-output-of-a-command).
- **A missing `expected`.** `condition: ${params.enabled}` alone does not compare anything. It runs the value of the
  parameter as a command, and an empty value counts as met.
- **Values from outside.** Dagu inserts the value of a reference as it is, so the shell can run a part of it as code.
  Use a reference only for a value that cannot hold anything unexpected, such as a number or a parameter with `enum`.
  Read any other value from a quoted variable, as above, or compare it [with `expected`](#expected-value). A quoted
  variable does not help in another shell such as `fish` ([Spec 003](003-value-resolution.md#shell-commands)).
- **A command in a variable.** In `condition: $CHECK`, the shell splits the value at its spaces, if at all, and does not
  read `&&`, pipes or quotes in it. Write `${env.CHECK}` to run the value as a command.
- **Output.** Dagu ignores what the command prints. It is not in the log of the step, and it is not an output. The
  `until` condition of a `harness.run` step is an exception ([Spec 075](075-repeat-policy.md#failed-check-output)).

### Where the command runs

| What it gets | Condition of a step | Condition in the root of the DAG |
| --- | --- | --- |
| Shell | The [shell of the step](013-step-run.md#shell-selection) | The `shell` of the DAG, or else the default shell |
| Directory | The [working directory](013-step-run.md#working-directory) of the step | The directory of a step without its own `working_dir` |
| Variables | The [environment variables](006-value-resolution-env.md) that the step gets | The variables of the run, but none that belong to a step |

- **A new directory.** Dagu creates a missing `working_dir` of a step only after the conditions. Until then, a command
  check in it is not met.
- **Containers and other hosts.** The command runs on the host of the run, even when the step runs in a container, in a
  [sandbox](117-sandbox.md) or over SSH.
- **`action: exec`** uses no shell. In such a step, the whole text is the path of one program, and Dagu starts it
  without arguments.

## Conditions of a step

### When Dagu checks them

Dagu checks the conditions when the step is about to start, after the steps that it depends on.

- **Outputs of earlier steps.** A condition can read them. A reference such as `${steps.classify.outputs.label}` makes
  the step [wait for the other step](007-value-resolution-steps.md#inferred-dependencies). All other references do not,
  so name the other step in `depends`.
- **Once.** Dagu does not check the conditions again before a retry of the `retry_policy` or a repetition of the
  `repeat_policy`.
- **Time limits.** The `timeout_sec` of the step does not limit the check. The one of the DAG does.

### Step-level status effects

When a condition is not met:

- The step does not start, and gets the status `skipped`.
- It publishes no outputs, and is neither retried nor repeated.
- The run goes on, and can still be `succeeded`, even when every step is skipped.
- The steps that depend on it are [skipped too](#steps-after-a-skipped-step).

There is one exception. Dagu masks the secrets in the outputs that it stores. When a condition reads such a stored
output, for example in a retry, the step [fails](069-secrets-providers.md#when-the-step-fails), and is not skipped.

### Steps after a skipped step

A step that depends on a skipped step is skipped too, and so are the steps after it. This also holds when it depends on
other steps that succeeded. In a DAG with `type: chain`, all later steps are skipped.

To let the later steps run, set `continue_on: skipped` on the step with the condition:

```yaml
steps:
  - id: build
    run: ./build.sh
  - id: scan
    depends: build
    preconditions:
      - condition: ${params.scan}
        expected: "true"
    continue_on: skipped
    run: ./scan.sh
  - id: deploy
    depends: scan
    run: ./deploy.sh
```

`deploy` runs after `scan`, and also when `scan` is skipped.

The outputs of the skipped step have no value then. A reference to one stays in the text as it is, which can make the
later step fail ([Spec 003](003-value-resolution.md#unresolved-references)).

To run one of two branches and then a step that joins them, use a
[router](040-router-route.md#steps-after-a-step-that-is-not-chosen).

### Conditions of a handler

A handler can have conditions too. When they are not met, the handler is `skipped`, and the status of the run does not
change.

## Conditions of the whole DAG

`preconditions` in the root of the DAG decides about the whole run:

```yaml
working_dir: /srv/import
preconditions: test -f orders.csv
steps:
  - id: import
    run: ./import.sh
```

When `/srv/import/orders.csv` does not exist, no step runs, and the run is `aborted`.

Dagu checks these conditions before `handler_on.init` and before the first step. They can use parameters and the
variables of the run. They cannot use outputs, because no step has run.

The check happens once in each attempt. So Dagu checks again in a retry, and also when a run
[goes on after a person has answered](031-human-task.md#what-a-continued-run-does-again).

### DAG-level status effects

When a condition is not met:

- The run gets the status `aborted`.
- No step starts, and `handler_on.init` does not run.
- `handler_on.abort` and `handler_on.exit` run, as after [every aborted run](013-step-run.md#handler-for-each-status).
- `dagu start` exits with 0, because this is not a failure.

**In a child run.** The child run is `aborted`, and the `dag.run` step that started it is `skipped`. The steps after it
follow the rules for [a skipped step](#steps-after-a-skipped-step), and `continue_on: skipped` works too. A step with
`parallel` fails instead ([Spec 018](018-parallel-and-foreach.md#when-a-child-run-fails)).

## Not met or an error

"Not met" is an answer: Dagu checked the condition, and the result is no. An error means that Dagu got no answer, for
example because it cannot compare the value. The two have different effects:

| What it affects | Not met | Error |
| --- | --- | --- |
| The step, for a condition of a step | `skipped` | `failed` |
| The run, for a condition of a step | Goes on, and can succeed | `failed`, as [after any failed step](013-step-run.md#failed-steps-and-run-status) |
| The run, for a condition in the root of the DAG | `aborted` | `failed` |
| The result with `negate: true` | Met | Still an error |

These are errors:

- a command in `eval` that exits with a code other than 0, or that takes longer than a few seconds
- with `num:`, a value that is not a number
- with `num:`, a reference that gives no number, or has no value
- a command in `eval` that cannot start, for example because its [working directory](013-step-run.md#working-directory)
  does not exist

Everything else that is not a match is "not met". This includes a command check whose command fails or does not exist.

- **Several conditions.** When one is an error and another is not met, the error decides, in any order.
- **No retry.** The `retry_policy` of the step does not check the conditions again after an error.
- **Stops and timeouts.** When the run is stopped, or reaches the timeout of the DAG, during a check, the result is
  neither of the two. The step with the condition is `aborted`, and the run ends as
  [Spec 013](013-step-run.md#failed-steps-and-run-status) defines.
- **Finding the reason.** The run details and the log of the run show for each condition why it was not met, or what the
  error was.

## Conditions in a retry

| Retry | Conditions in the root of the DAG | Conditions of steps |
| --- | --- | --- |
| Whole run | Checked again | Checked for the steps that run. A step that was skipped stays skipped. |
| `--step` | Checked again | Checked for the step, and with `--downstream` for the steps after it |
| `--step` with `--bypass-preconditions` | Checked again | Not checked for the steps that run again |

The table is about a run that has ended. A [retry in a running run](036-mcp-execute-tool.md#step-retries-in-a-running-run)
belongs to the same attempt, so Dagu does not check the conditions in the root of the DAG again.

This command runs a step that was skipped, whatever its conditions say:

```sh
dagu retry --run-id 20260101_120000 --step deploy --bypass-preconditions release.yaml
```

[Spec 013](013-step-run.md#retrying-from-a-step) defines these options, and their fields in the API.

## Conditions for all steps

`preconditions` under `defaults` applies to every step of the DAG:

```yaml
defaults:
  preconditions:
    - condition: ${params.environment}
      expected: production
steps:
  - id: migrate
    run: ./migrate.sh
  - id: notify
    preconditions: test -f subscribers.txt
    run: ./notify.sh
```

`migrate` has one condition. `notify` has two: the one of `defaults`, and then its own.

- A step cannot remove the conditions of `defaults`, not even with an empty list.
- They apply to handlers too. In this DAG, a `handler_on.failure` would run only in production.

## Conditions that are not valid

These are validation errors:

- `preconditions` that is neither a text nor a list. A single condition with keys needs the `-` of a list too.
- an entry that is neither a text nor a map
- an entry with both `condition` and `eval`, or with neither
- `eval` without `expected`
- a `condition`, `eval` or `expected` that is not a text, is empty, or has only spaces
- a `negate` that is not `true` or `false`
- any other key, such as the older `command`
- `re:` without a valid regular expression
- `num:` that is not followed by one of the four operators and a number or a single reference

Validation runs no command. It does not check whether a command exists, or whether its shell syntax is correct. A
reference without a value is at most a [notice](003-value-resolution.md#notices), also in `num:`.
