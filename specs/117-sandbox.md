# Spec 117: Sandboxed Steps

## Status

Partially implemented.

The behavior lands in parts behind the undocumented switch
`experimental_sandbox`, off by default. With the switch off, `sandbox` is an
unknown field of a DAG and of a step, and `dagu sandbox` answers as a command
that does not exist. Each part updates this status and adds conformance tests
for what the binary shows. The switch goes away when every section below is
implemented.

Implemented so far, with the switch on:

- [The Field `sandbox`](#the-field-sandbox),
  [Which Steps Run in a Sandbox](#which-steps-run-in-a-sandbox), and what
  `dagu validate` refuses.
- On Linux, `run` steps run in their sandbox:
  [Which Sandbox a Step Uses](#which-sandbox-a-step-uses),
  [Life of a Sandbox](#life-of-a-sandbox), [Files](#files),
  [Environment and User](#environment-and-user), [Network](#network),
  [Images](#images), the limits of `memory` and `disk` of [Limits](#limits),
  [Hosts](#hosts) without `dagu sandbox check`, the keys `max_memory`,
  `max_disk`, and `deny_network` of [Configuration](#configuration), and the
  errors of these. `max_disk` refuses only an image that does not fit in it.
- `dagu dry` reports each `harness.run` step with a sandbox that the dry run
  reaches, which leaves out the handlers of failure, abort, and wait. It does
  not look for the shell and the commands of a sandboxed `run` step on the
  host.

Not implemented yet:

- [Agents](#agents). A `harness.run` step with a sandbox fails before its
  command, on every host.
- Sandboxes on macOS. There, as on every host but Linux, a sandboxed step fails
  before its command.
- `sandbox.max_running`, `sandbox.keep_unused`, and the deletions of
  [Disk Space](#disk-space).
- [Commands](#commands).
- The sockets and named pipes of shared folders of [Files](#files).
- The rule of [Excluded Folders](#excluded-folders) that the host's folder is
  not visible: a command still sees it below `/.dagu/shares` (#5611).

## Scope

This spec defines:

- the field `sandbox` of a DAG and of a step, and which steps it applies to
- which steps share a sandbox, and how long one lives
- what a sandboxed command sees of the host: files, environment, and network
- how an agent CLI of `harness.run` runs in a sandbox
- the limits that an operator sets, and how disk space is bounded
- the commands of `dagu sandbox`

This spec does not define:

- `sandbox` on `agent.run`, and model connections and MCP servers in a sandbox,
  which are errors until a later version of this spec
- sandboxes on workers
- sandboxes in the UI and the REST API
- the field `container`

## Goal

A coding agent can run any command without asking, and can change nothing on
the host but the step's working directory. An author gets this by adding one
field to a step that already works.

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
is open in it. Otherwise it is idle, running or stopped.

## Behavior

### The Field `sandbox`

```yaml
working_dir: ~/src/shop
steps:
  - id: fix
    sandbox: { name: dev, image: node:22 }
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
  - id: test
    sandbox: dev
    run: npm ci && npm test
  - id: push
    run: git push
```

`sandbox` on a DAG or a step takes one of:

- an object, which describes a sandbox
- a string, the name of a sandbox that an object in the same document describes
- `false`, on a step only, which runs the step on the host

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `image` | string | Required | The OCI image that holds the sandbox's files |
| `name` | string | None | The name under which steps share the sandbox |
| `exclude` | list of strings | `[node_modules, .venv]` | Folders of the working directory that are [not shared](#excluded-folders) |
| `network` | list of strings | The Internet | The only destinations that it [reaches](#network) |
| `cpus` | integer | `2` | CPUs that it can use |
| `memory` | size | `4GiB` | Memory that it can use |
| `disk` | size | `20GiB` | Space for what it writes to its own files |

- A name has 1 to 63 characters: lowercase letters, digits, and `-`, and it
  starts with a letter or a digit.
- `image` and `name` resolve their references as `container.image` does
  (Spec 003): those of a step when the step starts, and those of the DAG
  before the sandbox of the DAG is used. A name without a reference is checked
  when the DAG loads, and a name with one when it resolves.
- The string form and the other keys are literal.
- `cpus` is a whole number from 1 to 2147483647.
- A size is a whole number with `MiB` or `GiB`.
- A document can describe a name more than once only with the same settings,
  compared as written, where a key that is left out has its default.
- A base config cannot have the field, and neither can its steps and its
  handlers. A template of `actions` or `step_types`, also one of a base
  config, can set it, as the step that it expands can.

### Which Steps Run in a Sandbox

`sandbox` on a step is valid for a step with `run` and for `harness.run`, when
the step runs on the host that runs the DAG.

`sandbox` on a DAG is the default of these steps, lifecycle handlers and the
steps of `foreach` included. A step's own `sandbox` replaces it whole. These
steps run as without it:

- other actions
- a step with `nodes`
- a `run` step of a DAG with `ssh`, or with `node: required`
- a `harness.run` step whose provider and `fallback` entries are all remote
  agents

An `agent.run` step, a step with a `container`, and a `harness.run` step that
[Agents](#agents) excludes cannot run in the sandbox of the DAG. They are errors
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
- Without a name, it uses a sandbox of its DAG run. Steps of the run whose objects
  are equal once `image` resolves share it. Dagu deletes it when the run ends,
  also when the run fails. A retry of the run starts with a new one.

Steps that share a sandbox can run at the same time. They see each other's
processes and files.

A named sandbox has the image and the settings of the step that last started it.
A step that asks for others waits until the sandbox is idle. Then:

- For another `image`, Dagu deletes the sandbox and makes a new one from that
  image. The step's log says so.
- For another `network`, `cpus`, `memory`, or `disk`, or another
  `sandbox.deny_network` of the configuration, Dagu restarts the sandbox and keeps
  its files.

While a step waits for this, steps that come after it and use the current settings
wait too, so that it gets its turn. `exclude` is not such a setting. It belongs
to the step.

The image is the one that `image` named when the sandbox was made. A tag that
points to another image later changes nothing until the sandbox is deleted.

### Life of a Sandbox

Dagu starts a sandbox when a step needs it, and stops it after it was idle for
five minutes. A stop, and a restart of the host, end every process in the sandbox.

A stop keeps the files. The next step finds what earlier steps installed, with the
same owners and modes, and does not find what they deleted.

If a sandbox ends without a stop, because Dagu was killed or the host lost power,
it can come back without some or all of the changes that steps made to its files
since it last stopped. Files of the working directory are not affected. If Dagu
could not save the files when the sandbox was last idle or stopped, it comes back
with those of an earlier save, or with those of its image when it has none, and
the log of the step that starts it next says so.

When a step ends, Dagu ends the processes that it started, as on the host. If the
process of a run ends without ending its steps, the commands of those steps end
too. No process of a sandbox outlives the Dagu process that keeps it.

A new version of Dagu stops a sandbox that an older one runs when it is idle, and
starts it again.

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
- the folders of the files of the step's identities (Spec 116)
- the file of the step's script, in a folder of its own

These are the folders that Dagu made for the run and the step. A variable of the
same name that a step or a `dotenv` file sets does not change what is shared.

No other file of the host is visible. A symbolic link in a shared folder leads to
a path in the sandbox, not on the host. A path that a step shares cannot pass
through a symbolic link on the host, since a program in a sandbox can make one in
a shared folder. Nor can it be the root folder, or `/proc`, `/sys`, `/dev`, or
`/.dagu`, or lie in one of them. Such a path fails the step. For the same reason,
a file or folder that Dagu opens or creates on the host for a sandboxed step, such
as its working directory, its `stdin` file, or the file of its `stdout` or
`stderr`, cannot pass through a symbolic link.

A Unix socket or a named pipe in a shared folder never connects a command with a
process of the host, whether the host or the command made it, and whether it was
there when the folder was shared or came later. Nor does an abstract Unix socket
of the host. On Linux, a socket or a named pipe that a command makes in a shared
folder works between the programs of the sandbox, but unlike the other changes of
the command, it does not appear on the host.

Steps with different working directories can use one sandbox at the same time. A
step that starts does not disturb the open files of another. Each working directory
that a step used stays visible until the sandbox stops.

`dagu validate` warns when the working directory of a sandboxed step is the home
folder of the user, is the root folder, or holds the data directory of Dagu. It
warns once for each such folder.

#### Excluded Folders

An entry of `exclude` is a path relative to the working directory, without `..`.
An entry without a slash names a folder at the top of the working directory only.

At such a path, the command sees a folder of the sandbox instead of the host's. It
is empty at first, and it is kept as the sandbox's other files are, for each
working directory on its own. The host's folder is neither visible nor changed.

If the path does not exist on the host, Dagu creates an empty folder there. If it
is a file or a symbolic link, the step fails.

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

The command runs as root of the sandbox. This gives it no right on the host. The
image's user, entrypoint, command, and working directory are not used.

A `run` step uses the shell that Spec 014 and Spec 015 choose, and looks for it in
the sandbox. A shell that the image lacks fails the step, and the error names it.
Without a chosen shell, it is `/bin/sh`.

### Network

Without `network`, a command can open TCP connections to every public address.
Private addresses are refused.

With `network`, it can open connections only to what the list names. An entry is a
host name, a wildcard, or an IP address, with an optional port. The port is 443 when
none is written. A wildcard, such as `*.github.io`, matches every name below
`github.io`, and not `github.io` itself. An IPv6 address with a port is in brackets,
such as `[2001:db8::1]:443`. A name can be in Unicode or in its IDNA form.

An entry that names a host or an address exactly can lead to a private address. A
wildcard entry leads to public addresses only. An empty list refuses every
connection.

These are refused in every case, also when an entry or a name leads to them:

- loopback, link-local, multicast, and unspecified addresses
- each address of the host
- the metadata addresses of cloud providers

A destination that `sandbox.deny_network` of the configuration names is refused
too, whatever the DAG says.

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
  gets it.

### Agents

A `harness.run` step runs the CLI of its provider in the sandbox. Dagu looks for
the CLI in the sandbox. If it is not there and the vendor publishes a Linux build
that Dagu knows, Dagu downloads that build and makes it available in the sandbox.
Otherwise the step fails and names the CLI. The CLI of the host is never used.

The CLI finds its API key in the variables of the step. Dagu copies no sign-in and
no configuration of the host's CLI into the sandbox. A person can sign a CLI in
with [`dagu sandbox shell`](#commands), and the sign-in is kept as other files are.

Dagu sets `IS_SANDBOX=1`, by which a CLI can learn that it may work as root.

`fallback` entries run in the same sandbox. These steps cannot have a sandbox:

- a step whose provider or a `fallback` entry is a remote ACP agent, which runs
  on another host
- a step with `chat`, `ask_user`, `conversation`, or `mcp_servers`
- a step that uses a model connection: its own, or under
  `ai.require_connections` the one of the DAG

### Images

Dagu pulls an image without a container runtime. It takes the image for Linux on
the host's CPU architecture. `registry_auths` of the DAG applies. Dagu reaches a
registry over HTTPS, or over HTTP when the registry is on the loopback interface,
such as `localhost:5000`.

The files of the image have in the sandbox the owners and modes that the image
gives them. Their extended attributes are not kept.

Dagu pulls an image when a sandbox is made and the host does not have the image
that the reference named last. It checks the content against its digest. It runs no
program of the image on the host.

The step's log names the reference and the digest when a sandbox is made, and says
that a pull is running.

### Hosts

A host that cannot start a sandbox fails the step before its command runs. The
error names what is missing and how to add it. Dagu never runs a sandboxed step on
the host or in a container instead.

| Host | Needs |
| --- | --- |
| Linux on x86-64 or ARM64 | Unprivileged user namespaces |
| macOS on Apple silicon | Nothing |
| Other | Cannot run a sandbox |

Hardware virtualization is not needed on Linux.

Dagu uses only the sandbox programs of its own release. If they are missing or are
not the ones of the release, the step fails and says so.

A DAG run that a worker would run fails before its first step when a step of it is
sandboxed.

### Configuration

| Key | Default | Meaning |
| --- | --- | --- |
| `sandbox.max_running` | `4` | Sandboxes that run at once |
| `sandbox.max_memory` | `8GiB` | Largest `memory` of a sandbox |
| `sandbox.max_disk` | `60GiB` | Space for all images and sandboxes together |
| `sandbox.keep_unused` | `336h` | How long an unused sandbox or image is kept |
| `sandbox.deny_network` | None | Destinations that no sandbox reaches, as entries of `network`. An entry without a port means every port |

When `max_running` sandboxes run and a step needs another, Dagu stops the one that
is idle the longest. If none is idle, the step waits. Its log says why, and its
timeout counts.

A step whose `memory` is over `max_memory` fails before its command runs, and names
both values.

### Disk Space

- Dagu deletes a named sandbox that no step used for `keep_unused`, and an image
  that no sandbox used for that long.
- Before Dagu makes a sandbox or adds an image, it brings the space in use below
  `max_disk`. It deletes images that no sandbox uses, and then idle named
  sandboxes, each in the order of their last use. If that is not enough, the step
  fails and names the limit.
- Dagu never deletes a sandbox that is in use, and never changes files of a working
  directory to free space.

A DAG run leaves nothing on the host that this section does not count, except its
working directory, logs, and artifacts.

### Limits

- A process that takes the sandbox over `memory` is killed, or another process
  of the sandbox is. A step whose command is killed for this fails, and its log
  names the limit. A sandbox that stays over `memory`, as with files in memory,
  ends.
- A write that would take the sandbox over `disk` fails as on a full disk. The log
  of the step names the limit. The working directory does not count.

### Commands

| Command | Result |
| --- | --- |
| `dagu sandbox check` | Says whether this host can run a sandbox. If not, it lists what is missing, prints the commands that add it, and exits with 1 |
| `dagu sandbox ls` | Lists the named sandboxes: name, state, image, size, and last use. `--json` prints them as JSON |
| `dagu sandbox shell NAME [-- COMMAND]` | Runs a shell, or the command, in an existing sandbox with a terminal, and exits with its exit code |
| `dagu sandbox rm NAME` | Deletes a sandbox and its files. It fails when the sandbox is in use |

The commands act on the host that they run on, and need the rights of the user that
runs Dagu there. `ls`, `shell`, and `rm` take `--namespace`, like other commands.

`shell` starts in `/root`. It sees no working directory unless a step that runs or
ran since the start of the sandbox shares one.

## Errors

`dagu validate` refuses, and names the step and the field:

- a key that the object does not have, or a value of another type
- an object without `image`
- a string that no object in the document describes
- two objects of one name that differ
- `false` on a DAG
- a string, or a `name` without a reference, that breaks the rule of a name
- `sandbox` on a step whose action cannot run in one, or that runs on another
  host: with `nodes`, or a `run` step of a DAG with `ssh` or `node: required`
- `sandbox` together with `container` on one step, or on one DAG
- a step with `sandbox` in a DAG with `container`, and a step with `container` in a
  DAG with `sandbox`, unless the step sets `sandbox: false`
- an entry of `exclude` that is absolute or has `..`
- an entry of `network` that is not a literal host name, wildcard, or address, or
  has a port out of range
- `sandbox` on `agent.run`, and on a step that [Agents](#agents) excludes

These fail the step before its command runs. The error gives the reason:

- a `name` that breaks the rule of a name once its references resolve
- the host cannot run a sandbox
- the image cannot be pulled, or has no build for this CPU architecture
- a limit of [Configuration](#configuration) does not allow the sandbox
- an excluded path is a file or a symbolic link
- a shared path, such as the working directory, or the `stdin`, `stdout`, or
  `stderr` file passes through a symbolic link, or is a path that
  [Files](#files) does not allow
- the kept files of the sandbox cannot be read or restored, as when they do not
  fit a smaller `disk`. Dagu keeps them for a later start
- the shell or the CLI is not in the sandbox

If a sandbox ends while steps run in it, those steps fail, and their error says so.
`retry_policy` applies. The next step that needs the sandbox starts it again.

If the kept files of a sandbox are not as Dagu saved them, Dagu makes the sandbox
again from its image. The step's log says so.

A stop or a timeout of a step sends its signal to the processes of that step, and
kills them after the grace period that applies on the host. The sandbox and its
other steps continue.

## Examples

Every command of a DAG in one sandbox, with one step on the host:

```yaml
working_dir: ~/src/shop
sandbox: { name: dev, image: node:22 }
steps:
  - id: test
    run: npm test
  - id: push
    sandbox: false
    run: git push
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

Cases for conformance tests:

| Case | Expected |
| --- | --- |
| A step writes a file in the working directory | The host has it when the step ends, owned by the Dagu user |
| A step reads a host file outside the shared paths | Not found |
| A host process listens on a Unix socket in the working directory | The step cannot connect to it |
| A step prints its variables | None of the Dagu process |
| Two DAGs use one name; the first writes `/opt/tool` | The second reads it, also after the sandbox stopped |
| Two runs use a sandbox without a name | Neither sees what the other installed |
| The host has `node_modules/a`; the step writes `node_modules/b` | The host has only `a`, and the next step sees only `b` |
| A step connects to `169.254.169.254`, a private address, and the host | Each is refused, and the log names it |
| `network: []` | Every connection is refused |
| A step sets an output and writes an artifact | A later step on the host reads both |
| A command exits with 3 | The step fails with exit code 3 |
| `dagu sandbox rm` of a sandbox in use | Fails, and the step goes on |
| A host without user namespaces | The step fails, and its command left no trace |
