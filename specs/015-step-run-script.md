# Spec 015: Step Run Script

A step runs a script when its `run` has several lines. Dagu gives the whole text to one shell, such as `bash`, or to
another program, such as Python. This spec defines how that works, and when a line that fails also fails the step.

```yaml
working_dir: /srv/shop
steps:
  - id: pack
    run: |
      day=$(date +%F)
      cd orders
      for file in *.csv; do
        ../check-order.sh "$file"
      done
      tar -czf "../packed-$day.tar.gz" *.csv
  - id: count
    depends: pack
    run: |
      #!/usr/bin/env python3
      from pathlib import Path
      files = list(Path("orders").glob("*.csv"))
      print(f"{len(files)} files packed")
```

- `pack` is a shell script. One shell runs all lines, so the variable `day` and the `cd` hold for the lines after them.
  When `check-order.sh` fails for one file, the script stops, and the step fails.
- `count` is a Python script, because its first line names Python. It starts in `/srv/shop` again, because each step
  starts a new program.

## Scope

This spec defines:

- when a `run` is a script
- what happens when a line of a script fails
- how to write a script in another language
- which files a script finds, and what `$0` is
- which options Dagu adds for each shell, and which shell arguments a script refuses
- what is different for scripts in PowerShell and `cmd`

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The choice of the shell and of the working directory, the standard input, and all reasons for which a step fails | [Spec 013](013-step-run.md) |
| Commands with one line, lists of commands, and rules that hold for scripts too, such as those for pipes and [programs in the background](014-step-run-command.md#programs-in-the-background) | [Spec 014](014-step-run-command.md) |
| References such as `${params.name}` | [Spec 003](003-value-resolution.md) |
| Environment variables, and who replaces `$NAME` | [Spec 006](006-value-resolution-env.md) |
| Outputs of a step | [Spec 012](012-step-outputs.md) |
| Files that a run takes along, also to another host | [Spec 035](035-file-dependencies.md) |
| Masking of secrets in logs and errors | [Spec 069](069-secrets-providers.md#masking) |
| Actions that run Python or JavaScript without `run` | [Spec 060](060-node-script.md), [Spec 061](061-python-script.md), [Spec 078](078-js-run.md) |
| Scripts in a container, over SSH and in a sandbox | [Spec 037](037-docker-run.md), [Spec 042](042-ssh-run.md), [Spec 117](117-sandbox.md) |

## Terms

- **DAG**: a workflow, written in a YAML file. Its **root** is the top level of the file.
- **Script**: the text of a `run` that contains a line break.
- **Interpreter**: the program that runs a script, such as `bash` or `python3`.
- **Shell**: an interpreter for commands, such as `bash` or PowerShell.
- **Unix-like shell**: `sh`, `bash`, `zsh`, `ksh`, `ash` or `dash`.
- **Exit code**: the number that a program gives back when it ends. 0 means success.

## When `run` is a script

`run` is a script when its text still has a line break after YAML has read it. The sign after `run:` decides what YAML
does with the lines below it:

| Sign | What YAML does | Result |
| --- | --- | --- |
| `\|` | Keeps all line breaks | A script, also with a single line |
| `\|-` | Keeps all line breaks except the last one | A script. With a single line, a command. |
| `>` | Joins the lines, and ends the text with a line break | A script with one line |
| `>-` | Joins the lines | A command |
| None, as in `run: make build` | Joins the lines, if there are several | A command |

Use `|` for a script. The interpreter then gets the lines as they are in the file, without their common indentation.

An empty line, or a line with more indentation, stays a line of its own after `>` and `>-`. The text then has several
lines, and is a script.

An entry of a list [cannot be a script](013-step-run.md#forms-of-run).

## Running a script

Dagu [replaces the references](013-step-run.md#references-and-shell-syntax-in-run) in the text, and then gives the whole
text to one interpreter. This is the [shell of the step](013-step-run.md#shell-selection), unless the
[first line](#shebang) of the script names another one.

- **Lines belong together.** A `cd`, a variable, a function or an option such as `set -u` holds for all later lines. It
  ends with the script. To give a value to a later step, publish an [output](012-step-outputs.md).
- **Shell syntax.** Loops, functions and all other syntax of the shell work.
- **Arguments.** The script gets no arguments, so `$1` is empty outside a function. When the DAG has
  [parameters without a name](005-value-resolution-params.md#parameters-without-a-name), Dagu writes their values there,
  also inside functions.
- **Length.** A script can be as long as needed. For a command, the operating system has a limit.
- **Line ends.** The DAG file can have Windows line ends. The script gets Unix line ends.

A here-document writes several lines into a file or a program:

```yaml
steps:
  - id: configure
    env:
      PORT: "8080"
    run: |
      cat > app.conf <<END
      port = $PORT
      mode = test
      END
      ./start.sh app.conf
```

YAML removes the common indentation, so `END` is at the start of its line, as the shell needs it.

## When a line fails

The exit code of the script decides about the step. When it is not 0, the step fails. Whether a script goes on after a
line that fails depends on its interpreter:

| Interpreter | After a line that fails |
| --- | --- |
| A Unix-like shell, without `with.shell` | The script stops, and the step fails. Dagu starts the shell with the option `-e`. |
| A Unix-like shell from `with.shell`, and `nix-shell` in every case | The script goes on, and its last line decides. |
| A shell from the first line of the script, such as `#!/bin/bash` | The script goes on, and its last line decides. |
| Python | An error that the script does not handle ends it, and the step fails. |
| PowerShell and `cmd` | See [Scripts on Windows](#scripts-on-windows). |

In the second and the third case, write `set -e` at the start of the script to stop at the first failure:

```yaml
steps:
  - id: release
    run: |
      #!/bin/bash
      set -e -o pipefail
      ./build.sh | tee build.log
      ./publish.sh
```

- **Exceptions.** With `-e`, some failures still do not stop the script, such as one
  [before `&&` or `||`](014-step-run-command.md#failures-inside-a-command), or
  [in a pipe](014-step-run-command.md#failures-in-a-pipe). Here, `pipefail` makes a failure of `build.sh` count.
- **Ignoring a failure.** `./clean.sh || true` goes on when `clean.sh` fails.
- **Ending the script.** `exit 3` ends the script, and the step fails with the exit code 3. `exit 0` ends it with
  success.
- **Retries.** A retry of the step runs the script again from its first line. Lines that worked before run again too.

## Python and other languages

There are two ways to choose the interpreter of a script:

```yaml
steps:
  - id: by_first_line
    run: |
      #!/usr/bin/env python3
      print("hello")
  - id: by_shell
    run: |
      print("hello")
    with:
      shell: python3
```

| | First line with `#!` | `with.shell` |
| --- | --- | --- |
| Options of the interpreter | In the same line, after its name | In `shell_args` |
| `$NAME` in the script | Stays as it is when the shell of the DAG or the host is a Unix-like shell | Dagu [replaces it](006-value-resolution-env.md#plain-variables-in-run) when the workflow sets this variable |
| On Windows | A path such as `/usr/bin/env` [does not work](#shebang-on-windows) | Works |

When a step has both, `with.shell` wins, with [one exception](#packages-from-nix). The first line is then a line like
any other, and most languages read it as a comment.

`with.shell` can name any program that takes the path of a script as its last argument, such as `node`, `perl` or
`ruby`. `shell` in the root of the DAG can do the same for all steps.

### Shebang

A first line that starts with `#!` is called a shebang. Dagu reads this line itself, by the same rules on every system:

- **Position.** `#!` must be the first two characters of the script. After an empty line or a space, the line is only a
  comment, and the shell of the step runs the script.
- **Interpreter.** Dagu uses a path, such as `/usr/bin/env`, as it is. It looks for a name, as in `#!python3`, in the
  `PATH` of the step.
- **Options.** Everything after the interpreter is an argument for it. Several arguments work, as in
  `#!/usr/bin/env python3 -u`. Quotes and `\` keep a space inside an argument. `$NAME`, `*` and `|` have no special
  meaning.
- **Settings that do not count.** The shell of the DAG and of the host, their arguments, and `shell_packages` have no
  effect on this script. Dagu adds no options, also not `-e`.

The step fails before the script starts when:

- no interpreter follows `#!`
- the interpreter does not exist
- a quote is not closed, or the line ends with a `\`

Validation does not find these mistakes, and neither does a [dry run](064-dry-run-step-checks.md).

All this is about scripts in `run`. When a script starts a file such as `./build.sh`, the operating system reads the
`#!` line of that file.

## Variables and references in a script

The rules are [the same as in a command](013-step-run.md#references-and-shell-syntax-in-run). In a script, two of them
matter more:

- **References are replaced everywhere**, also in comments, in quotes and in a here-document. This holds for
  `<<'END'` too, where the shell keeps `$NAME` as text.
- **A value can have several lines.** Dagu inserts all of them, and the interpreter reads them as lines of the script.

So a value can change what the script does. Pass a value through `env`, and read it in the way of the language:

```yaml
params:
  - name: customer
    type: string
steps:
  - id: greet
    env:
      CUSTOMER: ${params.customer}
    run: |
      #!/usr/bin/env python3
      import os
      print("Hello", os.environ["CUSTOMER"])
```

## Files and folders

A script starts in the [working directory](013-step-run.md#working-directory) of the step. Relative paths start there,
until the script changes the directory. With `working_dir: .` in the root of the DAG, this is the folder of the DAG
file.

### The script file and `$0`

Dagu writes the script to a temporary file, and removes this file when the step ends. `$0` in a shell and `__file__` in
Python are the path of this file.

- **The path is different each time**, also in a retry. Do not store it.
- **The folder is not the one of the DAG.** So `$(dirname "$0")` does not lead to the files next to the DAG file. Use
  the working directory, or a [folder of the run](017-built-in-run-context.md#files-and-folders).
- **The host decides about the folder.** It is the usual folder for temporary files. When Dagu cannot write there, it
  uses the folder `.dagu` in the working directory. The step fails when neither works.
- **Only the user of the Dagu process can read the file.** A shell that changes the user first, such as
  `sudo -u other bash`, cannot run the script.

Python and Node.js look for modules next to the script file, and not in the working directory. For Python,
`PYTHONPATH` adds a folder. Here, `tax.py` is next to the DAG file:

```yaml
working_dir: .
steps:
  - id: prices
    env:
      PYTHONPATH: .
    run: |
      #!/usr/bin/env python3
      import tax
      print(tax.RATE)
```

## Finding a mistake

- **Line numbers** in the errors of a shell or of Python count from the first line of `run`.
- **Syntax.** Python reads the whole script before it runs the first line. A Unix-like shell does not, so the lines
  before a mistake have already run when it finds the mistake.
- **Inserted values.** The details of a run, in the web UI and in the API, show the script with the values that Dagu
  inserted. Secrets are masked. The errors of Dagu do not contain the text of the script.

## Shell arguments

`shell_args` works [as for a command](014-step-run-command.md#shell-arguments), with other options. The path of the
script file comes last:

| Shell | Options that Dagu adds | Arguments that fail the step |
| --- | --- | --- |
| A Unix-like shell | `-e`, but only without `with.shell` | Any argument with a single `-` that contains the letter `c` or `s`, such as `-c`, `-s` or `-lc` |
| `powershell`, `pwsh` | `-ExecutionPolicy Bypass`, `-NoProfile`, `-NonInteractive` and `-File` | `-Command`, `-C`, `-EncodedCommand`, and any argument after `-File` or `-F` |
| `cmd` | `/c` | Any argument after `/c` |
| `nix-shell` | `-p` for each package, `--pure` and `--run` | Any argument after `--run` |
| Any other program | None | None |

The arguments in the last column tell the shell to take its commands from another place than the script file. The step
then fails before the script starts.

This matters most for `shell` in the root of a DAG. With `shell: bash -c`, the commands of the DAG work, but its scripts
fail. Write `shell: bash`.

### Packages from Nix

A script gets packages through [`nix-shell`](014-step-run-command.md#nix-shell) as a command does, with two differences:

- **The first line counts, also with `with.shell`.** `nix-shell` starts the script as a program, so its `#!` line
  chooses an interpreter from the packages.
- **With another shell**, `shell_packages` has no effect. A command would fail.

```yaml
steps:
  - id: report
    run: |
      #!/usr/bin/env python3
      print("hello from Nix")
    with:
      shell: nix-shell
      shell_packages: [python3]
```

## Scripts on Windows

[Spec 014](014-step-run-command.md#commands-on-windows) defines how PowerShell and `cmd` read variables, handle errors
and combine commands. This section has only what is different for scripts.

### Shebang on Windows

A path such as `/usr/bin/env` does not exist on Windows, so the step fails. Write only the name of the program, as in
`#!python`. This form works on all systems where the `PATH` has this program.

### PowerShell

- **Programs that fail**, such as `git`, never fail the step by themselves, not even in the last line. Check
  `$LASTEXITCODE` after each program whose failure matters, as below.
- **Execution policy.** The execution policy of the host does not block the script, unless a group policy sets it.
- **First statements.** Dagu puts statements of its own before the script. So `param` and `using`, which must come
  first, do not work. The line numbers in errors are higher than in `run`.
- **`#!` lines.** Choose PowerShell with `shell`, not with a `#!` line. The rules of Spec 014 for errors and text do not
  apply to a script with such a line, and on Windows PowerShell refuses it.

```yaml
steps:
  - id: build
    run: |
      msbuild App.sln
      if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
      Copy-Item bin\App.exe releases
    with:
      shell: pwsh
```

### `cmd`

- **Log.** `cmd` prints each line of a script before it runs the line. To avoid this, start with `@echo off`.
- **Failures.** The script goes on after a line that fails, so the failure can go unnoticed. End a line with
  `|| exit /b 1` when its failure must fail the step.

```yaml
steps:
  - id: copy_report
    run: |
      @echo off
      copy report.csv \\fileserver\reports\ || exit /b 1
      echo Copied.
    with:
      shell: cmd
```
