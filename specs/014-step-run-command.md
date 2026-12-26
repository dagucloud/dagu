# Spec 014: Step Run Command

A step runs a command when its `run` has one line of text, and several commands when `run` is a list. Dagu gives each
command to a shell, such as `bash`. This spec defines how that works, and when a failure inside a command fails the
step.

```yaml
working_dir: /srv/shop
steps:
  - id: collect
    run: ls orders/*.csv | sort > orders.txt
  - id: check
    depends: collect
    run:
      - ./check-orders.sh orders.txt
      - ./count-orders.sh orders.txt
```

- `collect` runs one command. The shell finds the files, connects `ls` with `sort`, and writes `orders.txt`.
- `check` runs two commands, one after the other. When the first one fails, the second one does not start, and the step
  fails.

## Scope

This spec defines:

- what the shell gets, and how to write quotes, pipes and redirects
- how a list of commands runs
- which failures inside a command fail the step
- what happens to programs that a command starts in the background
- which options Dagu adds for each shell, and which shell arguments a step can add
- what is different with PowerShell, `cmd` and `nix-shell`

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The forms of `run`, the choice of the shell and of the working directory, and all reasons for which a step fails | [Spec 013](013-step-run.md) |
| Scripts, which are a `run` with several lines | [Spec 015](015-step-run-script.md) |
| References such as `${params.name}` | [Spec 003](003-value-resolution.md) |
| Environment variables, and who replaces `$NAME` | [Spec 006](006-value-resolution-env.md) |
| The `PATH` that Dagu takes from the login shell of the user | [Spec 109](109-login-shell-path.md) |
| Outputs of a step | [Spec 012](012-step-outputs.md) |
| Masking of secrets in commands, logs and errors | [Spec 069](069-secrets-providers.md#masking) |
| Commands in preconditions | [Spec 023](023-preconditions.md#command-check-conditions) |
| Checking before a run whether a command exists | [Spec 064](064-dry-run-step-checks.md) |
| Commands in a container, over SSH and in a sandbox | [Spec 037](037-docker-run.md), [Spec 042](042-ssh-run.md), [Spec 117](117-sandbox.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. Its **root** is the top level of the file.
- **Command**: the text of a `run` with one line, or one entry of a `run` with a list.
- **Shell**: the program that reads a command and starts the programs in it.
- **Unix-like shell**: `sh`, `bash`, `zsh`, `ksh`, `ash` or `dash`.
- **Exit code**: the number that a program gives back when it ends. 0 means success.

## Running one command

Dagu [replaces the references](013-step-run.md#references-and-shell-syntax-in-run) in the text, and then gives the whole
text to one shell. It never splits the text. So `cd ui && make` runs `make` in the folder `ui`.

- **Shell.** It is the one that the step, the DAG or the host [chooses](013-step-run.md#shell-selection). To start a
  program without a shell, use [`action: exec`](013-step-run.md#forms-of-run) instead of `run`.
- **Directory.** The shell starts in the [working directory](013-step-run.md#working-directory) of the step. Relative
  paths in the command start there.
- **Variables.** The command gets the [environment variables of the step](006-value-resolution-env.md).
- **Programs.** The shell looks for a program such as `make` by its own rules, usually in `PATH`. Dagu does not add the
  working directory to this search. Write `./build.sh` for a program that is there.
- **Startup files.** Dagu does not start a login shell. So `bash` does not read files such as `~/.bash_profile`. When a
  command needs them, add the [shell argument](#shell-arguments) `-l`.

The same text can have different results in two shells. For example, when no file matches, `echo *.tmp` prints `*.tmp`
in `bash` but fails in `zsh`. Set `shell` in the DAG when its commands need a certain shell.

### Line breaks in a value

A command cannot contain a line break. When a reference inserts a value with a line break, the step fails before any
command starts, also in a list:

```text
resolved command text for run contains a line break
```

Pass such a value through an environment variable:

```yaml
params:
  - name: notes
    type: string
steps:
  - id: publish
    env:
      NOTES: ${params.notes}
    run: ./publish.sh --notes "$NOTES"
```

## Quotes and spaces

The shell splits the command into arguments, so its rules for quotes apply. In a Unix-like shell:

| Argument to pass | How to write it |
| --- | --- |
| `two words` | `"two words"` |
| `say "hi"` | `'say "hi"'` |
| `it's` | `"it's"` |
| `*.csv` as text, not as a list of files | `'*.csv'` |
| The value of the variable `NAME`, also when it has spaces or quotes | `"$NAME"` |

Without the quotes around `$NAME`, `sh` and `bash` split the value at its spaces.

**Quotes in YAML.** YAML reads the line before the shell does. Without quotes around the whole text, a colon with a
space after it is a YAML error, and a `#` with a space before it starts a comment. To avoid both, write the command
after `>-`:

```yaml
steps:
  - id: notify
    run: >-
      ./notify.sh --title "Status: ready"
      --channel "#orders"
```

YAML joins these lines with spaces. The result has no line break, so it is one command. After `>` without the `-`, the
text ends with a line break and is a script.

**No quoting at all.** With [`action: exec`](013-step-run.md#forms-of-run), each entry of `args` reaches the program as
one argument. Spaces, quotes, `*` and `|` have no special meaning there.

## Pipes, redirects and other shell syntax

Every syntax of the shell that fits in one line works in a command:

| Syntax | Meaning in a Unix-like shell |
| --- | --- |
| `a \| b` | Sends the output of `a` to `b` |
| `a > file`, `a >> file` | Writes the output to a file, or adds it to the file |
| `a < file` | Reads the input from a file |
| `a && b` | Runs `b` only when `a` succeeds |
| `a \|\| b` | Runs `b` only when `a` fails |
| `a; b` | Runs `b` after `a`. [What happens when `a` fails](#failures-inside-a-command) depends on the shell. |
| `a &` | Runs `a` [in the background](#programs-in-the-background) |

Output that goes to a file is not in the log of the step.

## Failures inside a command

A step fails when the exit code of its shell is not 0. The shell decides which exit code it has when a command
contains several programs.

For a Unix-like shell, this depends on where the shell was chosen:

- **Without `with.shell`**, Dagu starts the shell with the option `-e`. The shell then stops at the first program that
  fails.
- **With `with.shell`**, Dagu does not add `-e`. The shell goes on after a failure, and the last program decides.

In these examples, `false` is a program that always fails:

| Command | Step without `with.shell` | Step with `shell: bash` in `with` |
| --- | --- | --- |
| `false; echo done` | Fails, and does not print `done` | Succeeds |
| `no-such-program; echo done` | Fails, and does not print `done` | Succeeds |
| `false && echo done` | Fails | Fails |
| `false \|\| echo done` | Succeeds | Succeeds |
| `false \| cat` | Succeeds | Succeeds |

To stop at the first failure in a step with `with.shell`, set `shell_args: [-e]`.

Even with `-e`, the shell does not stop when a program before `&&` or `||` fails. So `false && echo a; echo b` prints
`b`, and the step succeeds.

### Failures in a pipe

In a pipe, only the last program counts, also with `-e`. The option `pipefail` of `bash`, `zsh` and `ksh` changes this:

```yaml
steps:
  - id: export
    run: ./export.sh | gzip > orders.csv.gz
    with:
      shell: bash
      shell_args: [-e, -o, pipefail]
```

This step fails when `export.sh` fails. Without `pipefail`, it would succeed with an incomplete file.

## Array form

A list in `run` holds several commands. Dagu runs them in order, and each one gets a shell of its own.

- **First failure.** When a command fails, the later ones do not start, and the step fails with the exit code of this
  command. The error gives its position, as in `command 2 failed: exit status 7`.
- **Nothing carries over in the shell.** Each command starts in the working directory of the step, with the environment
  variables of the step. A `cd` or an `export` in one command has no effect on the next one. Files that a command
  writes stay.
- **Output.** The two log files of the step have the output of all commands, in their order. `output: NAME` stores the
  standard output of all commands.
- **Published outputs.** All commands write to the same file, `DAGU_OUTPUT_FILE`. Dagu reads it after the last command.
  When one of the commands fails, the step publishes nothing from this file.
- **Time limit and retries.** `timeout_sec` is the limit for all commands together. A retry of the step starts again
  with the first command.

Because of the second rule, each command here needs its own `cd`:

```yaml
steps:
  - id: build_ui
    run:
      - cd ui && pnpm install
      - cd ui && pnpm build
```

When commands share a folder, set `working_dir: ui` on the step instead. When they share variables or other shell
settings, write a [script](015-step-run-script.md).

## Programs in the background

In a Unix-like shell, `&` starts a program in the background, and the shell goes on without waiting for it. Two things
then decide about the step:

- **The result** comes from the shell alone. A failure of the background program does not fail the step.
- **The end** comes later when the background program can still write to the log of the step. Dagu then waits for this
  program too, before it runs the next command of a list or ends the step.

So a server that starts with `./server &` keeps the step running until the server ends. When its output goes elsewhere,
as in `./server > server.log 2>&1 &`, the step ends without it. The server then goes on after the step. Later steps
cannot rely on what it has written so far.

When the work belongs to the step, let the shell wait for it:

```yaml
steps:
  - id: convert
    run: './convert.sh & pid=$!; ./report.sh; wait "$pid"'
```

`wait "$pid"` ends with the exit code of `convert.sh`, so the step fails when `convert.sh` fails.

## Shell arguments

`shell_args` adds arguments for the shell, on a [step](013-step-run.md#shell-of-one-step) or in the root of the DAG.
Dagu puts them before its own options, and the command comes last:

| Shell | Options that Dagu adds | Option before the command |
| --- | --- | --- |
| A Unix-like shell | `-e`, but only without `with.shell` | `-c` |
| `powershell`, `pwsh` | `-NoProfile` and `-NonInteractive` | `-Command` |
| `cmd` | None | `/c` |
| `nix-shell` | `-p` for each package, and `--pure` | `--run` |
| Any other program | None | `-c` |

- **Name of the shell.** Only the file name counts, in upper or lower case. `/usr/local/bin/bash` and `bash.exe` both
  count as `bash`.
- **Options that are already there.** Dagu does not add an option that `shell_args` has.
- **Any other program** can be the shell when it accepts a command after `-c`. With `shell: python3`, the command is a
  line of Python. For a program without `-c`, such as `perl`, write a [script](015-step-run-script.md).

`shell_args` cannot contain a command, because the command comes from `run`. The last column is only needed to
understand these errors, which fail the step before the shell starts:

- an argument after `-c`, `-Command`, `/c` or `--run`. One of these can be in `shell_args`, but only as the last
  argument.
- one of these options joined with other text, such as `-cls`, `-Command:ls`, `/cdir` or `--run=ls`
- in a Unix-like shell, `-c` joined with other options, such as `-lc`. Write only `-l`.
- in PowerShell, `-EncodedCommand` or `-File`

## Nix Shell

`nix-shell` runs a command with packages from Nix, which do not need to be installed on the host. `shell_packages` names
them:

```yaml
steps:
  - id: total
    env:
      REPORT: june.json
    run: jq .total "$REPORT"
    with:
      shell: nix-shell
      shell_args: [--keep, REPORT]
      shell_packages: [jq]
```

- **Variables.** With the option `--pure`, Nix removes almost all environment variables, also those of the workflow. The
  option `--keep` of `nix-shell` keeps one, as `REPORT` here.
- **Using the environment of the host.** With `--impure` in `shell_args`, Dagu does not add `--pure`.
- **Failures.** The [rule for Unix-like shells](#failures-inside-a-command) applies: without `with.shell`, the command
  stops at the first program that fails.
- **Other shells** have no packages. A command with `shell_packages` and another shell fails the step before the shell
  starts.

## Commands on Windows

Without a chosen shell, Dagu uses PowerShell on Windows, or `cmd` when there is no PowerShell
([Spec 013](013-step-run.md#shell-selection)). Their syntax differs from the examples above. Three differences matter
most:

| Task | PowerShell | `cmd` |
| --- | --- | --- |
| Reading the variable `NAME` | `$env:NAME` | `%NAME%` |
| Running `b` after the program `a`, also when `a` fails | `a; b` | `a & b` |
| Running `b` only when `a` succeeds | `a && b`, from PowerShell 7 on | `a && b` |

In both shells, Dagu itself [replaces `$NAME`](006-value-resolution-env.md#plain-variables-in-run) when the workflow
sets this variable.

### PowerShell

These rules hold for `powershell` and `pwsh`, on every system, with and without `with.shell`:

- **Errors of PowerShell** end the command and fail the step, unless the command handles them. This includes an error
  from `Write-Error`.
- **Programs that fail**, such as `git`, do not end the command. PowerShell goes on, and only the last program or
  statement decides about the step. In a [script](015-step-run-script.md#powershell), not even the last program does.
- **Exit codes.** When the last program of a command fails, the exit code of the step is 1, whatever the code of the
  program was. To keep its code, end the command with `; exit $LASTEXITCODE`.
- **Text** that the command reads and writes is UTF-8.
- **Profile and questions.** PowerShell does not load the profile of the user, and cannot ask questions.

### `cmd`

Dagu adds nothing that stops `cmd` at the first failure. In `a & b`, a failure of `a` can go unnoticed. Write `a && b`
when it must fail the step.
