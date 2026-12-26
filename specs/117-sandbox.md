# Spec 117: Sandboxed Steps

## Status

Implemented, and in beta: the field `sandbox`, the commands of `dagu sandbox`,
and the REST API of sandboxes can still change.

## Scope

This spec defines:

- the field `sandbox` of a DAG and of a step, and which steps it applies to
- which steps share a sandbox, and how long one lives
- what a sandboxed command sees of the host: files, environment, and network
- how an agent CLI of `harness.run` and of `agent.run` runs in a sandbox
- the limits that an operator sets, and how disk space is bounded
- the commands of `dagu sandbox`
- how the UI and the REST API show and manage sandboxes, of the host of the
  server and of the hosts of workers

This spec does not define:

- the field `container`
- sandboxes where Dagu runs in a container

## Goal

A coding agent can run any command without asking, and can change nothing on
the host but the step's working directory and, when that is a linked git
worktree, its repository. An author gets this by adding one field to a step
that already works.

## Related Specs

- [RFC 039: Sandboxed Steps](../rfcs/039-sandboxed-steps.md) gives the design
  and its reasons.
- [Spec 003](003-value-resolution.md) defines value references and when they
  resolve.
- [Spec 012](012-step-outputs.md) defines step outputs.
- [Spec 017](017-built-in-run-context.md) defines the built-in variables.
- [Spec 067](067-harness.md) defines `harness.run` and remote ACP agents.
- [Spec 089](089-node-targeting.md) defines nodes and runs bound to a node.
- [Spec 093](093-model-connections.md) defines model connections and
  `ai.require_connections`.
- [Spec 102](102-namespaces.md) defines namespaces.

## Terms

A sandbox is a Linux environment that Dagu runs on the host, with its own files,
processes, and network. It does not use the host's kernel directly: on Linux it
is a gVisor sandbox, and on macOS a virtual machine.

A sandboxed step is a step whose command runs in a sandbox.

A sandbox is in use while a step runs in it or a shell of `dagu sandbox shell`
is open in it. Otherwise it is idle: running, stopping, or stopped. It is
stopping from the moment Dagu agrees to stop or delete it until it stopped.

## Behavior

### The Field `sandbox`

```yaml
working_dir: ~/src/shop
steps:
  - id: fix
    sandbox: { name: dev }
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
  - id: test
    sandbox: dev
    run: npm ci && npm test
```

`sandbox` on a DAG or a step takes one of:

- an object, which describes a sandbox
- `true`, the same as an object without keys
- a string, the name of a sandbox that an object in the same document describes
- `false`, on a step only, which runs the step on the host

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `image` | string | [See below](#which-sandbox-a-step-uses) | The OCI image that holds the sandbox's files |
| `name` | string | None | The name under which steps share the sandbox |
| `setup` | string | None | A script that installs tools in the sandbox [once](#setup) |
| `exclude` | list of strings | `[node_modules, .venv]` on macOS, none on Linux | Folders of the working directory, by name at any depth or by path, that are [not shared](#excluded-folders) |
| `network` | list of strings | The Internet | The only destinations that it [reaches](#network) |
| `cpus` | integer | [See below](#which-sandbox-a-step-uses) | CPUs that it can use |
| `memory` | size | [See below](#which-sandbox-a-step-uses) | Memory that it can use |
| `disk` | size | [See below](#which-sandbox-a-step-uses) | Space for what it writes to its own files |

- A name has 1 to 63 characters: lowercase letters, digits, and `-`, and it
  starts with a letter or a digit.
- `image` and `name` resolve their references as `container.image` does
  (Spec 003): those of a step when the step starts, and those of the DAG
  before the sandbox of the DAG is used. A name without a reference is checked
  when the DAG loads, and a name with one when it resolves.
- The string form and the other keys are literal. A `$` in `setup` is for its
  shell.
- `cpus` is a whole number from 1 to 2147483647.
- A size is a whole number with `MiB` or `GiB`. `memory` is at least `64MiB`,
  the least on which a sandbox starts on every host.
- A document can describe a name more than once only with the same settings,
  compared as written. A `cpus`, `memory`, or `disk` that one description
  leaves out agrees with any other, and each step of the name takes the one
  that another description writes.
- A base config cannot have the field, and neither can its steps and its
  handlers. A template of `actions` or `step_types`, also one of a base
  config, can set it, as the step that it expands can.

### Which Steps Run in a Sandbox

`sandbox` on a step is valid for a step with `run`, for `harness.run`, and for
`agent.run`, when the step runs on the host that runs the DAG. A `run` step here
is also one of the other forms of a command: `action: exec`, `command`,
`script`, and `exec`.

`sandbox` on a DAG is the default of these steps, lifecycle handlers and the
steps of `foreach` included. A step's own `sandbox` replaces it whole. These
steps run as without it:

- other actions
- a step with `nodes`
- a `run` step of a DAG with `ssh`, or with `node: required`
- a `harness.run` or `agent.run` step whose provider and `fallback` entries are
  all remote agents

A step with a `container`, and a `harness.run` or `agent.run` step that
[Agents](#agents) excludes, cannot run in the sandbox of the DAG. They are errors
unless the step sets `sandbox: false`, so that none runs on the host unnoticed.

The `run` steps of a run that is bound to an SSH node run on the node, outside
the sandbox of the DAG. A `run` step with a `sandbox` of its own fails such a run
before its first step.

These run on the host in every case: preconditions, `repeat_policy` conditions,
command substitution, and `params[].eval`. A child DAG run does not take the
sandbox of its parent.

Retries, timeouts, `continue_on`, outputs, logs, and masking work as for the same
step on the host. The exit code of the step is the exit code of its command.

### Which Sandbox a Step Uses

- With a name, a step uses the sandbox of that name in the run's namespace on the
  host. Steps of every DAG and run of the namespace that use the name share it.
  A namespace created again under the name of a deleted one is another
  namespace, as [Spec 102](102-namespaces.md) says, and has none of its
  sandboxes.
- Without a name, it uses a sandbox of its DAG run. Steps of the run share it
  when their objects are equal once `image` resolves, where an object without
  `exclude` has the default of the host. What they leave out of `image`,
  `cpus`, `memory`, and `disk` is the default of the host when Dagu makes the
  sandbox, so a change of the defaults during the run changes neither the
  sandbox nor which steps share it. Dagu deletes it when the run ends, also
  when the run fails. A retry of the run starts with a new one.

Steps that share a sandbox can run at the same time. They see each other's
processes and files.

Dagu makes a sandbox from `image`, with the `cpus`, `memory`, and `disk` of the
step. For each of these that the step leaves out, the sandbox gets the default of
the host, as [Configuration](#configuration) says. The built-in default image is
`node:26`, which has Node.js, Python, git, and a C compiler. A later release of
Dagu can use another one for the sandboxes that it makes from then on.

A named sandbox keeps the image that it was made from until it is deleted:

- A step without `image` uses the sandbox with the image that it has.
- A step with another `image` than the sandbox was made from fails before its
  command. The error names both images, and the command
  `dagu sandbox rm NAME`, with `--namespace` while namespaces are on, after
  which the next step makes the sandbox from its own image.
  Dagu never deletes a sandbox because a step asks for another image.

A named sandbox has the other settings with which it last started. A step
without `cpus`, `memory`, or `disk` takes the one that the sandbox has, as a step
without `image` takes its image. A step with another `network`, a `cpus`,
`memory`, or `disk` that differs, or another `sandbox.deny_network` of the
configuration, waits until the sandbox is idle. Dagu then restarts the sandbox
with these settings, and keeps its files. A start that fails leaves the sandbox
with the settings and the files that it had, and a sandbox that never started
has no settings yet: the next step or shell starts it with its own, and the
defaults of the host for the sizes that it leaves out.

While a step waits for this, steps that come after it and use the current settings
wait too, so that it gets its turn. `exclude` and `setup` are not such settings.
`exclude` belongs to the step, and the step runs its `setup` as [Setup](#setup)
says.

Images are compared as references. A tag that points to another image later
changes nothing for a sandbox that exists, nor for a new one while the host has
the image that the tag named before, as [Images](#images) says.

### Life of a Sandbox

Dagu starts a sandbox when a step needs it, and stops it after it was idle for
one minute. A stop, and a restart of the host, end every process in the sandbox.

A stop saves the files of the sandbox first, which can take minutes. Meanwhile
Dagu answers every other request: a step or a shell that needs the sandbox waits
until it stopped and then starts it again, and its log says why it waits. A
cancel of such a step ends its wait at once. A deletion during a stop ends the
save, and that stop then fails as for a sandbox that does not exist, as does a
stop during a deletion. Once Dagu agreed to a stop or a deletion, it goes on
whatever its caller does. A deletion removes the record of the sandbox first:
from then on the sandbox is not listed, also when the removal of its files
fails. When the REST API or the MCP tools answered before the end, the log of
the server, or of the worker on the host of a worker, has a stop or a deletion
that fails.

A stop keeps the files. The next step finds what earlier steps installed, with the
same owners and modes, and does not find what they deleted. A sandbox that ends at
its `memory` limit keeps them too.

Dagu saves the files of a sandbox when it stops or ends at its `memory` limit, and
those of a named sandbox also once it was idle for half a minute. A sandbox that
ends otherwise, as when Dagu is killed, or the host shuts down or loses power, or
whose files Dagu could not save, comes back with these files:

- On Linux, those of the last save that succeeded, or those of its image when it
  has none.
- On macOS, those of its disk as after a power loss, which can hold changes that
  steps made after the last save, and lack others.

Files of the working directory are not affected. When the sandbox may lack changes
that steps made to its files, the log of the step that starts it next says so.
Until a later save succeeds, `dagu sandbox ls`, the UI, the REST API, and the MCP
tools show for the stopped sandbox why its kept files may lack changes.

When a step ends, Dagu ends the processes that it started, as on the host. If the
process of a run ends without ending its steps, the commands of those steps end
too. No process of a sandbox outlives the Dagu process that keeps it.

A new version of Dagu stops a sandbox that an older one runs when it is idle, and
starts it again.

### Setup

```yaml
sandbox:
  name: dev
  setup: |
    apt-get update
    apt-get install -y ripgrep
```

`setup` installs tools in the sandbox, so that the YAML alone describes what the
sandbox needs, also on another host and after `dagu sandbox rm`.

- Before the command of a step whose sandbox has `setup`, Dagu runs the script in
  the sandbox, unless the sandbox ran the same text before. Texts are compared as
  written. A sandbox runs each distinct text once: DAGs that share a name can have
  different texts, which add to each other, and a text that changed runs on top of
  what is there.
- The script runs as root in `/bin/sh -e`, as the script of a `run` step without a
  chosen shell does, so it stops at the first command that fails. It starts in
  `/root`, with the variables of the image and `IS_SANDBOX=1`. It sees no folder of
  the host, no secret, and no variable of the DAG or of the step. So what it does
  depends on the image and the text alone, apart from the name and email address
  of git on the host, which it gets as every command does ([Git](#git)). It
  reaches the [network](#network) of the sandbox.
- One script runs in a sandbox at a time, in the order in which steps ask. A step
  whose text has not run waits while another runs, and its log says so. A step
  whose text ran waits for none, and a step that waits goes on once its text ran.
- The error output of the step that runs the script has its output as it comes,
  after a line that says that the script runs, and before one that says how long
  it took. The time of the script, and of the wait for another, counts toward the
  timeout of the step.
- When the script fails, the step fails before its command runs, and its error
  ends with the last lines of the output of the script. A timeout or a stop of the
  step ends the wait for another, or kills the script at once: the stop signal and
  the grace period of [Errors](#errors) are for the command of the step. After a
  timeout, the error of the step says that the setup failed, with the last lines
  of the output of the script, or that the step waited for the setup of another
  step. In each case the text has not run, so the next step that has it, a retry
  included, runs it again.
- Dagu records that a text ran with the files of the sandbox, once what the script
  wrote is kept. If it cannot, the log of the step says why, and the next step
  that has the text runs it again. A sandbox that comes back without changes of
  steps, as [Life of a Sandbox](#life-of-a-sandbox) says, runs a text again whose
  record it lacks.
- A sandbox without a name runs it in each run, before the first step that uses
  it. A shell of `dagu sandbox shell` runs none.

The packages of a project belong in a step, which runs again when the lockfile
changes.

### Files

A sandboxed command starts in the step's working directory, at the same path as on
the host. The path shows the host's own files. A change by the command is on the
host at once, and the other way round. What the command creates there belongs to
the user that runs Dagu.

These are shared too, each at its host path:

- the folder of the step's output file, `DAGU_OUTPUT_FILE`, which holds nothing
  else
- the run's folders of artifacts and work, `DAG_RUN_ARTIFACTS_DIR` and
  `DAG_RUN_WORK_DIR`
- the folders of the files of the step's identities (Spec 116): the files
  read-only, as in a container, where no other shared folder holds them, and
  the folder where a tool keeps its login writable
- the file of the step's script, in a folder of its own
- the repository of a linked worktree, as [Git](#git) says

These are the folders that Dagu made for the run and the step. A variable of the
same name that a step or a `dotenv` file sets does not change what is shared.

On macOS, a shared file must be on the volume of the data directory of Dagu.

No other file of the host is visible. A symbolic link in a shared folder leads to
a path in the sandbox, not on the host.

The path of a working directory can pass through symbolic links of the host, as
`/tmp` does on macOS. The command sees the folder at the path as written. A link
that lies in a folder that Dagu shared with a sandbox before, in any run, fails
the step, since a program in that sandbox can have made it to reach another folder
of the host. The error names the link. The same holds for each other path that a
step shares, and for each file or folder that Dagu opens or creates on the host
for a sandboxed step, such as its `stdin` file, the files of its `stdout` and
`stderr`, and the file of an output with `from: file`. For a DAG with a sandboxed
step, Dagu does not load a dotenv file whose path passes through such a link, and
logs a warning. Nor does it read the file of a secret of the provider `file`
through one, and the run fails, as for a missing file. A folder that a person
moved on the host since Dagu shared it can count as one that Dagu never shared.
So can a folder of a volume that was mounted again since, as after a reboot, if
the path to it is another one now, or if another volume was mounted in its place
meanwhile. A link that something on the host copied to a folder that Dagu never
shared counts as one of the host, and each data directory of Dagu has its own list
of shared folders.

A shared path cannot be the root folder, or `/proc`, `/sys`, `/dev`, or `/.dagu`,
or lie in one of them, nor lead through symbolic links to the root folder of the
host or into its `/proc`, `/sys`, or `/dev`. Such a path fails the step.

A Unix socket or a named pipe in a shared folder never connects a command with a
process of the host, whether the host or the command made it, and whether it was
there when the folder was shared or came later. Nor does an abstract Unix socket
of the host. On Linux, a socket or a named pipe that a command makes in a shared
folder works between the programs of the sandbox while a command uses the folder,
but unlike the other changes of the command, it does not appear on the host.

Steps with different working directories can use one sandbox at the same time. A
command finds what Dagu shares for its step at the paths above, and nowhere else in
the sandbox: not what Dagu shares for another step, which runs now or ran before,
and not the host's folder below an excluded one. The shares last while the command
runs, for it and the processes that it starts. A folder that the sandbox lacked on
the way to a shared path is there while a command uses the path. A program of
another step reaches the shares of a command through the processes of the
command, which it sees: while the command runs, and after it through a process
that the command left running and that holds a folder or a file of a share.

A step that starts or ends does not disturb the open files of another. A process
that holds a folder or a file of a share, such as its working directory, keeps it
after the command ends, with what the host adds to such a folder later. This holds
for a process that the command left running and for one of another step. On macOS,
such folders and files fail once no command uses their folder.

A sandbox does not check what a command writes in the working directory, or in
the repository of a worktree that [Git](#git) shares. A later step on the host that
runs a program from there, or that uses a file there as configuration, does what
that file says, with the rights of Dagu. This includes scripts, a `Makefile`, the
scripts of `package.json`, and the hooks and the configuration of the repository,
which `git commit` and `git push` run, and so do the actions `git.worktree.add` and
`git.worktree.remove`. Such a step belongs in a sandbox too. The
[examples](#examples) show a push and worktrees that are made without git on the
host.

`dagu validate` warns when the working directory of a sandboxed step is the home
folder of the user, is the root folder, or holds the data directory of Dagu, also
through symbolic links. It warns once for each such folder.

#### Excluded Folders

Without `exclude`, what a step excludes depends on the host that runs it. On
macOS, it is `node_modules` and `.venv`, where a Mac installs packages for
macOS, which do not run in the sandbox. On Linux, it is nothing: the host and
the sandbox run programs for Linux, so these folders are shared as any other.
An `exclude` that a step writes, also `[]`, applies on both.

An entry of `exclude` is a name, such as `node_modules`, or a path with a slash,
relative to the working directory, such as `./build` or `web/node_modules`. It has
no `..`, no empty or `.` part, and no slash at the end, but a path can start with
`./`.

- A name names each folder of that name below the working directory, at any
  depth, and the place at its top.
- `node_modules` also names the place beside each `pnpm-workspace.yaml`, and
  beside each `package.json` that declares `dependencies`, `devDependencies`,
  `optionalDependencies`, `peerDependencies`, or `workspaces`. There the package
  managers of Node.js install the packages of a project, of the root of a
  workspace, and of each package of a workspace. A `package.json` that declares
  none of these, such as one that a build writes into its output to set the
  module type, has no such place. No other name has such a place: a tool such as
  `venv` makes its folder where a person tells it to, mostly at the top of a
  project.
- A path names one folder: `./node_modules` is the one at the top only. A path in
  an excluded folder is the sandbox's with that folder.

Dagu looks for the folders of names each time a command starts. It does not follow
symbolic links, nor look in `.git`, in an excluded folder, or in a folder that it
cannot read. It reads no file but a `package.json` beside which no `node_modules`
folder is. One that it may not read, that it cannot decode, or that is larger
than 1 MiB counts as declaring dependencies, since a package manager may still
install from it. A file or a link that has the name of an entry is shared
as other files are, but at a place above. Entries with a slash need no look, so that
`[./node_modules, ./.venv]` starts each command sooner in a working directory with
a great many folders.

At each excluded folder, the command sees a folder of the sandbox instead of the
host's. It is empty at first, and it is kept as the sandbox's other files are, one
for each path on the host, whatever the working directory of a command: a step in
`web` and a step in its parent see one `web/node_modules`. The host's folder is
not visible, and a command changes it only by a removal as below.

The sandbox keeps such a folder until the folder of the host that holds its path
is gone, as when a person removed a worktree. Then Dagu deletes it as the sandbox
starts next, before any command runs; until then, a folder made again at that
place shows what the sandbox kept. A folder is not gone while its path leads to a
volume that is not mounted: on macOS, a path below `/Volumes/NAME` where no `NAME`
is, and on Linux, one whose nearest folder above on the host is empty, as the
mount point of such a volume is, and as `.worktrees` is once its last worktree is
gone.

A command can empty an excluded folder. On macOS, a program of the command that
runs as root can also remove one, and a folder that holds one, as on the host, so
that `rm -rf node_modules` and `git worktree remove` work:

- The removal of an excluded folder succeeds when the sandbox's folder is empty.
  The empty folder stays at its place, and stays the sandbox's. Otherwise the
  removal fails with `ENOTEMPTY`.
- The removal of a folder that holds nothing but excluded folders, each empty in
  the sandbox and on the host, removes these with it, the host's too. If the
  host's folder at such a path is not empty, as when it holds the host's own
  packages, the removal fails with `ENOTEMPTY`, and the host's folders stay. A
  folder that the command makes again at such a path is the host's until the
  next command.
- An excluded folder cannot be renamed. A program that runs as another user
  removes neither an excluded folder nor a folder that holds one.
- A program of such a command that asks the kernel to report the calls of its
  own programs to it, with `SECCOMP_FILTER_FLAG_NEW_LISTENER`, fails with
  `EBUSY`.

On Linux, gVisor gives Dagu no way to answer a removal, so a command there can
empty an excluded folder, but neither remove nor rename it, nor remove a folder
that holds it.

Where a place above has no folder on the host, Dagu makes an empty one, unless the
host does not let it write in the folder that holds the place. If a place is a file
or a symbolic link, or Dagu may not reach the folder of a path, the step fails. A
folder that is removed while a command starts is left out for that command.

#### Git

Each command that Dagu starts in a sandbox, for a step or its [setup](#setup), or
for a shell of `dagu sandbox shell` or of the UI, gets the name and email address
of git on the host: its `user.name` and `user.email`, as git reads them for the
user that runs Dagu outside a repository, from the configuration of the user and
of the system. Before the command starts, Dagu writes them to `/.dagu/gitconfig`
in the sandbox, and makes `/etc/gitconfig` include that file at its top where it
does not. So they rank below every configuration of git in the sandbox:
`/etc/gitconfig`, that of the user, that of the repository, and the options of a
command. `git config --system` reads and writes `/etc/gitconfig` as without them,
and lists the include, not the values. A value that the host lacks is not there.

Only git that reads `/etc/gitconfig` as its system configuration has them, as git
from the packages of a distribution does. Git built from source into
`/usr/local`, for one, reads `/usr/local/etc/gitconfig` instead, and does not
have them. Nor does a command whose variables set `GIT_CONFIG_NOSYSTEM` to true,
or `GIT_CONFIG_SYSTEM` to another file. Such git gets a name and email address
from the image or the step alone.

Dagu does not change an `/etc/gitconfig` that is a symbolic link or not a regular
file, nor one that git changes at that time, which holds `/etc/gitconfig.lock`.
If Dagu cannot write `/.dagu/gitconfig` or the include, the command runs, and has
the values only where the two files hold them already. If git on the host cannot
read its configuration, the command runs without them. In both cases its log
says why.

If the working directory of the step is a linked worktree, the command also sees
its repository, such as the folder `.git` of the main worktree, at the path that
the worktree names, and can write in it as in the working directory. The step's
log names it. Dagu shares it only if the repository lists the worktree:

- The file `.git` of the working directory holds `gitdir:` and a path
  `<repository>/worktrees/<id>`.
- The file `gitdir` in that folder names the file `.git` of the working
  directory. Either path can be relative, as git writes it, and lead through
  symbolic links of the host.
- Each folder that Dagu shared with a sandbox before, in any run, and that holds
  the file `gitdir`, where its symbolic links lead, holds the repository too. So
  no sandbox can have written the file without having had the repository.

Dagu follows the paths under the rule of symbolic links of [Files](#files). It takes
the repository from the path in `.git` alone, and never follows the file
`commondir`. A path with a control character, such as a newline, names no
worktree. Otherwise the step runs without the repository, and its log says why.
A `.git` file that names a folder in the working directory, as for a repository
made there with `--separate-git-dir`, shares nothing more, and the log says
nothing. A submodule and a working directory below the top of a repository do
not get the repository that holds them, and git there fails as without one. The
command does not see the other worktrees of the repository. Git takes them for
deleted ones, and `git worktree prune` in the sandbox removes the repository's
records of them, unless `git worktree lock` keeps them.

### Environment and User

The command gets, each replacing the one before:

1. the variables of the image, with `HOME` set to `/root` if the image sets none
2. the variables that the DAG gives to the step: `env`, `dotenv`, `secrets`, and
   params
3. the built-in variables of Spec 017
4. `IS_SANDBOX`, set to `1`

It gets no other variable of the Dagu process, and none of the tools of `tools`,
which are programs of the host. A variable whose value comes from the host's
environment in an `env` entry is a variable of the DAG.

The command runs as root of the sandbox. This gives it no right on the host. It
has the capabilities that a container runtime gives root by default, and
`CAP_NET_ADMIN`, so it mounts a file system only in a user namespace of its own.
The image's user, entrypoint, command, and working directory are not used.

A `run` step uses the shell that Spec 014 and Spec 015 choose, and looks for it in
the sandbox. A shell that the image lacks fails the step, and the error names it.
Without a chosen shell, it is `/bin/sh`. `dagu dry` looks on the host neither for
the shell and the commands of a sandboxed `run` step, nor for the CLI of a
sandboxed `harness.run` or `agent.run` step.

The command of a step without `stdin` reads `/dev/null`, as on the host.

### Network

Without `network`, a command can open TCP connections to every public address.
Private addresses are refused.

With `network`, it can open connections only to what the list names. An entry is a
host name, a wildcard, or an IP address, with an optional port. The port is 443 when
none is written. A wildcard, such as `*.github.io`, matches every name below
`github.io`, and not `github.io` itself. An IPv6 address with a port is in brackets,
such as `[2001:db8::1]:443`. A name can be in Unicode or in its IDNA form.

Two entries have a meaning of their own:

| Entry | Destinations |
| --- | --- |
| `"*"` | Every public address on every port, as without `network` |
| `host.internal:PORT` | The port of the loopback interface of the host, such as a database that listens on `localhost` there. The port is required |

In the sandbox, the name `host.internal` leads to the host, where Dagu connects to
`127.0.0.1` and then to `::1`. `localhost` is the sandbox itself. Only an entry
`host.internal:PORT` leads there: not `"*"`, and not a wildcard such as
`*.internal`. A sandbox that needs the Internet and a database of the host has
`network: ["*", "host.internal:5432"]`.

An entry that names a host or an address exactly can lead to a private address. A
wildcard entry leads to public addresses only. An empty list refuses every
connection.

These are refused in every case but for `host.internal`, also when another entry or
a name leads to them:

- loopback, link-local, multicast, and unspecified addresses
- each address of the host
- the metadata addresses of cloud providers

A destination that `sandbox.deny_network` of the configuration names is refused
too, whatever the DAG says. `host.internal` in that list keeps every sandbox from
the services of the host. A loopback address in it, such as `127.0.0.1:5432`,
refuses `host.internal` on its ports too. With `"*"` in it, a name that no entry of
`network` names exactly is refused before it is looked up, since it could lead to
public addresses only.

Dagu checks the address that it connects to. A name that resolves to an allowed
address at one time and to a refused one at another is refused then. A name is
looked up as a fully qualified name: the search domains of the host do not apply.

- Programs need no proxy setting. Name lookup works, and does not show whether a
  name exists or is allowed.
- UDP, except name lookup, and ICMP do not work.
- Nothing outside the sandbox can connect to it. Its loopback is its own.
- For a refused connection, the program gets an error at once. The step's log gets
  one line with the host, the port, and the reason, once for each destination, for
  up to 100 destinations. When several steps use the sandbox, each of their logs
  gets it. For an address of the host, and for `host.internal` on a port that
  `network` does not list with it, the reason says how to reach the host, unless
  `sandbox.deny_network` refuses `host.internal` on that port. A reason that no
  entry of `network` removes comes before the reason that `network` does not
  list the destination.

### Agents

A `harness.run` or `agent.run` step runs the CLI of its provider in the sandbox.
Dagu looks for the CLI in the sandbox, in the `PATH` of the step. If it is not
there and the vendor publishes a Linux build that Dagu knows, Dagu downloads
that build once for the host, checks it against the digest that Dagu has for it,
and shares it with the sandbox read-only. The step's log tells of the download
as of the pull of an [image](#images), and a server that sends nothing for one
minute fails it, as a registry does. In a sandbox with musl, such as one of
Alpine, Dagu takes the build for musl or a static one. Otherwise the step fails
and names the CLI. The CLI of the host is never used. Dagu knows the builds of
Claude Code, Codex, GitHub Copilot CLI, goose, and OpenCode. On Linux, a build
shared read-only needs Linux 5.12 or later; on an older kernel the step fails and
says so.

The program decides, not the provider: an entry of
[`harnesses`](067-harness.md) whose `binary` is `claude`, `codex`, `copilot`,
`goose`, or `opencode` gets the build too. One whose `binary` is a path gets none,
since it names a file of the sandbox.

When Dagu makes a sandbox from `node:26`, the built-in default image, for a
`harness.run` or `agent.run` step, it downloads the build of the step's first
CLI while it pulls the image. That image has none of these CLIs. If the step then
finds the CLI in the sandbox after all, as one that `setup` installed, the download
ends. Until the step looks for the CLI, the build may not be needed, so Dagu deletes
nothing to make [space](#disk-space) for it, and keeps it only if it fits. For another
image, which can have the CLI, the download starts once the sandbox runs.

The CLI finds its API key in the variables of the step. Dagu copies no sign-in and
no configuration of the host's CLI into the sandbox.

A person can sign Claude Code or Codex in once for each namespace on a host, with
[`dagu sandbox sign-in CLI`](#commands) or on the
[page Sandboxes](#ui-and-rest-api). Dagu keeps the credential of the CLI alone in
a folder of the host for the CLI and the namespace, which only the user that runs
Dagu can open. A command of a `harness.run` step of the namespace whose provider
is `claude` or `codex`, which runs the CLI in a sandbox on that host without a
[model connection](093-model-connections.md), gets the credential while the
namespace has it:

| CLI | How the command finds the credential |
| --- | --- |
| Claude Code | `CLAUDE_SECURESTORAGE_CONFIG_DIR` names the folder |
| Codex | A symbolic link at `auth.json` in `CODEX_HOME`, or in `.codex` in `HOME`, leads to the file in the folder |

- The CLI keeps its settings and the history of its sessions in the sandbox, as
  with a key. A setting that `setup` or an earlier step made there applies.
- A step that gives the CLI a credential of its own, in its own variables, gets no
  credential. Variables of the image do not count. The variables are:
  - Claude Code: `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
    `CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_PROFILE`, `ANTHROPIC_FEDERATION_RULE_ID`,
    a choice of another provider of the model (`CLAUDE_CODE_USE_BEDROCK`,
    `CLAUDE_CODE_USE_VERTEX`, `CLAUDE_CODE_USE_FOUNDRY`, `CLAUDE_CODE_USE_MANTLE`,
    `CLAUDE_CODE_USE_ANTHROPIC_AWS`, `CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD`), and
    `CLAUDE_SECURESTORAGE_CONFIG_DIR`
  - Codex: `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`, `CODEX_HOME`, and `HOME`
- Other commands do not find the folder at its path. A program of the sandbox
  reaches it through the processes of the command, as [Files](#files) says.
- Dagu makes the link when the command starts, and removes it when the command
  ends. Other commands of the sandbox see the link meanwhile, but not the file to
  which it leads. Where a file is at the path of the link, such as a sign-in that
  a person made in a named sandbox, Dagu leaves it, and Codex uses it.
- Steps that run at once, in sandboxes of every kind and on the same host, share
  the credential. A CLI that renews it writes it there for the others.
- Dagu checks only that the files of the credential are there. It never reads,
  logs, or sends them.
- The sign-in of a CLI runs in a sandbox of its own, which Dagu deletes when
  the CLI ends. It has the built-in default image and sizes, whatever the
  defaults of the host, but its `cpus` and `memory` are never more than the
  limits of the host allow. Dagu adds the build of the CLI to it as for a
  step. The CLI writes its credential in an empty folder, which the variable of
  the table names, or `CODEX_HOME` for Codex. Once the sandbox is gone, that
  credential replaces the one of the namespace. A sign-in that ends without one
  leaves the credential of the namespace as it was, and the CLI can neither
  remove it nor revoke it.
- Deleting a namespace deletes its sign-ins on the host of the server. Those on
  the hosts of workers stay until a person signs the CLI out there.

Without a credential from Dagu, the CLI uses what the sandbox has. A person signs
any CLI in with [`dagu sandbox shell NAME -- CLI`](#commands), such as
`dagu sandbox shell dev -- copilot`, also before a step used the sandbox. When the
command is the program of a CLI whose build Dagu knows, and the sandbox lacks the
CLI, Dagu adds the build as for a step, and then runs it. It says so when it
downloads the build. It downloads a build for no other command, and never for a
shell without a command, such as the terminal of the [UI](#ui-and-rest-api). The
sign-in is kept as other files of the sandbox are, and goes with the sandbox,
which Dagu deletes by itself only after [`keep_unused`](#disk-space).

Either shell, of `dagu sandbox shell` or of the terminal of the UI, finds by its
name each build that Dagu downloaded on the host and that fits the sandbox, after
the programs of the image. It sees the builds read-only. If Dagu cannot share them
with the sandbox, such as on Linux before 5.12, the shell starts without them and
says why.

Without `network`, an agent can send what it can read to any public address: the
working directory, the variables and secrets of its step, and the credential of
its CLI. Every agent that uses a sign-in can read it and use it. A sign-in is for
a person: a team, or steps that run on several workers, use a model connection
instead.

Dagu sets `IS_SANDBOX=1`, by which a CLI can learn that it may work as root.
The sandbox protects the host, so a CLI of `harness.run` that asks before it
acts, or runs commands only in a sandbox of its own, gets the options with which
it does neither, below the options of the step. A step that sets an option of the CLI about what it may do without asking,
or one that can set that, such as a file of settings, gets none of them. Nor does
a step of the provider `amp`, `goose`, or `omp`.

A sandbox changes where the CLI of `agent.run` runs, not what the step grants it
([Spec 091](091-agent-node.md)):

- The CLI gets none of the options with which a CLI of `harness.run` works
  without asking.
- A variable of the step that holds the value of a secret of the run does not
  reach the CLI, as on the host.
- A CLI that `agent.run` drives without a built-in tool runs in an empty folder,
  as on the host, and sees none of the folders of the step of [Files](#files):
  not the working directory, the folders of the run, or the repository of a
  [git worktree](#git). Dagu looks for the CLI of a provider that `agent.run`
  drives where these folders are not seen, so a CLI that only they hold is not
  found.
- A CLI that `agent.run` drives finds an empty folder that no program can write
  to in place of the folder of the system from which it reads settings, rules,
  hooks, or skills that no option removes. The other commands of the sandbox see
  the folder as it is. A file or a symbolic link at that path fails the step,
  and the error names the path.

  | Provider | Folder |
  | --- | --- |
  | `claude` | `/etc/claude-code` |
  | `codex` | `/etc/codex` |
  | `copilot` | `/etc/github-copilot` |
  | `droid` | `/etc/factory` |
  | `gemini` | `/etc/gemini-cli` |
  | `goose` | `/etc/goose` |
  | `kilo` | `/etc/kilo` |
  | `opencode` | `/etc/opencode` |

- Spec 091 fails a step while the host has such a configuration of the system.
  The CLI in the sandbox does not read the host's, so Dagu does not look for it.
- A program of the sandbox can change the CLI itself, as an earlier step or a
  step of another DAG that uses the same name can. A step that must not depend on
  them needs a sandbox of its own.

When Claude Code, Codex, Gemini, or GitHub Copilot CLI says that it has no sign-in
and no key, the error of the step names the variable in which the CLI finds its
key, and a command that signs the CLI in, as the next steps. For Claude Code and
Codex, that is `dagu sandbox sign-in`, with `--namespace` for a namespace other
than the default one. For the others, it is `dagu sandbox shell NAME -- CLI`, with
the name of the sandbox and the program of the CLI. For a run on a worker, it
names the worker on whose host the command runs, and a namespace that the
registry of that host does not hold by its ID.

- When the CLI got the credential of the namespace and still says so, the error
  says to sign it in again, or to update the CLI of the image. Claude Code finds
  the credential from 2.1.144 on.
- When the step sets the variable of the folder of the credential itself, the
  error names that variable in place of the command.
- When the step gives Claude Code or Codex another credential of its own, such
  as its key, the error stands as it is, as does the error of any other CLI.

An agent in a sandbox reaches what Dagu serves its step as it does on the host:
its model through a [model connection](093-model-connections.md), the servers of
[`mcp_servers`](095-mcp-servers.md), and the receiver of its token usage. The key
of the connection and the credentials of the servers stay on the host.

- Each is at a port of `127.0.0.1` in the sandbox, only while the CLI runs. The
  ports are not destinations of `network`: they work with an empty list, and
  `sandbox.deny_network` does not refuse them. If a program of the sandbox uses
  such a port already, the step fails and names the port.
- Each takes only a secret of its attempt. The programs of a sandbox all run as
  root, so another one can read the secret while the CLI runs, such as one of
  another step, or one that an earlier step left. A step that must not use the
  connection or the servers of another needs a sandbox of its own.
- Spec 093 does not allow a connection while the host has a configuration that can
  change what the CLI does. The CLI in the sandbox does not read that one, so Dagu
  does not look for it. It does not look for one in the sandbox either, where the
  image and earlier steps decide what is there.

`chat`, `ask_user`, and `conversation` ([Spec 114](114-agent-conversations.md))
and `skills` ([Spec 067](067-harness.md#skills)) work in a sandbox as on the host.
Neither the sandbox nor the working directory keeps a file of them:

- The files of a conversation are in the sandbox only while the CLI runs, in the
  folder where it reads its sessions. They hide what else the CLI keeps in that
  folder, such as the memory that claude keeps of a project, and what a turn adds
  there beside the conversation ends with it.
  If that folder lies in one that the step shares, Dagu makes it there, and it
  stays there without files.
- The skills of an attempt are at `/run/dagu/skills` while the CLI runs, where the
  prompt names them. claude also gets the folder with `--add-dir`, by which it
  finds them as skills of its own, but not on a connection, where it loads none
  of a project on the host either.
- The installer of skills from GitHub runs on the host. It gets the host, proxy,
  certificate, and npm settings of the Dagu process, not those of the step, whose
  variables are for the sandbox. It installs a skill again for each attempt.

`fallback` entries run in the same sandbox. These steps cannot have a sandbox:

- a step whose provider or a `fallback` entry is an ACP agent
- a `harness.run` step whose provider or a `fallback` entry sets
  `managed: true`, which runs OpenCode in the managed server of the host

### Images

Dagu pulls an image without a container runtime. It takes the image for Linux on
the host's CPU architecture. It signs in to a registry as `registry_auths` ([Spec
103](103-step-secrets.md)) of the DAG says, or else as `DOCKER_AUTH_CONFIG` says
in the environment of the Dagu process that needs the image, which holds also for
a shell. Dagu reaches a registry over HTTPS, or over HTTP when the registry is on
the loopback interface, such as `localhost:5000`.

The files of the image have in the sandbox the owners and modes that the image
gives them. Their extended attributes are not kept.

Dagu pulls an image when a sandbox is made and the host does not have the image
that the reference named last. It checks the content against its digest. It runs no
program of the image on the host.

A registry, its token service, or a server that it redirects to, that sends
nothing for one minute while Dagu waits for its answer to a request or for more of
a download fails the pull, and the error names it, or the proxy that Dagu reaches
it through. A download that is slow but still moves has no limit of its own; the
timeout of the step applies.

The step's log names the reference and the digest when a sandbox is made. It says
that a pull is running, and from time to time how much of the image is downloaded.
Each step that waits for the sandbox says so, not only the one that came first.
Dagu downloads one image at a time on a host, as [Disk Space](#disk-space) says,
and a step whose download waits for its turn says so.

### Hosts

A host that cannot start a sandbox fails the step before its command runs. The
error names what is missing and how to add it. Dagu never runs a sandboxed step on
the host or in a container instead.

| Host | Needs |
| --- | --- |
| Linux on x86-64 or ARM64 | Unprivileged user namespaces, and a data directory on a file system that is not mounted `noexec` |
| macOS on Apple silicon | The ARM64 build of Dagu, not the x86-64 one under Rosetta, and hardware virtualization, which a Mac that is itself a VM can lack |
| Dagu in a container, on any host | Cannot run a sandbox, whatever the container allows |
| Other | Cannot run a sandbox |

Hardware virtualization is not needed on Linux. Where AppArmor restricts
unprivileged user namespaces, as on Ubuntu 23.10 and later, no package of Dagu
lets `dagu` make them, and the error names the profile that does.

Dagu runs in a container when `KUBERNETES_SERVICE_HOST` is set, or `/.dockerenv`
or `/run/.containerenv` exists, as for the environment that a worker reports in
[Spec 108](108-peer-transport.md#environment). The error there names only that.

In a container, on a host of the row Other, and with the x86-64 build of Dagu
on macOS, Dagu never starts a sandbox, whatever the host adds. There,
`dagu sandbox` offers only `check` in its help, and the UI makes no sandbox on
that host, opens no terminal of one, and shows no field `sandbox` to copy. On
the hosts of workers that can run sandboxes, the UI still does all three.

Dagu uses only the sandbox programs of its own release. They are beside `dagu` in
the release archives, which the installer and `dagu upgrade` install, in Homebrew,
in the `.deb` and `.rpm` packages, and in Dagu Desktop on macOS. The npm package,
Dagu Desktop on Linux, and the command line tool that Dagu Desktop installs lack
them. If they are missing or are not the ones of the release, a step or a shell
fails and says so, and how to get them, before Dagu pulls an image or makes a
sandbox. When the cause is that an upgrade replaced `dagu`
while the Dagu process that opens the sandbox ran, the error says to restart Dagu.
A sandbox that runs keeps the programs of its release until it stops.

Processes of Dagu that share a data directory on a host share its sandboxes and
the limits of [Configuration](#configuration). Each data directory has its own.

### Workers

A worker runs the sandboxed steps of a DAG run in sandboxes on its own host,
with its own configuration, as this spec says for the host of the server.

- A DAG run that has a sandboxed step goes only to a worker whose host can
  start a sandbox. A step counts also in the body of `foreach`, as a handler,
  by the `sandbox` of the DAG, and in a local DAG of the file, which the run
  can run in its process. A child DAG run that goes to a worker of its own, as
  with `worker_selector`, counts with its own steps. The run of a step with
  `nodes` on a worker node counts none, since that step runs as without a
  sandbox.
- The steps of a child DAG of another file that runs in the process of its
  parent on a worker, as one without `worker_selector` does, do not count for
  the parent. The child runs its sandboxed steps when that worker can run a
  sandbox, and fails otherwise. A DAG that calls such a child gives it a
  `worker_selector`, or makes it a local DAG of its own file, so that a worker
  that can run a sandbox runs it.
- A worker checks its host as it starts. While the host cannot start a
  sandbox, the worker checks it again each minute, takes every other run, and
  takes runs with sandboxed steps from the first check that passes. It logs
  once, as information and not as a warning, that it takes no run with a
  sandboxed step, and that `dagu sandbox check` on its host tells what the
  host lacks. A worker where Dagu never starts a sandbox, as [Hosts](#hosts)
  says, checks nothing and logs nothing of it. A worker of the embedded
  engine checks nothing either, and takes no DAG run with a sandboxed step.
- While no matching worker can run a sandbox, such a run waits, or fails, as
  for any other thing that its matching workers lack. Its reason says that no
  matching worker can run a sandbox, and that `dagu sandbox check` on the host
  of a worker tells what it lacks.
- The named sandboxes of a run on a worker are those of the run's namespace,
  by its ID, which the coordinator gives with the run. Runs of other
  namespaces never share them, also on a worker whose registry holds no
  namespace of the server. A sandboxed step of a run of another namespace than
  the default one fails before its command when its coordinator does not give
  the name of the namespace, as one of an older release does, or one that
  cannot read the namespace from its registry, and uses no sandbox.
- When the sandbox of a step on a worker does not open, or does not make the
  command of the step, the error names the worker on whose host the sandbox
  is. A command of `dagu sandbox` that the error gives, and the host that it
  names, are those of the worker.
- A sandbox of a DAG run on a worker ends with the run there, also when the
  server stops the run, when the worker stops or is killed, and when the worker
  loses its coordinator. A retry that runs on another worker starts with a new
  one there.
- The step's log and its details show the sandbox of a step on a worker as of
  a step on the host of the server.
- A worker where Dagu never starts a sandbox, as [Hosts](#hosts) says, or of
  an older release reports no host, and the UI shows nothing of the sandboxes
  of its host.

### Configuration

| Key | Default | Meaning |
| --- | --- | --- |
| `sandbox.max_memory` | Half the memory of the host, rounded to the nearest GiB, and at least `512MiB` | The `memory` of the sandboxes that run at once, together |
| `sandbox.max_cpus` | `0`, no limit | The `cpus` of the sandboxes that run at once, together |
| `sandbox.max_disk` | `60GiB` | Space for all images, builds of CLIs, and sandboxes together |
| `sandbox.keep_unused` | `0`, never | How long a named sandbox that no step and no shell uses is kept, as [Disk Space](#disk-space) says |
| `sandbox.default_image` | `node:26` | The `image` of a sandbox that Dagu makes for a description without one |
| `sandbox.default_cpus` | `2` | Its `cpus` |
| `sandbox.default_memory` | `4GiB` | Its `memory` |
| `sandbox.default_disk` | `20GiB` | Its `disk` |
| `sandbox.deny_network` | None | Destinations that no sandbox reaches, as entries of `network`. An entry without a port means every port |

These are the settings of a host. Each key has a variable of `DAGU_SANDBOX_` and
the key in capitals, such as `DAGU_SANDBOX_MAX_MEMORY`. A person also sets each
key but `deny_network` in the [UI](#settings-of-a-host). A value comes from the
first of these that sets it: the variable, the config file, the UI, and the
built-in default. The UI writes its values to one file in the folder of the
sandboxes of the host, which each Dagu process of the host reads whenever it
needs a value, so that a value of the UI needs no restart.

- A size is written as for `memory` and `disk`, and `max_memory` and
  `default_memory` are at least `64MiB`. `max_cpus` is a whole number, or `0`
  for no limit, and `default_cpus` follows the rule of `cpus`.
  `default_image` is a text that is not empty. `keep_unused` is a duration,
  such as `14d` or `12h`, or `0` for never.
- A command of Dagu fails at its start on a value that breaks its rule, and
  names the key. The UI refuses such a value too.

A running sandbox holds its `memory` and its `cpus` of `max_memory` and
`max_cpus` from its start until it stopped. A stopped sandbox holds none.

- When a sandbox that a step or a shell needs does not fit, Dagu stops idle
  sandboxes, the one idle the longest first, until it fits. Otherwise the step
  or the shell waits, and its log says what the sandbox needs, what the
  running sandboxes hold, and the limit. Its timeout counts. Sandboxes take
  their turns in the order in which they asked, so that small ones do not keep
  a large one waiting.
- A sandbox that restarts with other sizes gives back what it held, and waits
  for its turn with the new sizes.
- A sandbox whose `cpus` or `memory` alone is over a limit fails the step or
  the shell before its command, also while it runs from before a lower limit,
  and the error names the size, the limit, and its key.
- A lower limit stops no sandbox that runs. A new limit counts for the next
  start, also of a step that waits already.

The defaults count only when Dagu makes a sandbox: for a step, with a name or
without, for `dagu sandbox shell`, and for a sandbox that a person makes in the
UI. A sandbox that exists keeps its own, as
[Which Sandbox a Step Uses](#which-sandbox-a-step-uses) says. The default
`cpus` and `memory` are never more than `max_cpus` and `max_memory` allow, so
that a sandbox without sizes starts on every host.

### Disk Space

- Dagu deletes a named sandbox by itself only when `keep_unused` is set: then one
  that no step and no shell used for that long. It looks for such sandboxes
  when it starts or stops a sandbox on the host, so that a host where no
  sandbox runs deletes none. It never deletes one for space, and never by
  default. A sandbox of a run goes with its run.
- Images and builds of CLIs are caches. Dagu deletes an image that no sandbox
  needs, and a build of a CLI that no step or shell holds, when none used it for
  14 days.
- Before Dagu makes a sandbox or adds an image or a build of a CLI, it brings the
  space in use below `max_disk`. It deletes images that no sandbox needs and
  builds of CLIs that no step or shell holds, in the order of their last use. If
  that is not enough, the step or the shell fails. Its error names the limit and
  the named sandboxes of its namespace that no step or shell uses, with their
  sizes, the largest first, and says how to delete one: on the page Sandboxes,
  or with `dagu sandbox rm`. It gives the space that those of other namespaces
  take.
- Dagu downloads one image at a time on a host. A download takes its turn before
  the check above, so that the check counts the images of the downloads before it,
  and keeps it until the sandbox that needs the image is made, so that the next
  check does not take the image for unused. An image that the host has needs no
  turn. A step or a shell whose download waits for its turn says so in its log at
  once, and waits as long as the downloads before it take, also those of other
  namespaces. Its timeout counts.
- What Dagu downloads of an image stays on the disk until the image is stored. The
  two together take at most `max_disk`, or the step or the shell fails. Until the
  check before the sandbox is made, which counts the image, the space in use can
  pass `max_disk` by what the download wrote, and by the builds of CLIs that
  download beside it.
- Dagu never deletes a sandbox that is in use, nor a build of a CLI from when a
  step, a shell, or a sign-in takes it until it ends, and never changes files of
  a working directory to free space. It never deletes a sign-in that it keeps by
  itself, and such sign-ins do not count toward `max_disk`.
- Deleting a namespace deletes none of its named sandboxes. They stay on the host,
  and this section applies to them as to others. A person stops and deletes them
  with the [commands](#commands) or on the [page](#ui-and-rest-api). No step or
  shell makes a sandbox in a namespace that does not exist, except a shell on
  the host of a worker that cannot know of the deletion, as
  [Commands](#commands) says.

A DAG run leaves nothing on the host that this section does not count, except its
working directory, logs, and artifacts, and the credential of a sign-in that a CLI
renews, with its locks.

### Limits

- A process that takes the sandbox over `memory` is killed, or another process
  of the sandbox is. A step whose command is killed for this fails, and its log
  names the limit. A sandbox that stays over `memory`, as with files in memory,
  ends.
- A write that would take the sandbox over `disk` fails as on a full disk. The log
  of the step names the limit. The working directory does not count.
- On macOS, `memory` is the memory of the sandbox's VM, and `disk` the size of
  its disk. The kernel of the VM and Dagu's programs in it use a part of the
  memory, and the file system a part of the disk. A larger `disk` keeps the
  files, but a smaller one fails the step while the sandbox keeps files: the
  disk does not shrink. A disk grows on a clone of it, which takes the place of
  the disk only once the sandbox started, so that a start that fails leaves the
  disk as it was. The data directory is on a volume that makes clones, as
  APFS does; on another one, a larger `disk` fails the step and says why.

### Commands

| Command | Result |
| --- | --- |
| `dagu sandbox check` | Says whether this host can run a sandbox. If not, it lists what is missing, prints the commands that add it, and exits with 1 |
| `dagu sandbox ls` | Lists the named sandboxes: name, state, image, the CPUs, memory, and disk with which each started last, size, and last use, and after them why the kept files of a stopped sandbox may lack changes. `--json` prints them as JSON |
| `dagu sandbox shell NAME [-- COMMAND]` | Runs a shell, or the command, in the sandbox with a terminal, and exits with its exit code. If there is no sandbox of the name, it makes one and says so |
| `dagu sandbox stop NAME` | Stops a sandbox and keeps its files, and waits until it stopped. It says so when the save of the files takes a moment. It fails when the sandbox is in use or a step waits for it. If Dagu cannot save the files, the sandbox stops, and the command fails and says why |
| `dagu sandbox rm NAME` | Deletes a sandbox and its files, sign-ins included, and waits until they are gone. It fails when the sandbox is in use or a step waits for it |
| `dagu sandbox sign-in [CLI]` | Signs the CLI in for the namespace, as [Agents](#agents) says, and says whether it did. Without a CLI, lists the CLIs that a person can sign in, and whether each is |
| `dagu sandbox sign-out CLI` | Deletes the credential of the CLI for the namespace. It fails when there was none. A sign-in of the CLI that runs meanwhile keeps nothing, and a step that runs the CLI meanwhile can fail |

The commands act on the host that they run on, and need the rights of the user that
runs Dagu there. All but `check` take `--namespace`, like other commands. `ls`,
`stop`, and `rm` also take the ID of a namespace that no longer exists while
sandboxes of it stay on the host, and the ID alone, since a namespace created
again may have its name. `ls` shows that ID beside the name that the namespace
had. `shell` takes only a namespace that exists. `sign-in` and `sign-out` take a
namespace that exists, or the ID of a namespace that the registry of the host
does not hold, as the error of a step on a worker names it.

The registry of the host of a worker need not hold the namespaces whose runs on
the worker made sandboxes there. The commands, `shell` included, take such a
namespace by its name or its ID, and `ls` does not mark it as one that no longer
exists. That host cannot know when such a namespace is deleted, so `shell` there
can still make a sandbox in it. A name that more than one such namespace had
takes none of them, and the error names their IDs. The `dagu sandbox rm` that
an error gives, for a sandbox made from another image or for a full disk, names
such a namespace by its ID. A namespace that the registry
of the host holds when a run on a worker opens its sandbox, as when the worker
shares the data directory of the server, is not such a namespace: once deleted,
it is one that no longer exists, as on the host of the server.

`shell` makes a sandbox with the defaults of the host, as
[Configuration](#configuration) says, and from the image of `--image` if it is
given. A step that uses the sandbox later and writes other settings gives it
these, as [Which Sandbox a Step Uses](#which-sandbox-a-step-uses) says. With
`--image`, `shell` fails for a sandbox that was made from another image.
`shell` takes a sandbox with the settings that it has, but
`sandbox.deny_network` of the configuration: like a step, it waits until a
sandbox that runs with another one is idle, and Dagu then restarts the sandbox.

`shell` starts in `/root`. It sees no folder that Dagu shares for a step, as
[Files](#files) says, and no sign-in that Dagu keeps. It finds the CLIs that Dagu
downloaded on the host, and takes the build of the CLI that is its command, as
[Agents](#agents) says.

`sign-in` runs the sign-in of the CLI that needs no browser on the host: the CLI
shows a link to open in a browser anywhere, and then takes the code that the page
shows, or waits until the code that it shows is entered there.

The shell is the one that `/etc/passwd` of the sandbox names for root, or
`/bin/sh`. The command gets a terminal when the standard input and output of
`shell` are terminals, and the terminal follows the size of the one of `shell`.
Otherwise the command reads and writes them as they are. A command that a signal
ends gives the exit code 128 and the number of the signal. `shell` passes on to
the command the signals that would end it on the host.

### UI and REST API

The UI shows the named sandboxes of the host that the Dagu server runs on, and
of the hosts of the workers that manage theirs, as [Workers](#workers) says.

| Place | Content |
| --- | --- |
| The page Sandboxes | For each sandbox: name, namespace, state, image, size, last use, and the steps that use it now, with links to their runs, and a mark on a stopped sandbox whose kept files may lack changes. If the host cannot run a sandbox, what is missing and the commands that add it. For each host, the CLIs that a person can sign in for the selected namespace, and whether each is. For each host where Dagu starts sandboxes, its [settings](#settings-of-a-host) |
| The page of a sandbox | What the page Sandboxes shows of it, why its kept files may lack changes, the digest of its image, its CPUs, memory, and disk, the field `sandbox` that uses it in a DAG, and its terminal. For a name without a sandbox, that there is none |
| The details of a step | The name of its sandbox, the image and its digest, the refused destinations, each with the entry of `network` that allows it, each limit that the sandbox reached while the step ran, and each of Claude Code and Codex that had no sign-in and no key. Those of a body step of `foreach` show no sandbox |
| The page of a DAG | Before a run, each of Claude Code and Codex that a step of the DAG runs in a sandbox without a model connection, a credential of its own, or a sign-in, as below |
| The form of a step in the editor of a DAG | Where the step runs: on the host, in the sandbox of the DAG, or in one of its own, with its name, image, setup, network, excluded folders, and limits |

A person can do this with a sandbox on these pages, with the results of the
commands of the same name:

| Action | Needs |
| --- | --- |
| See the pages | The right to see the DAGs of the namespace |
| Stop | The right to run the DAGs of the namespace |
| Delete | The role `admin` |
| Make a sandbox, and open a terminal in one | The role `admin`, built-in authentication, and a server whose permissions `write_dags` and `run_dags` are on, as a shell runs commands where the steps of DAGs run. `terminal.enabled` governs only the shell of the host of the server |
| Sign a CLI in | As for a terminal |
| Sign a CLI out | The role `admin` |
| Change the settings of a host | The role `admin` |

- The page Sandboxes shows the sandboxes of a namespace that no longer exists to
  a person who can see the DAGs of every namespace, marked apart from those of a
  namespace that has its name now. A stop of one needs the right to run the
  DAGs of every namespace, and a deletion the role `admin` in every namespace.
  No terminal opens in it. The REST API names such a namespace by its ID.
- Before a deletion, the UI says that installed tools and sign-ins go too.
- A person makes a sandbox with its name, an image, and a namespace that
  exists. The UI makes it as `dagu sandbox shell --image` does and opens its
  terminal at once. For a name that a sandbox of the namespace has, it leads to
  the page of that sandbox instead. The dialog shows the default image and
  sizes of the host where it makes the sandbox, which the sandbox gets.
- A terminal opens only when a person asks for it on the page of the sandbox: a
  visit or a link does not make a sandbox, start one, or open a shell.
- A terminal is a shell of `dagu sandbox shell`: the sandbox is in use while it is
  open. The limits of
  the web terminal on sessions apply. The audit log has the start and the end
  of each terminal, with the person, the time, and the address; the start names
  the sandbox, and the end why the terminal ended. It has nothing that is typed
  in a terminal, which can answer a prompt for a password or a key. Each stop and
  deletion that Dagu agreed to is in the audit log too, also when its caller
  left.
- Where the web terminal cannot open the shell, because the server has no
  built-in authentication or does not let people write and run DAGs, or the
  sandbox is on a remote node, the UI says so and gives the command of
  `dagu sandbox shell` that opens it on the host of the sandbox, which it names.
- The page of a sandbox says when its terminal ends, and shows the state of the
  sandbox after a terminal opens, a stop, and a deletion.
- A stop or a deletion that Dagu agreed to goes on after its answer, which waits
  at most 10 seconds for the end and says whether the sandbox ended, or still
  stops. The dialog closes either way, and a sandbox that still stops shows as
  stopping, with its stop disabled. While a sandbox stops, the page Sandboxes
  and the page of a sandbox read the sandboxes again every 5 seconds, only
  while the tab is visible, and they poll at no other time.
- A sign-in opens in a terminal of its own once a person asks for it, on the
  page Sandboxes or in the details of a step. The terminal ends with the CLI,
  and the UI then says whether the CLI is signed in. The audit log has the
  start of the terminal with the CLI. Where the terminal cannot open, the UI
  gives the command of `dagu sandbox sign-in` instead, as for a shell, which
  names a namespace by its ID on the host of a worker. Before a sign-out, the UI
  says what goes with the sign-in, and the audit log has the sign-out.
- The details of a `harness.run` step that failed because Claude Code or Codex
  had no sign-in and no key offer the sign-in of that CLI for the namespace of
  the run, on the host where the step ran, also for a run on a worker that is
  connected and manages the sandboxes of its host. For a person who may retry
  the step, a sign-in that ends with the CLI signed in opens the retry of the
  step, with its dialog, once the sign-in closes. A sign-in that the UI did not
  see end, as one by the command, retries nothing. For a run on another worker,
  they say to run the command that the error of the step names on the host of
  that worker.
- Otherwise, the details of a `harness.run` step that failed in a named sandbox
  lead to the page of that sandbox, where a person can sign its CLI in, also for
  a run on a worker that is connected and manages the sandboxes of its host. For
  a run on another worker, they give the command of `dagu sandbox shell`
  instead, and name the worker on whose host it opens the sandbox.
- Before a run, the page of a DAG shows a line for each of Claude Code and Codex
  that a `harness.run` step of the DAG runs in a sandbox on the host of the
  server without a model connection, a credential of its own, or a sign-in for
  the namespace. A step gives the CLI a credential of its own through its own
  variables, as [Agents](#agents) says. The line names the CLI and the host,
  once for each, and offers the sign-in to a person who may sign a CLI in. It
  shows to a person who can run the DAG, and does not stop the run.
- The line names a CLI only where Dagu can tell before the run that the step
  gets none of these. The variables of a step are those that a run started
  without a choice gives it: of the DAG and its base configs, its params, the
  secrets that the step may read, its `.env` files, its default profiles, the
  step and each `foreach` step around it, and the output of each step. A
  variable whose value only the run resolves, such as a reference, counts, and
  an empty one does not. An option of the step that gives the CLI another route
  or credential counts as one. A profile or a param chosen at the start can
  still give one.
- There is no line where the sandbox can give the CLI what Dagu does not see:
  a sandbox of another image than `node:26`, also one that the default image
  of the host gives, and a named one made from another image. Nor is there one
  where a `.env` file does not load, or its path or `working_dir` refers to
  what only the run resolves.
- The line offers the form of the step on its model connection to a person who
  can edit the DAG, where that connection serves the CLI: no fallback of the
  step runs the CLI, and the YAML in the editor writes the step with
  `action: harness.run`. A body step of `foreach` and a handler of a base
  config have no form of their own.
- A run that goes to a worker, or whose node is chosen at its start, has no
  line: it can run on any of several hosts, which differ in sign-ins and in
  their `.env` files, and the server asks no worker before a run, so a host
  that does not answer changes nothing.
- A server on a host where Dagu never starts a sandbox, as [Hosts](#hosts)
  says, shows no line: the step fails there whatever the sign-ins.
- A remote node names the CLIs of its own host. One that cannot tell, as one of
  an older release, shows no line, nor does a server that cannot read its own
  sign-ins.
- The page reads the line when it opens, again after a saved change and when a
  sign-in closes, and never polls. It reads nothing for a DAG without such a
  step.
- The pages of sandboxes change the settings of no sandbox. The DAG describes
  them, and the form of a step writes the field `sandbox` of that step.
- The entry of `network` that allows a refused destination is the destination
  as `network` writes it, without port 443. For a destination that leads to the
  host, through an address of the host or a loopback or unspecified address,
  it is `host.internal` with the port, the name under which a sandbox reaches
  the host. No entry allows a link-local, multicast, or cloud metadata
  address, a destination that `sandbox.deny_network` refuses, or the host on a
  port on which it refuses `host.internal`. A destination in which a secret of
  the run is masked gets no entry, since an entry taken from it can hold a
  part of the secret. A name that `network` does not list was not looked up:
  once it is listed, a later run can refuse it for its addresses.
- The details of a step give a button for each refused destination that an
  entry allows. It adds the entry to `network` in the YAML that the editor of
  the DAG has open, as one edit that undo takes back, and saves nothing and
  starts no run. The entry goes where the sandbox of the step is described: in
  the step, in the DAG for a step that takes the sandbox of the DAG, or in each
  place that describes the name of a named sandbox. `true` and a sandbox
  without `network` get `["*", entry]`, since they reach every public address.
  A list keeps its comments and its style. A row whose entry the YAML has, also
  before the click, says so instead.
- The details give no button where the edit could change no DAG or another one:
  for a person who may not edit the DAG, while its YAML does not parse, in the
  view of the definition that a run used, while the editor shows another DAG
  of the file, and for a run of another DAG, such as a sub-run of another DAG
  of the file. A step whose sandbox the YAML does not describe, as one of a
  custom action, gets a line that says so, and so do a sandbox that YAML
  shares through an anchor, an alias, or a merge key, and a named sandbox
  while a step without `sandbox` runs a custom action or step type, whose
  template can describe the name too.
  A run of another version of the DAG finds its step by name, and a run of a
  remote node edits the DAG of that node.
- The form of a step offers a sandbox to a step that
  [can have one](#which-steps-run-in-a-sandbox), and says why another step
  cannot. It names the sandbox of the DAG as the place of a step only where the
  definition of the DAG that the server builds, with its base configs, makes it
  the default of the step, and leaves the place of a step of a custom action to
  the action. The validation of the DAG reports the rules that depend on
  agents.
- The form reads the step and the DAG as the loader does, merge keys included,
  and leaves a value that YAML shares through an anchor, an alias, or a merge
  key to YAML.
- For the name, the form suggests those that the DAG uses and the named
  sandboxes of the namespace on the host of the server. It reads these when a
  person opens the list, or when it shows a step that describes a named
  sandbox, for its image, and never polls them. It takes any other name. It
  writes a name that another part of the DAG describes in the string form,
  which takes the settings of that part, and says so before and after the
  pick.
- Otherwise the form writes the field as a person writes it in YAML, and keeps
  comments, references, and values that it cannot show. An entry of a list
  keeps its comment. The field `sandbox` of the DAG itself is written in YAML.
- The form shows each setting as the field gives it, a default as the default
  and an empty list as none, and no choice gives the sandbox more of the
  network or of the host than the form shows. An image or a size that the
  step leaves out comes from the host that runs the step, so the form names
  none: it says that a named sandbox keeps the size that it has, and that a
  new sandbox gets the default of its host.
- The form offers a sandbox also where the host of the server cannot run one.
  For a DAG of the server itself, not of a remote node, it then says that a
  worker that can must run the DAG.
- The editor gives a new `harness.run` step, one that the list of steps adds,
  a sandbox named after the DAG, in a DAG without a sandbox where the step
  [can have one](#which-steps-run-in-a-sandbox), when a host where the runs of
  the DAG go can run one now. A new `agent.run` step gets none: it grants its
  agent nothing, so a sandbox adds the download of an image and no protection,
  and its author adds one with the field.
  - The name is the name of the DAG in lowercase, each run of characters other
    than letters and digits a `-`, without `-` at either end. A name of the DAG
    that leaves none gives `sandbox: true`, a sandbox of the run, which shares
    nothing with another DAG.
  - The step gets `sandbox: { name: ... }`, or the string form where another
    part of the DAG describes that name with other settings, which the step
    then takes.
  - The step gets none where Dagu cannot add to a sandbox the program of its
    provider, or of a `fallback` entry that the DAG or its base config gives
    it, as [Agents](#agents) says: a CLI whose build Dagu does not know, or a
    program that an entry of `harnesses` names by a path or by another name.
  - The server tells where the runs go as it does for a run, base config and
    default execution mode included: to the host of the server, which can when
    its check passes and the `cpus` and `memory` that the sandbox of the step
    writes are each at most `sandbox.max_cpus` and `sandbox.max_memory`, or to
    the connected workers that the `worker_selector` takes, one of which must
    report a host that can. A worker does not report its limits, so only the
    host of the server is held to them. A `worker_selector` with a reference
    takes no worker before the run. Where the server cannot check a host, the
    step has no sandbox, and the validation still answers.
  - The editor takes the field, by action, from the validation of the DAG in
    the REST API, and the list shows it before the pick. A new step has no
    sandbox until the first validation answers, while the text has errors, and
    in another DAG of the file.
  - The editor changes no step that the DAG has, none that a person copies or
    writes in YAML, and no step whose action changes.
- The REST API has what the page Sandboxes shows, and stop, delete,
  sign-out, and the change of the settings of a host, with the same rights. A
  request names the host of a worker by its ID, and the host of the server
  without one. A stop or a deletion that Dagu agreed to answers 204 when the
  sandbox ended within 10 seconds, and 202 otherwise.
- `GET /dags/{fileName}/sign-ins` gives the line of a DAG, to a person who can
  see the DAG: the host, and each CLI with the first step that runs it and
  whether a model connection of that step serves it. `GET /dags/{fileName}`
  says in `sandboxSignIns` whether it can name one.
- The definition of a DAG in the REST API says of each step and handler
  whether a sandbox of the DAG is its default, base configs included.
- A run in the REST API has, for each step, what its details show of its
  sandbox.
- The MCP tools read the sandboxes ([Spec 021](021-mcp-read-tool.md)), and stop
  and delete them with the same rights ([Spec 036](036-mcp-execute-tool.md)).
  They neither list nor change the sign-ins that Dagu keeps.
- An artifact whose name ends in `.diff` or `.patch`, and which holds a unified
  diff as `git diff`, `git show`, `git format-patch`, and `diff -u` write it,
  shows as a diff wherever the UI shows artifacts, the task of a person
  included. Dagu makes no diff itself.
  - Each file shows its path, whether it is new, deleted, renamed, copied, or
    binary, whether it is a symbolic link, an executable, or a submodule, a
    change of its mode, the counts of its added and removed lines, and its
    hunks with the numbers of their lines on both sides. A combined diff of a
    merge numbers the lines of the result only. A sign marks each added and
    removed line, besides its colour.
  - A path shows each of its spaces. A path with a quote, a backslash, or a
    character that does not show as itself, such as a tab, one that turns the
    direction of text, one that shows as nothing, or a space other than the
    plain one, shows in quotes with the escapes of git.
  - A diff of several files starts with a list of them, which leads to each.
    A file folds. Files start open until they hold 10,000 lines together, and
    a file that would pass that starts folded.
  - Lines between the files, such as the message of a patch, and lines that no
    hunk counts show as text. Raw shows the whole text as it is, and other text
    under such a name shows as text.
  - A preview that is cut short says so and shows what it holds, and an
    artifact too large for a preview says so, as for any text.

The sandboxes of the hosts of workers:

- A host is the folder of sandboxes of a data directory, which has an ID of
  its own. Workers that share it, and those that share the folder of the
  server, are one host, which keeps its ID when they restart, so that the
  address of the page of a sandbox outlives a restart. The UI names a host by
  the ID set for a worker of it, or else by the name of its machine. The ID
  names the folder and not the machine: machines that share a data
  directory, as on a shared volume, are one host, and a request goes to a
  connected worker of any of them.
- A request goes only to a worker of its host, also when a worker of another
  host has the same ID. The coordinators know a worker by its ID, so of two
  such workers, the pages show the host of the one that reported last.
- The page Sandboxes shows the sandboxes of each host apart. Those of the
  server show at once, those of a worker when the worker answers. The page
  says so for a worker that does not take a request within 5 seconds and
  for a host without a connected worker, and neither delays nor hides
  another host. While no worker manages the sandboxes of its host, and while
  no coordinator runs, the page looks as for the server alone. While the
  workers of a coordinator cannot be read, the page shows the other hosts
  and says that some are missing; the log of the server says why.
- A person makes a sandbox on the host of the server or of a connected worker
  that can run one, and the page of a sandbox and the confirmation of its
  deletion name its host. The same name on two hosts names two sandboxes.
- The server asks a worker only for what a person does on these pages. A
  request starts at the next heartbeat of the worker, within about a second.
  A worker that waits for its runs to end before it stops answers until it
  stops.
- A worker answers the requests to the host that its heartbeats report. Its
  certificate binds neither its ID nor that host (Spec 116), so any worker
  that the coordinators accept can answer for any host, terminals included.
- The rights are those above, by the namespaces of the server. A sandbox of a
  namespace that the server deleted is one of a namespace that no longer
  exists, as above. A sandbox of a namespace that only the registry of the
  host of the worker holds, as one of a run that the host started itself,
  shows by the ID of that namespace, marked apart and not as deleted, only to
  a person who can see the DAGs of every namespace, with the rights of such a
  person above. No terminal opens in it.
- A stop, a deletion, a sign-out, a change of the settings, and the open of a
  terminal on a worker fail as on the host of the worker, with the same error,
  and answer as on the host of the server. A request that the worker did not
  take did nothing, and the UI says so. One whose answer was lost may have
  been done: the UI says that its outcome is unknown, reads the sandboxes or
  the settings again, and does not send it again. A stop or a deletion whose
  answer of the end was lost after the worker said that Dagu agreed to it goes
  on, and answers as one that did not end within 10 seconds.
- A terminal on a worker ends, with its shell and its use of the sandbox, when
  the page closes, when a connection between the browser and the worker
  breaks, and when the server, a coordinator between them, or the worker
  stops. It says why.
- The audit log names the host and the worker of each stop, deletion,
  sign-out, change of the settings, and terminal on a worker. It has a stop, a
  deletion, a sign-out, or a change of the settings whose answer was lost too,
  as of an unknown outcome.

#### Settings of a Host

A person sets in the UI the settings of [Configuration](#configuration) that
belong to a host: its limits, the defaults of a new sandbox, and
`keep_unused`.

- The page Sandboxes shows one line for each host where Dagu starts sandboxes:
  the memory, CPUs, and disk that its sandboxes use together, each with its
  limit or with none, and when Dagu deletes an unused sandbox. The page reads
  it with the sandboxes of the host, and again when they change and when a
  person refreshes the page. It never polls the line by itself.
- An admin changes them in one dialog, in three groups: the limits of all
  sandboxes of the host together, what a new sandbox gets for a key that its
  description leaves out, and the days after which Dagu deletes an unused
  sandbox. Each field says its default on that host. A value that a variable
  or the config file of the host sets shows, read-only, with the variable or
  the file. An empty field returns its setting to the default.
- A save sets every value of the dialog at once, and applies at once to what
  Dagu starts next on the host, without a restart. A lower limit stops no
  sandbox that runs, and a new default changes no sandbox that exists. The
  audit log has each save, with the old and the new values.
- `GET /sandboxes/settings` gives the settings of a host to a person who can
  see the page Sandboxes. For each: the value that applies, which is absent
  for no limit and for never; the built-in default on that host; and where the
  value comes from: a variable, which it names, the config file, which it
  names, the UI, or the default. The value of `default_cpus` and
  `default_memory` is the one that its source sets, which a new sandbox gets
  only as far as the limits allow. For a limit, it also gives what the
  sandboxes use now and what the host has. `PUT /sandboxes/settings` sets
  what the UI sets, all at once: a setting that the request leaves out
  returns to its default. It refuses a field that it does not know, so that
  a misspelled setting returns no other to its default.

## Errors

`dagu validate` refuses, and names the step and the field:

- a key that the object does not have, or a value of another type
- a string that no object in the document describes
- two objects of one name that differ, but in a size that one leaves out
- `false` on a DAG
- a string, or a `name` without a reference, that breaks the rule of a name
- `sandbox` on a step whose action cannot run in one, or that runs on another
  host: with `nodes`, or a `run` step of a DAG with `ssh` or `node: required`
- `sandbox` together with `container` on one step, or on one DAG
- a step with `sandbox` in a DAG with `container`, and a step with `container` in a
  DAG with `sandbox`, unless the step sets `sandbox: false`
- an empty `setup`, or one of white space only: the error says to remove the key
- an entry of `exclude` that is absolute, has `..` or an empty or `.` part, or
  ends in a slash
- an entry of `network` that is not `"*"` or a literal host name, wildcard, or
  address, or has a port out of range, and `host.internal` without a port
- `sandbox` on a step that [Agents](#agents) excludes

These fail the step before its command runs. The error gives the reason:

- an `image` that is empty once its references resolve
- a `name` that breaks the rule of a name once its references resolve
- the host cannot run a sandbox
- the image cannot be pulled, as when its registry sends nothing for one minute,
  or has no build for this CPU architecture
- the `cpus` or `memory` of the sandbox alone is over `max_cpus` or `max_memory`
  of [Configuration](#configuration): the error names the size, the limit, and
  its key
- the space in use stays at `max_disk` after the deletions of
  [Disk Space](#disk-space): the error names the named sandboxes of the
  namespace that no step or shell uses, and how to delete one
- a place of [Excluded Folders](#excluded-folders) is a file or a symbolic link, or
  Dagu may not reach the folder of a path
- a named sandbox was made from another image than the one that the step names
- a shared path, such as the working directory, or the `stdin`, `stdout`, or
  `stderr` file passes through a symbolic link in a folder that was shared with a
  sandbox, or is a path that [Files](#files) does not allow
- the kept files of the sandbox cannot be read or restored, as when they do not
  fit a smaller `disk`, or on macOS, for any smaller `disk`, or are damaged in a
  way that only the start of the sandbox finds. Dagu keeps them for a later start
- a shared file on macOS is on another volume than the data directory
- on macOS, a larger `disk` while the data directory is on a volume that makes
  no clones
- the shell or the CLI is not in the sandbox, and Dagu knows no build of the CLI
  for it, or cannot download the build, or the build fails its check
- the `setup` of the sandbox fails, as [Setup](#setup) says
- the credential of a sign-in that Dagu keeps cannot reach the CLI, as when its
  folder cannot be read, or the folder of Codex in the sandbox is no absolute
  path or lies in a shared folder

If the repository of a worktree is not shared, or git on the host cannot read the
name and email address, or Dagu cannot write them in the sandbox, the step runs,
and its log says why, as [Git](#git) says.

A command of Dagu fails before it does anything when a variable or the config
file gives a key of [Configuration](#configuration) a value that breaks its rule,
and the error names the key.

A CLI that the page of a DAG names before a run refuses nothing: the run starts,
and the step fails as [Agents](#agents) says if the CLI still has no sign-in.

A change of the settings of a host changes nothing when it sets a value that a
variable or the config file of the host sets, and its error names the variable
or the file. It changes nothing either when a value is one that the
configuration would refuse for its setting, and its error names the setting.

If Dagu cannot tell within a minute which folders of [Excluded
Folders](#excluded-folders) are gone from the host, as on a network file system
that does not answer, or the sandbox cannot delete what it kept for them, the
commands start after that minute at most, and the sandbox keeps those folders
until it starts again.

If a sandbox ends while steps run in it, those steps fail, and their error says so.
`retry_policy` applies. The next step that needs the sandbox starts it again.

If Dagu finds before the start of a sandbox that its kept files are not as Dagu
saved them, it makes the sandbox again from its image. The step's log says so.

A stop or a timeout of a step sends its signal to the processes of that step, and
kills them after the grace period that applies on the host. The sandbox and its
other steps continue.

## Examples

Every command of a DAG in one sandbox, with one step on the host, which reads no
file of the working directory:

```yaml
working_dir: ~/src/shop
sandbox: { name: dev, image: node:22 }
steps:
  - id: test
    run: npm test
  - id: report
    sandbox: false
    run: uptime
```

An agent changes a project, and another sandbox pushes it. The hooks and the
configuration of `.git` that the agent could change run in the sandbox of `push`,
which nothing else uses. Only this step gets the token, which should give access to
this repository alone:

```yaml
working_dir: ~/src/shop
secrets:
  - name: CODEX_API_KEY
    provider: env
    key: CODEX_API_KEY
  - name: SHOP_TOKEN
    provider: env
    key: SHOP_TOKEN
steps:
  - id: fix
    sandbox: { name: dev }
    secrets: [CODEX_API_KEY]
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests and commit the fix.
  - id: push
    depends: fix
    sandbox: true
    secrets: [SHOP_TOKEN]
    run: git push "https://x-access-token:$SHOP_TOKEN@github.com/acme/shop.git" HEAD
```

An npm workspace that the host installed for macOS. The sandbox installs it for
Linux in folders of its own, and the host's installs stay as they were:

```yaml
working_dir: ~/src/shop
sandbox: { name: shop, image: node:22 }
steps:
  - id: install
    run: npm ci
  - id: test
    depends: install
    run: npm test --workspaces
```

One DAG gives the named sandbox `dev` more disk. Another that names it without
sizes takes it as it is, without a restart, and a sandbox that it makes gets the
defaults of the host:

```yaml
# build.yaml
working_dir: ~/src/shop
sandbox: { name: dev, disk: 40GiB }
steps:
  - id: build
    run: npm ci && npm run build
```

```yaml
# test.yaml
working_dir: ~/src/shop
sandbox: { name: dev }
steps:
  - id: test
    run: npm test
```

The settings of a host with 32GiB of memory: its sandboxes take at most 24GiB
together, a new one gets `python:3.13` and 2GiB where its description says
nothing else, and Dagu deletes a named one that no step and no shell used for
two weeks:

```yaml
sandbox:
  max_memory: 24GiB
  keep_unused: 14d
  default_image: python:3.13
  default_memory: 2GiB
```

A named sandbox that installs a tool once, for every step and DAG that uses it.
The packages of the project come from a step:

```yaml
working_dir: ~/src/shop
sandbox:
  name: dev
  image: node:22
  setup: |
    apt-get update
    apt-get install -y ripgrep
steps:
  - id: install
    run: npm ci
  - id: todo
    run: rg TODO src
```

Two agents work on one repository at once, each in a worktree of its own branch,
in one sandbox, and commit with the name and email address of git on the host.
They can change the hooks and the configuration of the repository, so no git on
the host runs there after them: a step in the sandbox makes the worktrees, below
the working directory.

```yaml
type: graph
working_dir: ~/src/shop
sandbox: { name: dev }
steps:
  - id: trees
    run: |
      test -d .worktrees/fix-a || git worktree add -b fix-a .worktrees/fix-a
      test -d .worktrees/fix-b || git worktree add -b fix-b .worktrees/fix-b
  - id: fix_a
    depends: trees
    working_dir: .worktrees/fix-a
    action: harness.run
    with:
      provider: claude
      prompt: Fix issue 12 and commit the fix.
  - id: fix_b
    depends: trees
    working_dir: .worktrees/fix-b
    action: harness.run
    with:
      provider: codex
      prompt: Fix issue 13 and commit the fix.
```

A review in the sandbox of the DAG, on a model connection. The agent reads the
working directory and runs the tests, and nothing else, as on the host:

```yaml
working_dir: ~/src/shop
sandbox: { name: dev, image: node:22, network: [] }
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Review the last commit.
      tools:
        builtin:
          read: true
          shell: { allow: ["npm test"] }
```

A person signs Codex in once for the namespace `shop` on this host. Every agent
step of the namespace that runs Codex in a sandbox there, without its key and
without a model connection, uses the sign-in:

```sh
dagu sandbox sign-in --namespace shop codex
```

```yaml
steps:
  - id: review
    sandbox: true
    action: harness.run
    with:
      provider: codex
      prompt: Review the last commit.
```

The step that the list of steps of the editor adds for `harness.run` after the
step `build` of the DAG `Daily-report`, which has no sandbox, when a host where
its runs go can run one:

```yaml
steps:
  - name: build
    run: make
  - name: harness_run
    depends: [build]
    action: harness.run
    with:
      prompt: TODO
      provider: claude
    sandbox:
      name: daily-report
```

A sandbox for one run, which reaches one site, in the folder of the DAG:

```yaml
working_dir: .
steps:
  - id: build
    sandbox:
      image: python:3.13
      network: [pypi.org, files.pythonhosted.org]
    run: pip install -r requirements.txt && python build.py
```

The changes of an agent, saved as a diff for the person who reviews them. The
diff starts at the commit before the agent, so it holds what the agent
committed or staged as well. `git add -N` puts the new files in it. It writes
to the index of the working directory: it marks the new files there, and stages
the files that were deleted. The diff is what git reports. The agent can change
what git reads, and the sandbox `dev` that git runs in after it, so it can make
the diff leave changes out or show any text. Git runs in the sandbox too, as the
configuration of `.git` that the agent could change can run programs:

```yaml
working_dir: ~/src/shop
secrets:
  - name: CODEX_API_KEY
    provider: env
    key: CODEX_API_KEY
sandbox: { name: dev }
steps:
  - id: base
    run: git rev-parse HEAD
    output: BASE
  - id: fix
    depends: base
    secrets: [CODEX_API_KEY]
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
  - id: diff
    depends: fix
    run: git add -N . && git diff "$BASE" > "$DAG_RUN_ARTIFACTS_DIR/changes.diff"
  - id: review
    depends: diff
    action: human.task
    with:
      prompt: Review the changes.
      artifacts: [changes.diff]
```

Cases for conformance tests:

| Case | Expected |
| --- | --- |
| A step writes a file in the working directory | The host has it when the step ends, owned by the Dagu user |
| A step reads a host file outside the shared paths | Not found |
| A host process listens on a Unix socket in the working directory | The step cannot connect to it |
| A step prints its variables | None of the Dagu process |
| Two DAGs use one name; the first writes `/opt/tool` | The second reads it, also after the sandbox stopped |
| Two runs use a sandbox without a name | Neither sees what the other installed |
| Without `exclude`, the host has `node_modules/a`; the step writes `node_modules/b` | On Linux, the host has both, and Dagu made no other folder. On macOS, the host has only `a` |
| `exclude: [node_modules]`; the host has `node_modules/a`; the step writes `node_modules/b` | The host has only `a`, and the next step sees only `b` |
| `exclude: [node_modules]`; the host has `web/node_modules/a`, and `api/package.json` with dependencies; the step writes `b` in each `node_modules` | The host has only `a` in `web/node_modules`, and an empty `api/node_modules`; a step in `web` sees only `b` |
| `exclude: [node_modules]`; a workspace of 300 packages in `web`, whose `package.json` declares only `workspaces`; each package has a `package.json` with dependencies | The step writes in `web/node_modules` and in the `node_modules` of each package, and the host's stay empty |
| On macOS, the host has `node_modules/a`, an empty `wt/node_modules`, and `pkgs/node_modules/a`; the step writes `b` in each and runs `rm -rf` of `node_modules`, `wt`, and `pkgs` | The first two pass: the step finds `node_modules` empty, the host still has its `a`, and no `wt`. The third fails with `ENOTEMPTY`, and the host keeps `pkgs/node_modules/a` |
| On Linux, the same with `exclude: [node_modules]` | Each removal fails with `EBUSY`, the step finds `node_modules` empty, and the host's folders are unchanged |
| A named sandbox with `exclude: [node_modules]`; a step writes `wt/node_modules/a`; the host removes `wt` but keeps a file beside it, and the sandbox stops; a run starts it, and the host makes `wt` again | A step in `wt` finds `node_modules` empty |
| On Linux, the same with `mnt/wt`, where the host removes `wt` and leaves `mnt` empty | A step in `mnt/wt` finds `a` |
| `exclude: [./node_modules]`; the step writes in `node_modules` and `web/node_modules` | The host has only what the step wrote in `web/node_modules` |
| `web/node_modules` beside `web/package.json` is a symbolic link | The step fails, names the link, and makes nothing where it leads |
| A step writes `dist/cjs/package.json` with only `type`; the next removes `dist` | Both pass, and the host has no `dist` |
| A step connects to `169.254.169.254`, a private address, and the host | Each is refused, and the log names it. The details of the step allow the private address by its entry, the host by `host.internal` with the port, and the metadata address by none |
| `network: []` | Every connection is refused. The details allow a name and an address of the internet by their entries; the log refuses the metadata address and the host for what they are |
| A secret of the run is part of a refused name | The log and the details mask it, and give no entry for it |
| An agent with `network: []` uses a model connection and `mcp_servers` | It reaches both, and the key of the connection is not in the sandbox |
| Two steps in a sandbox name one conversation, and the agent of the second asks the person | It knows the turns of the first, and its next turn has the answer. The sandbox keeps no file of the conversation |
| A step in a sandbox has `skills` | The agent reads them, and the working directory gets none |
| An `agent.run` step without a built-in tool in the sandbox of the DAG | Its CLI runs there without the options to work without asking, without the secrets of the run and the variables of Dagu, sees neither the folders of the step nor the folder of the system of the CLI, and reaches its model, the tools of the bridge, and the MCP gateway |
| An `agent.run` step with a built-in tool in a sandbox | Its CLI runs in the working directory, and sees the folders of the step |
| The working directory alone holds the CLI of an `agent.run` step | The step fails and names the CLI |
| The working directory holds a CLI of an `agent.run` step with a built-in tool before the CLI of the sandbox in `PATH` | The CLI of the sandbox runs |
| The sandbox has a file at the folder of the system of the CLI of an `agent.run` step | The step fails, and the error names the path |
| Two `agent.run` steps in a sandbox name one conversation, the second as a chat step with `skills` | It knows the turns of the first, its next turn answers the message, and the CLI reads the skills |
| `network: ["host.internal:5432"]`, and the host listens on port 5432 of its loopback | The step connects to it at `host.internal`, and to nothing else |
| A second DAG uses the name with another image | Its step fails and names both images; what the first installed is still there |
| A second DAG uses the name without `image` | Its step runs in the sandbox that is there |
| The working directory passes through a symbolic link that the user made | The step runs in the folder that the link leads to |
| A step makes a link in the working directory to a folder of the host; the next step has the link as its working directory | The next step fails and names the link |
| A person opens a shell in a sandbox that does not exist | It is made with the defaults of the host |
| One document describes a name with `disk` and without it | `dagu validate` passes |
| One document describes a name with `cpus: 2` and with `cpus: 4` | `dagu validate` fails |
| A DAG makes a named sandbox with `cpus: 2`; another names it without `cpus`, on a host whose `default_cpus` is 1 | The second runs in it on 2 CPUs, `dagu sandbox ls` gives 2, and a sandbox of a run without `cpus` has 1 |
| `max_memory` is 1GiB; a step asks for `memory: 2GiB` | It fails before its command, and names 2GiB, 1GiB, and `sandbox.max_memory`. A named sandbox without `memory` is made with 1GiB |
| `max_memory` holds one sandbox; two steps need two at once | One waits, and its log says what it needs, what the other holds, and the limit. Both succeed |
| `max_disk` is reached while a named sandbox that no step uses is there | A step that makes another sandbox fails, and names that one, its size, and `dagu sandbox rm`. That one stays |
| A named sandbox stopped earlier than `keep_unused`; another starts | The first is deleted. Without `keep_unused`, it stays |
| A variable gives `default_memory` a size below 64MiB | Dagu refuses the command, and names the key |
| A person signs Claude Code and Codex in; agent steps without a key run them in a named sandbox, and another in a sandbox of its run | Each finds the credential where its CLI looks for it |
| A step sets the key of Claude Code, and another a token | Neither CLI gets the credential |
| A `run` step and a shell of the named sandbox look for the credential after the agents ended | Neither finds the folder or the link |
| Codex runs in a named sandbox in which a person signed it in | It uses that sign-in, which stays |
| `dagu sandbox sign-out` of the CLI | The folder is gone, and the next agent step without a key fails and names `dagu sandbox sign-in` |
| A step of an agent without a sign-in and without a key | It fails and names `dagu sandbox sign-in` and the variable of the key |
| A DAG with an agent step in a sandbox without a sign-in, a key, or a model connection | `GET /dags/{fileName}/sign-ins` names its CLI, the host of the server, the step, and that a model connection of the step serves it, and `GET /dags/{fileName}` says `sandboxSignIns` |
| The same DAG with the key of the CLI in a `.env` file | It names no CLI |
| The same DAG on a server where Dagu never starts a sandbox | It names no CLI, and `sandboxSignIns` is false |
| A step sets an output and writes an artifact | A later step on the host reads both |
| A step saves the output of `git diff` as the artifact `changes.diff` | The UI shows each file with its path, the counts of its lines, and its hunks, and Raw shows the text |
| A saved diff adds a symbolic link, and a file whose name holds U+202E | The UI marks the link as one, and shows the name in quotes with U+202E escaped |
| Two runs of a DAG use a named sandbox with `setup`, which stops between them | The script runs in the first run only, and the log of its step says so |
| Two DAGs use one name with different `setup` | Each script runs once, and each DAG finds what both installed |
| Two steps of one `setup` start at once | The script runs once, and the log of the other step says that it waits |
| `setup` prints its variables, and reads a file of the working directory | No variable of the step, and no file |
| `setup` fails, and is then repaired | The step fails before its command with the output of the script; the repaired text runs in the next run |
| A step times out while it waits for the `setup` of another step | Its error says that it timed out and that it waited for the setup of another step; its text runs in the next run |
| A step times out while its `setup` runs | Its error says that it timed out, and ends with the output of the script; the script runs again in the next run |
| A step is stopped while its `setup` runs | The step stops before its command; the script runs again in the next run |
| `dagu sandbox rm`, then a step with `setup` | The script runs again |
| Two runs use a sandbox without a name with `setup` | The script runs in each |
| `setup: ""` | `dagu validate` fails, and says to remove the key |
| The host's git has a name; the `setup` of a new sandbox reads `git config user.name` | It reads the host's name |
| The host's git has a name and email address; a step commits, then with a name that `git config --system` sets, then with one of the repository | Each commit has the host's values, but those that a configuration above them sets; `git config --system` reads its own name and no email address |
| The step sets `GIT_CONFIG_SYSTEM` to another file | `git config` gets no value of the host |
| Two steps commit at once, each in a worktree that `git.worktree.add` made | Both succeed; each log names the repository |
| A step writes `.git` to name a folder of the host; the next step runs there | The folder is not visible, and the log says why |
| A step writes `.git` and `gitdir` in `<folder>/worktrees/<id>`; the next step runs there | `<folder>` is not visible, and the log says why |
| A step makes `/etc/gitconfig` a symbolic link; the next step runs | It succeeds, and its log says why commits can lack the host's values |
| A command exits with 3 | The step fails with exit code 3 |
| `dagu sandbox rm` of a sandbox in use | Fails, and the step goes on |
| Dagu runs in a container | The step fails and says why, and its command left no trace |
| A host without user namespaces | The step fails, and its command left no trace |
