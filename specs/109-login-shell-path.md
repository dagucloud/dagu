# Spec 109: Login Shell PATH

## Status

Implemented.

`conformance/spec109_login_shell_path` checks the behavior with `login_shell_path: always`, through
a scheduler and the runs it launches. A test cannot start Dagu from launchd or systemd, so unit
tests check how `auto` detects a service manager.

## Scope

This spec covers:

- which Dagu processes take the `PATH` of the user's login shell
- when they take it: the `login_shell_path` setting
- how Dagu reads the `PATH` of the login shell
- how Dagu combines it with the `PATH` of its own process
- what Dagu does when the login shell gives no `PATH`

This spec does not define:

- environment variables other than `PATH`
- a `PATH` that a DAG or a step declares. [Spec 006](006-value-resolution-env.md) defines its
  precedence, and it still overrides the `PATH` of this spec.
- `dagu start` and the other commands that run once

## Goal

A command that runs in the user's terminal runs the same way in a step, also when a service manager
started Dagu.

## Motivation

launchd and systemd start a service with a minimal `PATH`. On macOS it is
`/usr/bin:/bin:/usr/sbin:/sbin`. A step of a Dagu that `brew services` or a LaunchAgent started then
does not find the commands that Homebrew, nvm, pyenv or `~/.local/bin` provide. A command with the
same name in `/usr/bin`, such as `python3`, runs in place of the one the user expects.

A service definition that copies the `PATH` of the shell at install time goes stale when the user
installs a tool later.

## Behavior

### Processes

`dagu start-all`, `dagu scheduler`, `dagu server` and `dagu worker` apply this spec when they start.
`dagu worker --check` launches no runs and does not apply it.

Rules:

- The process applies this spec once, before it launches a run.
- The runs the process launches inherit the resulting `PATH`. A run does not start a login shell.
- A change to the shell startup files takes effect when the process restarts.

### Setting

`login_shell_path` in the configuration file, or `DAGU_LOGIN_SHELL_PATH` in the environment, takes
one of these values:

| Value | Behavior |
| --- | --- |
| `auto` | The default. Apply this spec when a service manager started the process. |
| `always` | Apply this spec. |
| `never` | Keep the `PATH` of the process. |

Any other value is a configuration error.

With `auto`, a service manager started the process when:

- on macOS, the parent of the process is launchd, process ID 1
- on Linux, the environment has `INVOCATION_ID`, which systemd sets for the processes of a unit,
  and the parent of the process is systemd: process ID 1 or a user manager. A process that only
  inherits `INVOCATION_ID`, such as a shell in a terminal that a unit started, does not qualify.

On Windows, Dagu ignores the setting and keeps the `PATH` of the process.

### Reading the PATH

Rules:

- The login shell is the absolute path in `SHELL` of the process environment.
- Dagu runs the login shell as an interactive login shell (`-l -i -c`) and reads the `PATH` it
  prints.
- The shell runs in a new session with no controlling terminal, with empty standard input, in the
  home directory of the user.
- The shell environment is the process environment with `DAGU_RESOLVING_ENVIRONMENT=1`. A shell
  startup file may test it to skip slow setup.
- Dagu ignores the other output and the exit status of the shell.
- When the shell exits, Dagu ends the processes that its startup files left in its process group. A
  process that a startup file moves to another process group or session keeps running.
- The shell must print the `PATH` within 10 seconds. Dagu then ends the shell and the processes in
  its process group.

### Combining

The new `PATH` lists:

1. the entries of the login shell `PATH`, in order
2. the entries of the process `PATH` that the login shell `PATH` lacks, in order

Dagu drops empty entries. The new `PATH` replaces the `PATH` of the process and the `PATH` of the
base environment of steps.

### Failure

The login shell gives no `PATH` when `SHELL` is unset or not absolute, when the shell does not
start, when it prints no `PATH`, or when it does not finish in time.

Rules:

- Dagu logs a warning with the reason and keeps starting.
- The new `PATH` lists the entries of the process `PATH`, then the directories of this list that
  exist and that the process `PATH` lacks:
  - `/opt/homebrew/bin`, `/opt/homebrew/sbin`
  - `/home/linuxbrew/.linuxbrew/bin`
  - `/usr/local/bin`, `/usr/local/sbin`
  - `$HOME/.local/bin`, `$HOME/bin`, `$HOME/.cargo/bin`, `$HOME/go/bin`

## Performance

A process starts one login shell when it starts. Startup files that load nvm or a large zsh
framework take 0.1 to 2 seconds, and at most 10 seconds. A run starts no shell, so the cost does not
grow with runs, steps or DAGs.
