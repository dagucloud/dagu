# Spec 064: Dry-Run Step Checks

`dagu dry` goes through a workflow without doing the work of its steps. It shows which steps would run, and warns
about steps that would fail on this computer, for example because a program is missing.

## Example

The workflow `report.yaml` fetches sales data, adds up the totals and publishes them:

```yaml
working_dir: .
steps:
  - id: fetch
    run: ./fetch.sh > sales.csv

  - id: totals
    depends: [fetch]
    run: csvtotals sales.csv > totals.csv

  - id: publish
    depends: [totals]
    action: file.copy
    with:
      source: totals.csv
      destination: published.csv
```

On this computer, the script `fetch.sh` is next to the DAG file, but the program `csvtotals` is not installed. This is
the output of the dry run, shortened:

```text
$ dagu dry report.yaml
WARN msg="Dry run: step may fail on this host" step=totals err="field 'run': command \"csvtotals\" not found on this host"
WARN msg="Dry run: step may fail on this host" step=publish err="field 'with.source': totals.csv: file not found"

dag: report
├─fetch [succeeded]
├─totals [succeeded]
└─publish [succeeded]

Result: Succeeded
```

- The first warning shows a real problem. The step `totals` fails here until someone installs `csvtotals`.
- The second warning is harmless. In a real run, the step `totals` writes `totals.csv` before `publish` reads it. In
  the dry run, no step has written anything.

The exit code is 0, and `sales.csv`, `totals.csv` and `published.csv` do not exist afterwards.

## Scope

This spec defines:

- what a dry run does, and what it leaves out
- what it checks on the host, which is the computer where you call `dagu dry`
- how it reports a problem, and which exit code it has

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `dagu validate`, which checks a DAG file but not the host | [Spec 002](002-yaml-schema.md#command) |
| `dagu test`, which gives scripted results to the steps, and so also tests failures and branches | [Spec 101](101-workflow-tests.md) |
| The option `--scheduled-at`, and the dates that a dry run shows | [Spec 017](017-built-in-run-context.md#choosing-the-scheduled-time), [Spec 097](097-derived-dates.md#previews) |
| The option `--no-reuse`, and what a dry run shows for a DAG with `type: build` | [Spec 033](033-build-workflows.md#decisions) |
| What a dry run checks for `file.*` actions | [Spec 052](052-file.md#dry-run) |
| What a dry run checks for `xlsx.*` actions | [Spec 077](077-xlsx.md#checks-of-dagu-dry) |

## What a dry run does

1. It loads the DAG file and the parameters, and refuses them when they are not valid.
2. It prepares the run. For example, it [reads the secrets](069-secrets-providers.md#when-dagu-reads-a-secret).
3. It goes through the steps in the order of a real run, and evaluates their preconditions. A step whose
   precondition is not met is `skipped`.
4. It checks every other step on this host, and marks it `succeeded`, also after a warning. A step with `approval` and
   a [chat step](114-agent-conversations.md#chat-steps) end as `waiting`.
5. It also checks the handlers of a successful run, such as `handler_on.success`. It ignores their preconditions.

**Commands that do run.** The dry run needs the result of some commands, so it runs them for real:

- the commands in the `eval` of a [parameter](003-value-resolution.md#computed-parameters)
- the commands in [preconditions](023-preconditions.md#command-check-conditions)

Such a command should only look something up, and change nothing.

## What a dry run does not do

- It does not run the command of a step, start a container, send a request or start a child run.
- It does not wait. A [wait step](039-wait.md) ends at once, and a [human task](031-human-task.md#dry-run) asks nobody.
- It does not install the programs that the DAG lists in `tools`.
- It creates no output file and no artifact. It only writes a log file of its own.
- It leaves no run in the history.

## What it checks on this host

| Step | A dry run warns when |
| --- | --- |
| A step with `run` | The shell does not exist. |
| A step with `run` in a Unix-like shell, such as `sh`, `bash` or `zsh`, or a step with `action: exec` | The command does not exist. |
| A `file.*` step that reads a file or a folder | It does not exist. |
| An `xlsx.*` step | A workbook, a sheet or a column that it needs does not exist. |

These rules decide whether a command exists:

- **A name**, such as `csvtotals`, must be a program in `PATH` or a builtin of the shell.
- **A path**, such as `./fetch.sh`, must lead to a file. On Linux and macOS, the file must also be executable. A
  relative path starts in the [working directory](013-step-run.md#working-directory) of the step. Without
  `working_dir`, a dry run looks in the folder of the DAG file instead.

A dry run checks only a part of what a step with `run` can hold:

- **The first word of the command.** In `cat sales.csv | csvtotals`, this is `cat`.
- **A list of commands.** The warning names only the first command that does not exist.
- **A script**, which is a `run` with several lines. The dry run checks its shell, but not its commands.
- **References.** Parameters and environment variables get their values first. A command or a `with` key that refers
  to the output of a step is not checked, because no step has an output.

### Problems before the first step

A real run fails before its first step when Dagu cannot prepare it. A dry run only warns about these problems:

- The `eval` of a parameter fails.
- The path of a `dotenv` file cannot be evaluated.
- The [runtime profile](070-runtime-profiles.md) does not exist or cannot be read.
- A [connection](107-connections.md#admission-checks) that the DAG uses does not exist or does not fit.
- A secret cannot be read.
- The DAG has [`node: required`](089-node-targeting.md#the-key-node), because `dagu dry` gives it no node.

One of these problems can hide another. So start the dry run again after you fix one.

## What the warnings look like

The warnings go to stderr, and the summary of the run goes to stdout. A warning has one of these texts:

| Text | Meaning |
| --- | --- |
| `Dry run: step may fail on this host` | The step that the warning names would fail here now. |
| `Dry run: run may fail on this host` | The run would fail before its first step. |

The error after the text names the problem. For a step, it begins with the key that has the problem, such as
`field 'with.source'`. When a check finds several problems in a step, one warning lists them all. The option `--quiet`
hides the warnings.

### Warnings as JSON

`--format json` prints one JSON object to stdout instead of the summary. For the example above, this is:

```json
{
  "checks": [
    {
      "step": "totals",
      "field": "run",
      "message": "command \"csvtotals\" not found on this host"
    },
    {
      "step": "publish",
      "field": "with.source",
      "message": "totals.csv: file not found"
    }
  ]
}
```

`checks` has one entry for each problem. It is an empty list when there is none.

| Key | Problem of a step | Problem before the first step |
| --- | --- | --- |
| `step` | The name of the step or handler | Empty |
| `field` | The key, such as `with.source`, `shell` or `run`. The second command of a list is `run[1]`. | `params`, `dotenv`, `profile`, `connections`, `secrets` or `nodes` |
| `message` | What is wrong | What is wrong |

Problems before the first step come first. The steps follow in the order of the DAG file. The warnings still go to
stderr.

The default is `--format text`, which prints the summary.

## Which exit code you get

| Code | Meaning |
| --- | --- |
| 0 | The dry run went through the workflow. Warnings and skipped steps do not change this. |
| 1 | The DAG file does not exist, the file, a parameter or an option is not valid, the `eval` of a precondition failed, or the `env_file` of a container does not exist. |

With code 1, stderr has the error, and `--format json` prints no JSON.

Such an `eval` can fail in a dry run although it works in a real run, for example when it reads a file that an earlier
step makes.

A CI job that must fail on a warning can test `checks`:

```sh
dagu dry --format json report.yaml | jq -e '.checks == []'
```

## Why a dry run warns although the real run works

A warning describes this host at this moment. That is why it never fails the dry run. The real run can still work
because:

- An earlier step creates the file or installs the program, as in the [example](#example).
- The real run happens on another host, such as a worker or the server. A dry run always checks the host where you
  call it, also when the DAG has a `worker_selector`.
- The program comes from `tools`, and Dagu installs it before the real run.

## Why the real run fails although a dry run does not warn

- **The command runs somewhere else.** A dry run cannot look into a container, a
  [sandbox](117-sandbox.md#what-stays-the-same) or a computer that a step reaches through SSH.
- **The work itself fails.** The program exists but ends with an error, or a server refuses a request.
- **The dry run does not check this part of the command.** The missing program is
  [not the first word, or it is in a script](#what-it-checks-on-this-host).
- **The step has no `working_dir`.** The real run then starts it in an [empty
  folder](013-step-run.md#working-directory) of the run. There, a path such as `./fetch.sh` leads to no file, although
  the script is beside the DAG file.
- **The DAG has `type: build`.** The dry run shows which steps would run, but checks none of them.
- **An earlier step waits for a person.** A dry run does not check the steps after a step with `approval` or a chat
  step.
- **The step is in a child DAG or a loop.** A dry run does not open the child DAG, and does not check the steps in the
  body of `foreach`.
- **The dry run skipped the step.** A precondition or a [router](040-router-route.md) can depend on the output or on
  a file of an earlier step. A dry run has neither, so it can skip steps that the real run executes. When a
  precondition of the DAG is not met, it checks no step at all.
- **The step runs only after a failure.** No step fails because of a check, so a dry run does not reach
  `handler_on.failure`.
