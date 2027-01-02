# Spec 117: Sandboxed Steps

A sandbox is an isolated Linux environment on the host of a workflow step, with its own files, processes
and network. A step with the field `sandbox` runs its command there, so that the command can change
nothing on the host except the folders that Dagu shares with it, such as the working directory.

## Scope

This spec defines:

- the field `sandbox` of a DAG and of a step, and which steps can use it
- what a sandbox protects against, and what it does not
- which steps share a sandbox, and what it keeps between steps and runs
- which files, variables and network a command in a sandbox gets
- how a coding agent runs in a sandbox, how it is signed in, and how a person reviews its changes
- what the host needs, and which limits an operator can set
- the commands `dagu sandbox`, and the pages and the REST API for sandboxes

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Value references, such as `${params.IMAGE}` | [Spec 003](003-value-resolution.md) |
| The outputs of a step | [Spec 012](012-step-outputs.md) |
| The shell of a `run` step | [Spec 013](013-step-run.md#shell-selection) |
| Built-in variables | [Spec 017](017-built-in-run-context.md) |
| Containers | [Spec 037](037-docker-run.md) |
| The steps `harness.run` and `agent.run`, which run a coding agent | [Spec 067](067-harness.md), [Spec 091](091-agent-node.md) |
| Runs on other nodes, and the key `nodes` | [Spec 089](089-node-targeting.md) |
| Model connections and MCP servers | [Spec 093](093-model-connections.md), [Spec 095](095-mcp-servers.md) |
| Namespaces | [Spec 102](102-namespaces.md) |
| The identity of a step | [Spec 116](116-workload-identity.md) |
| Sandboxes in the MCP tools of Dagu | [Spec 021](021-mcp-read-tool.md#sandboxes), [Spec 036](036-mcp-execute-tool.md#sandboxes) |

## Goal

A coding agent works best when it can run any command without asking. On the host, it then has every right
of the user that runs Dagu, and can read keys or delete files outside the project. In a sandbox, it can
run any command too, but reaches only the files of its step.

An author gets this by adding one field to a step that already works:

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
    depends: fix
    sandbox: dev
    run: npm ci && npm test
```

Both steps run in the sandbox `dev`, on the files of `~/src/shop`. What `fix` installs in the sandbox is
there for `test`, and for later runs.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Host**: the computer on which a step runs: the one of the Dagu server, or the one of a worker.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.
- **Dagu user**: the operating system user of the Dagu process that runs the step.
- **Image**: an OCI container image, such as `node:22`. A new sandbox starts with its files.
- **Named sandbox**: a sandbox with a name, which the steps of many runs can share.
- **Sandbox of the run**: a sandbox without a name. It lasts for one run.
- **Shared folder**: a folder of the host that a command in a sandbox sees at the same path.
- **In use** and **idle**: a sandbox is in use while a step runs in it or a person has a shell open in it.
  Otherwise it is idle, whether it runs, [is stopping](#when-a-sandbox-stops) or is stopped.
- **Agent CLI**: a coding agent that runs as a command-line program, such as `claude`.
- **Namespace**: a separate set of DAGs and runs on one server. Each namespace has its own sandboxes.
- **Namespace sign-in**: a sign-in of `claude` or `codex` that a person makes once for the steps of a
  namespace on one host.

## What a sandbox protects against

### What is isolated

A command in a sandbox reaches the host only through what Dagu gives it:

| Part of the host | In the sandbox |
| --- | --- |
| Kernel | A command never uses the kernel of the host directly. On Linux, a sandbox is a gVisor sandbox. On macOS, it is a virtual machine. |
| Files | A command sees only the [shared folders](#files) of its step, and no other file of the host. |
| Processes | A command cannot connect to a process of the host through a [socket or a pipe](#sockets-and-pipes). |
| Rights | A command runs as root of the sandbox. This gives it no right on the host. |
| Variables | A command gets the variables of its step, and [no other variable](#environment-and-user) of the Dagu process. |
| Credentials | The sign-ins that agent CLIs have on the host, the keys of model connections and the credentials of MCP servers [stay on the host](#agents). The one exception is a [namespace sign-in](#who-can-use-the-credential), which an agent that uses it can read. |
| Network | A command reaches public addresses only, or only [what the author lists](#network). Nothing outside can connect to the sandbox. |

Dagu also keeps these promises:

- Dagu never runs a sandboxed step on the host or in a container instead. When the host cannot start a
  sandbox, the step fails.
- Dagu runs no program of an image on the host.
- No process of a sandbox outlives the Dagu process that keeps the sandbox. When the process of a run ends
  without ending its steps, their commands end too.
- Runs of different namespaces never share a sandbox.

### What is not protected

**Files in the shared folders.** A command can change everything in the working directory, and Dagu does
not check what it writes. A later step on the host that runs a program from there, or reads its
configuration there, does what those files say, with the rights of Dagu. This includes:

- scripts, a `Makefile`, and the scripts of `package.json`
- the hooks and the configuration of the Git repository, which `git commit` and `git push` run
- the same hooks and configuration in the actions `git.worktree.add` and `git.worktree.remove`

Run such a step in a sandbox too. In this example, an agent commits a fix, and another sandbox pushes it.
Only `push` gets the token, and nothing else uses its sandbox:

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

A hook that the agent changed can still read `SHOP_TOKEN`, so the token should give access to this
repository alone.

**Data that the step can read.** Without the key `network`, an agent can send what it can read to any
public address: the working directory, the variables and secrets of its step, and the
[namespace sign-in](#who-can-use-the-credential) that it uses.

**Other steps in the same sandbox.** Steps that share a sandbox are not protected from each other. All of
them run as root there, and see each other's processes and files. A program of one step can:

- change the tools that another step uses, also an agent CLI, for steps of every DAG that uses the name
- reach the shared folders of another command, and the [namespace sign-in](#who-can-use-the-credential) that
  it uses, through the processes of that command, while it runs. It can still do so later through a process
  that the command left running.
- read the secret by which an agent of another step reaches its
  [model connection and MCP servers](#model-connections-and-mcp-servers), while that agent runs

A step that must not depend on other steps needs a sandbox of its own.

**Symbolic links and workers.** Dagu does not recognize [every link](#symbolic-links) that a program in a
sandbox made to reach another folder. It also does not check
[for which host a worker answers](#hosts-of-workers).

**Broad working directories.** `dagu validate` warns when the working directory of a sandboxed step is the
home folder of the user, is the root folder, or holds the data directory of Dagu.

## Running a step in a sandbox

### The field `sandbox`

`sandbox` on a DAG or on a step takes one of these values:

| Value | Meaning |
| --- | --- |
| An object | Describes a sandbox |
| `true` | The same as an object without keys |
| A string | The name of a sandbox that an object in the same document describes |
| `false` | Only on a step: runs the step on the host |

The object has these keys, all optional:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | None | The name under which steps [share the sandbox](#which-sandbox-a-step-uses) |
| `image` | string | [`node:26`](#the-image) | The image that a new sandbox is made from |
| `setup` | string | None | A script that installs tools in the sandbox [once](#setup) |
| `exclude` | list of strings | `[node_modules, .venv]` on macOS, `[]` on Linux | Folders of the working directory that are [not shared](#excluded-folders) |
| `network` | list of strings | Every public address | The only destinations that a command [can reach](#network) |
| `cpus` | integer | `2` | CPUs that the sandbox can use, at least `1` |
| `memory` | size | `4GiB` | Memory that the sandbox can use, at least `64MiB` |
| `disk` | size | `20GiB` | Space for what the sandbox writes to its own files |

The defaults of `image`, `cpus`, `memory` and `disk` are for a new sandbox on a host that [sets no
others](#configuration). An existing sandbox [keeps what it has](#other-settings).

These rules apply. Breaking one is a validation error that names the step and the field:

- A name has 1 to 63 characters: lowercase letters, digits and `-`. It starts with a letter or a digit.
- A size is a whole number with `MiB` or `GiB`.
- Only `image` and `name` can hold
  [value references](003-value-resolution.md#containers-sandboxes-and-ssh). The other keys, and a name
  given as a string, stay as written. A `$` in `setup` is for its shell.
- One document can describe a name more than once only with the same settings. One description can leave
  out a `cpus`, `memory` or `disk` that another one sets. Every step with the name then gets the value that
  is set.
- `setup` is not empty.

An `image` or a `name` that is wrong only after its references resolve fails the step.

The base config, which many DAGs share, cannot have `sandbox`, and neither can its steps and handlers. A
template of `actions` or `step_types` can set it, also one of the base config.

### Which steps run in a sandbox

`sandbox` on a step applies to that step. `sandbox` on a DAG is the default for its steps, for its
handlers, and for the steps in the body of `foreach`. A step that has its own `sandbox` takes nothing from
the one of the DAG.

A `run` step here is a step with `run`, or with one of the other forms of a command: `action: exec`,
`command`, `script` and `exec`.

| Step | When the DAG has a sandbox | When the step has a sandbox |
| --- | --- | --- |
| A `run` step | Runs in it | Runs in it |
| `harness.run` or `agent.run` with an agent CLI | Runs in it | Runs in it |
| Any other action, such as `http.request` | Runs as without a sandbox | Validation error |
| A step with `nodes` | Runs on its nodes | Validation error |
| A `run` step in a DAG with `ssh` or `node: required` | Runs on the other host | Validation error |
| An agent step whose agents are all remote | Runs as without a sandbox | Validation error |
| Any other agent step with an agent that [cannot run in a sandbox](#agents-that-cannot-run-in-a-sandbox) | Validation error | Validation error |
| A step with `container` | Validation error | Validation error |

With `sandbox: false`, the last two kinds of step are valid in a DAG with a sandbox, and run without it.
They are errors otherwise, so that no step runs on the host unnoticed. For the same reason, a DAG cannot
have both `sandbox` and `container`, and a step in a DAG with `container` cannot have a sandbox.

In this DAG, every command runs in the sandbox `dev`, except `report`:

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

**Always on the host.** Preconditions, the conditions of `repeat_policy`, command substitution, and `eval`
in `params` never run in a sandbox. A child run does not take the sandbox of its parent.

**Runs bound to an SSH node.** The `run` steps of
[such a run](089-node-targeting.md#runs-bound-to-an-ssh-node) run on the node, outside the sandbox of the
DAG. When a `run` step has a sandbox of its own, the run fails before its first step.

### What stays the same

Retries, timeouts, `continue_on`, outputs, logs and the masking of secrets work as on the host. The exit
code of the step is the exit code of its command.

A stop or a timeout sends its signal to the processes of the step, and kills them after the same grace
period as on the host. The sandbox and its other steps go on.

A sandbox can fail a step in ways that a step on the host does not have, for example when its image cannot
be downloaded. Where this spec says that something fails the step, the step fails before its command runs,
and the error gives the reason. The text says so when it is different.

`dagu dry` does not look on the host for the shell, the commands or the agent CLI of a sandboxed step.

## Which sandbox a step uses

The key `name` decides who shares a sandbox and how long it lasts:

| | Sandbox of the run | Named sandbox |
| --- | --- | --- |
| Shared by | Steps of one run whose settings are the same | Every step that uses the name, in every DAG and run of the namespace on this host |
| Lasts until | The end of the run, also when the run fails | A person deletes it. Dagu deletes it by itself only on a host that [sets `keep_unused`](#disk-space). |
| After a retry of the run | A new sandbox | The same sandbox |

Steps can run in one sandbox at the same time.

For a sandbox of the run, an `image`, `cpus`, `memory` or `disk` that is left out differs from its default
written out. So a step with `sandbox: true` and one with `sandbox: { cpus: 2 }` never share one.

A namespace that is deleted and created again under the same name is another namespace, and has none of
the earlier sandboxes.

### The image

Without `image`, a new sandbox is made from `node:26`, which has Node.js, Python, Git and a C compiler. The
host can [set another default](#configuration), and a later release of Dagu can have another one.

A named sandbox keeps the image that it was made from until it is deleted:

- A step without `image` uses the sandbox with the image that it has.
- A step with another `image` fails. The error names both images, and the command that deletes the
  sandbox. The next step then makes it from its own image.

Dagu never deletes a sandbox because a step asks for another image.

### Other settings

A named sandbox has the settings with which it last started. A step without `cpus`, `memory` or `disk`
takes the value that the sandbox has.

When a step has another `network`, or sets another `cpus`, `memory` or `disk`, Dagu restarts the sandbox
with these settings, and keeps its files. The same happens when `sandbox.deny_network` in the
[configuration](#configuration) changed. When the new start fails, the sandbox keeps the settings and the
files that it had.

In this example, `build.yaml` gives the sandbox `dev` more disk. `test.yaml` uses the sandbox as it is,
without a restart:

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

A restart waits until the sandbox is idle. Steps that come later wait too, so that the first one gets its
turn. The logs of the steps say so.

`exclude` and `setup` never cause a restart. `exclude` applies only to the step that has it.

## What is kept between steps and runs

| What | How long |
| --- | --- |
| Files that a command writes in the shared folders | They are files of the host. The sandbox does not affect them. |
| All other files of the sandbox, such as installed tools | As long as the sandbox, with the same owners and modes. What a step deletes stays deleted. |
| Processes | Dagu ends the processes of a step with the step, as on the host. A process that detached itself, such as a daemon, can go on until the sandbox stops. |

### When a sandbox stops

Dagu starts a sandbox when a step needs it. It stops the sandbox after it was idle for one minute. A stop
and a restart of the host end every process in the sandbox. A stop keeps the files.

A stop first saves the files, which can take minutes. From the moment when Dagu agrees to stop or delete a
sandbox until this is done, the sandbox is **stopping**:

- **A step or a shell that needs the sandbox** waits until this is done, and its log says why. It then
  starts the sandbox again, or makes a new one after a deletion. When a person stops the step, its wait ends
  at once.
- **The stop or the deletion goes on**, also when the person who asked for it leaves the page or ends the
  command.
- **A deletion during a stop** does not wait until the files are saved. The stop then fails, because the
  sandbox does not exist any more.

After an upgrade of Dagu, a running sandbox keeps the programs of the old version until it stops. A step or
a shell of the new version waits until the sandbox is idle. Dagu then restarts it.

When a sandbox ends while steps run in it, these steps fail, and their error says so. `retry_policy`
applies. The next step that needs the sandbox starts it again.

### After a crash

Dagu saves the files of a sandbox when it stops, and when it ends at its `memory` limit. It also saves
those of a named sandbox after it was idle for half a minute.

A sandbox can end without a save, for example when Dagu is killed, when the host loses power, or when
Dagu cannot save the files. Its next start then has these files:

- **On Linux**: the files of the last save, or the files of the image when there was none.
- **On macOS**: the files on its disk, as after a power loss. They can have some of the changes since the
  last save, and lack others.

When files may lack changes, the log of the next step says so. While the sandbox is stopped,
`dagu sandbox ls`, the UI, the REST API and the MCP tools show the reason too, until a later save succeeds.

When Dagu cannot use the kept files, the result depends on the problem:

| Problem | Result |
| --- | --- |
| They do not fit, because a step set a smaller `disk`. On macOS, every smaller `disk` has this result. | The step fails. Dagu keeps the files. |
| They are damaged, and Dagu notices it before the start. | Dagu makes the sandbox again from its image. The log says so. |
| They are damaged, and only the start fails. | The step fails. Dagu keeps the files. |

## Setup

`setup` is a script that installs tools in the sandbox. With it, the YAML describes everything that the
sandbox needs, also on another host and after the sandbox was deleted:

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

The packages of the project come from a step, not from `setup`, because they must be installed again when
the lockfile changes.

**When it runs.** The script runs before the command of a step, unless this sandbox ran the same text
before. So a named sandbox runs it once, and a sandbox of the run once in each run.

DAGs that share a name can have different scripts. Each one runs once, and their results add up. A script
that changed runs on top of what is there.

**What it sees.** The script runs as root in `/bin/sh -e`, which stops at the first command that fails. It
starts in `/root`, and reaches the [network](#network) of the sandbox.

It gets the variables of the image, `IS_SANDBOX=1` and the
[Git name and email address](#name-and-email-address) of the host. It sees no folder of the host, no
secret, and no variable of the DAG or of the step.

**Several steps.** One script runs in a sandbox at a time. A step whose script has not run waits, and its
log says so. A step whose script has run does not wait.

**Output.** The output of the script goes to the stderr of the step that runs it, with the time that it
took. This time, and the wait for another script, count toward the timeout of the step.

**Failure.** The step fails when the script fails, or when the step is stopped or times out during the
script. The error ends with the last lines of the script's output. A stop or a timeout kills the script at
once, without a grace period.

The next step with this script runs it again, also in a retry. The script can also run a second time when
Dagu could not record that it ran, or when the sandbox [lost files in a crash](#after-a-crash).

## Files

A command starts in the working directory of its step, at the same path as on the host. It works on the
host's own files: a change by the command is on the host at once, and the other way round. Files that the
command creates in a shared folder belong to the Dagu user.

A command sees these files of the host, each at its host path, and no others:

| Shared | Access |
| --- | --- |
| The working directory of the step, except the [excluded folders](#excluded-folders) | Read and write |
| The folder of the output file, `DAGU_OUTPUT_FILE`, which holds nothing else | Read and write |
| The folders `DAG_RUN_ARTIFACTS_DIR` and `DAG_RUN_WORK_DIR` of the run | Read and write |
| The repository, when the working directory is a [linked Git worktree](#worktrees) | Read and write |
| The files of the step's [identities](116-workload-identity.md) | Read-only, unless another shared folder holds them |
| The folder where a tool keeps the login of an identity | Read and write |
| The folder of the step's script, which holds nothing else | Read and write |
| The folder of a [namespace sign-in](#sign-in-for-a-namespace), only for the agent CLI that uses it | Read and write |
| For an agent: its [CLI](#where-the-cli-comes-from), its skills, and the files that Dagu made for this attempt or names in the prompt. Some of them have another path in the sandbox. | Mostly read-only |

Dagu shares the folders that it made for the run and the step. A step or a `dotenv` file that sets a
variable such as `DAG_RUN_WORK_DIR` to another path does not change what is shared.

**The folder of the DAG is not shared.** A sandboxed step that reads
[`DAG_DIR`](017-built-in-run-context.md#the-folder-of-the-dag) fails the run before its first step, and no sandbox
starts, unless one of these holds:

- A step has [`dependencies`](035-file-dependencies.md). `DAG_DIR` then leads to their copies in `DAG_RUN_WORK_DIR`.
- The working directory of the step is the folder of the DAG or a folder above it, such as with `working_dir: .` in the
  root of the DAG. In a step, a relative `working_dir` starts from the directory that the step would have without it
  ([Spec 013](013-step-run.md#working-directory)). A working directory that an earlier step gives is not known before the
  run, so it does not stop the run.

**Each command sees only the folders of its own step.** Steps with different working directories can use
one sandbox at the same time. A folder is shared while the command of the step and its processes run.

**Open files stay open.** When a step ends, a process that is still in one of its folders, or has a file
open there, keeps that folder or file. This does not hold on macOS, where such files fail once no command
uses their folder.

**Paths that cannot be shared.** The root folder, `/proc`, `/sys`, `/dev`, `/.dagu` and everything in the
last four cannot be shared, also not through a symbolic link. A step with such a working directory fails.
On macOS, a shared file must also be on the same volume as the data directory of Dagu.

### Symbolic links

A symbolic link in a shared folder leads to a path in the sandbox, not on the host.

The path of a working directory can itself pass through symbolic links of the host, such as `/tmp` on
macOS. The command sees the folder at the path as written.

A program in a sandbox can create a link in a shared folder, to make Dagu open another folder of the host.
So for a sandboxed step, Dagu does not follow a link that lies in a folder that it shared with a sandbox
before, in any run:

| Path that passes through such a link | Result |
| --- | --- |
| The working directory, or another path that the step shares | The step fails. The error names the link. |
| A file that Dagu opens or creates for the step on the host: such as its `stdin`, `stdout` or `stderr` file, or the file of an output with `from: file` | The step fails. |
| A `dotenv` file of a DAG with a sandboxed step | Dagu does not load the file, and logs a warning. |
| The file of a secret with the provider `file`, in such a DAG | The run fails, as when the file is missing. |

Dagu cannot recognize every such link. It can take a folder that it shared for one that it never shared:

- after a person moved the folder on the host
- after its volume was mounted again, when the path to the folder changed or another volume was mounted in
  its place meanwhile
- when something on the host copied the link to a folder that Dagu never shared
- when another data directory of Dagu shared the folder, because each has its own list of shared folders

### Sockets and pipes

A Unix socket or a named pipe in a shared folder never connects a command with a process of the host. It
does not matter which side made it, or when. An abstract Unix socket of the host is out of reach too.

On Linux, a socket or a pipe that a command creates in a shared folder works between the programs of the
sandbox, but does not appear on the host.

### Excluded folders

Some folders must differ between the host and the sandbox. For example, packages that npm installed on
macOS do not work on Linux. `exclude` lists folders of the working directory that the sandbox does not
share. The command sees a folder of the sandbox at the same path instead. The folder of the host is not
visible, and nothing but a [removal](#removing-an-excluded-folder) changes it.

Without `exclude`, the host that runs the step decides:

- **On macOS**, `node_modules` and `.venv` are excluded.
- **On Linux**, nothing is excluded, because programs of the host also run in the sandbox.

An `exclude` in the YAML applies on both, also `[]`.

An entry is a name or a path:

| Entry | What it excludes |
| --- | --- |
| A name, such as `.venv` | Every folder of this name in the working directory, at any depth. At the top, also when the host has no such folder. |
| The name `node_modules` | The same, and also the place beside each `package.json` that declares dependencies or workspaces, and beside each `pnpm-workspace.yaml`, even when the host has no folder there |
| A path with a slash, such as `./build` or `web/node_modules` | Only this folder, also when the host has no such folder |

So on a Mac, this workspace is installed for Linux in the sandbox, and the packages on the host stay as
they are:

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

An excluded folder is empty at first, and the sandbox keeps it like its other files. There is one for each
path on the host: a step in `web` and a step in its parent folder see the same `web/node_modules`.

Some cases can surprise:

- **An empty folder on the host.** Where the table excludes a place that the host does not have, Dagu
  creates an empty folder there. It leaves out a place where it has no right to write.
- **A file or a symbolic link.** When the place at the top, beside a `package.json`, or of a path is a
  file or a symbolic link, the step fails. Elsewhere, a file or a link with an excluded name is shared as
  usual. The step also fails when Dagu cannot reach the folder that a path names.
- **An entry with a wrong form.** An absolute path, `..`, an empty or `.` part, and a slash at the end are
  validation errors. A path can start with `./`.
- **Very many folders.** Dagu searches the working directory for names each time a command starts. Paths
  need no search, so `[./node_modules, ./.venv]` starts each command sooner.

The search does not follow symbolic links. It does not look in `.git`, in an excluded folder, or in a
folder that Dagu cannot read.

#### Removing an excluded folder

A command can empty an excluded folder on every host. It can never rename one.

**On Linux**, a command cannot remove an excluded folder, or a folder that holds one. This fails with
`EBUSY`.

**On macOS**, `rm -rf node_modules` and `git worktree remove` work as on the host:

| What a program removes | Result |
| --- | --- |
| An excluded folder that is empty | Succeeds. An empty folder of the sandbox stays at this place. |
| An excluded folder that is not empty | Fails with `ENOTEMPTY`. `rm -rf` empties the folder first. |
| A folder that holds only excluded folders, all of them empty in the sandbox and on the host | Removes the folder with all that it holds, also on the host. When the command creates an excluded folder there again, it is a folder of the host until the next command. |
| The same, but one of them is not empty on the host, for example because it holds the packages of the host | Fails with `ENOTEMPTY`. The folders of the host stay. |

This holds for programs that run as root, as a command does by default. In such a command, a program
cannot watch the system calls of its own programs with `SECCOMP_FILTER_FLAG_NEW_LISTENER`. This fails with
`EBUSY`.

#### When the folder of the host is gone

A person or a command can remove a folder of the host that holds an excluded folder, for example a
worktree. At the next start of the sandbox, Dagu then deletes what the sandbox kept for it. Until this
start, a folder that is made again at the same path shows the old content.

Dagu keeps the content when the folder can be on a volume that is not mounted now:

- on macOS, a folder below `/Volumes/<name>` when this volume is not there
- on Linux, a folder whose nearest existing parent folder is empty. The parent can be a mount point, but
  also a folder such as `.worktrees` after its last worktree is gone.

When Dagu cannot find out within a minute, for example on a network file system that does not answer, or
cannot delete the content, the commands start anyway. Dagu tries again at the next start of the sandbox.

### Git

#### Name and email address

Each command in a sandbox gets the name and the email address of Git on the host, so that its commits name
the same author. This includes `setup` scripts and shells. They are `user.name` and `user.email` of the
Dagu user, not those of a single repository. Every other Git configuration in the sandbox ranks above
them.

Git in the sandbox finds them through its system configuration, `/etc/gitconfig`. So these do not get
them:

- a Git that reads another system configuration, for example one built from source
- a command that sets `GIT_CONFIG_NOSYSTEM` or `GIT_CONFIG_SYSTEM`
- a sandbox in which `/etc/gitconfig` is a symbolic link

When Dagu cannot read the values on the host or pass them on, the command still runs, and the log of the
step says why.

#### Worktrees

When the working directory is a linked worktree, made with `git worktree add`, Git also needs the
repository that it belongs to. Dagu then shares that repository too, and names it in the log of the step.

Dagu shares it only when the repository itself lists the worktree, and when no sandbox can have forged
that entry. So a program in a sandbox cannot change the file `.git` to get another folder of the host.
When Dagu does not share the repository, the step runs without it, and its log says why.

- A command does not see the other worktrees of the repository. Git takes them for deleted ones, so
  `git worktree prune` in the sandbox removes the records of them. `git worktree lock` prevents this.
- A submodule, and a working directory below the top of a repository, do not get the repository that holds
  them. Git fails there as it does without a repository.

In this example, two agents work on one repository at once, each in a worktree of its own branch. A step
in the sandbox makes the worktrees, because the agents can change the hooks that Git runs:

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

## Environment and user

### Variables

A command gets these variables. Each group replaces variables of the same name from the groups before it:

1. the variables of the image, with `HOME=/root` when the image sets no `HOME`
2. the variables that the DAG gives to the step: `env`, `dotenv`, `secrets` and `params`
3. the [built-in variables](017-built-in-run-context.md)
4. `IS_SANDBOX=1`, which tells a program that it runs in a sandbox

It gets no other variable of the Dagu process. An `env` entry whose value comes from a variable of the
host is a variable of the DAG, so the command gets it.

The programs of `tools` are not in the sandbox, because they are installed for the host.

### User and shell

The command runs as root of the sandbox, so it can install packages. It has the rights that a container
runtime gives to root by default, and can also change the network settings of the sandbox. It can mount a
file system only in a user namespace of its own.

Dagu does not use the user, the entrypoint, the command or the working directory of the image.

A `run` step uses the shell that [Spec 013](013-step-run.md#shell-selection) chooses, and finds it in the
sandbox. When the image lacks that shell, the step fails, and the error names it. Without a chosen shell, it is `/bin/sh`.

A command without `stdin` reads an empty input, as on the host.

## Network

The key `network` decides which addresses a command can open TCP connections to:

| `network` | Destinations |
| --- | --- |
| Not set | Every public address, on every port. Private addresses are refused. |
| A list | Only what the list names |
| `[]` | None |

This sandbox can only install Python packages:

```yaml
working_dir: .
steps:
  - id: build
    sandbox:
      image: python:3.13
      network: [pypi.org, files.pythonhosted.org]
    run: pip install -r requirements.txt && python build.py
```

### Entries of `network`

| Entry | Destinations |
| --- | --- |
| A host name, such as `github.com` | This host, also when it has a private address |
| An IP address, such as `10.0.0.5:5432` | This address, also when it is private |
| A wildcard, such as `*.github.io` | Every name below `github.io`, but not `github.io` itself. Only public addresses. |
| `"*"` | Every public address on every port, as without `network` |
| `host.internal:PORT` | A [service on the host](#services-on-the-host) |

An entry can end with a port, such as `example.com:8443`. Without one, the port is 443. An IPv6 address
with a port is in brackets, such as `[2001:db8::1]:443`. A name can use Unicode. Any other text is a
validation error.

### Services on the host

In a sandbox, `localhost` is the sandbox itself. The name `host.internal` leads to the loopback interface
of the host, for example to a database that listens on `localhost` there. Only an entry with this name and
a port allows it. Neither `"*"` nor a wildcard does.

A sandbox that needs the Internet and a database on the host has both entries:

```yaml
steps:
  - id: report
    sandbox:
      network: ["*", "host.internal:5432"]
    run: python report.py
```

### Destinations that are always refused

No entry of `network` allows these, also when a name leads to them:

- the loopback, link-local, multicast and unspecified addresses
- every address of the host. `host.internal` is the only way to the host.
- the metadata addresses of cloud providers

A destination in [`sandbox.deny_network`](#configuration) is refused too, whatever the DAG says. Dagu
checks the address that it connects to. So a name that leads to an allowed address now and to a refused
one later is refused then.

### What programs notice

- They need no proxy setting. The lookup of names works, but does not show whether a name exists or is
  allowed.
- UDP, except for the lookup of names, and ICMP do not work.
- The search domains of the host do not apply, so a name must be complete.
- A program gets an error at once when its connection is refused.

The log of the step gets one line for each refused destination, with the host, the port and the reason,
for up to 100 destinations. When several steps use the sandbox, each of their logs gets the line.

## Agents

A step with `harness.run` or `agent.run` runs its agent CLI in the sandbox. `fallback` entries run in the
same sandbox.

### Agents that cannot run in a sandbox

These agents are not agent CLIs, or need a program on the host:

- an agent that speaks the Agent Client Protocol, whether it is local or remote
  ([Spec 067](067-harness.md#adding-an-acp-agent))
- OpenCode with `managed: true` ([Spec 067](067-harness.md#managed-opencode))

A step with such an agent as its `provider` or in `fallback` cannot have a sandbox. This includes a chat or
conversation with an ACP agent, which would need a named sandbox that outlives its turns
([RFC 040](../rfcs/040-agent-conversations.md#chats-in-a-sandbox)); that is not implemented yet. The
[table of steps](#which-steps-run-in-a-sandbox) says what happens in a DAG with a sandbox.

### Where the CLI comes from

Dagu never uses the agent CLI of the host. It looks for the CLI in the sandbox, in the `PATH` of the step.
When it is not there, Dagu can add the vendor's Linux build of these CLIs: `claude`, `codex`, `copilot`,
`goose` and `opencode`.

- Dagu downloads the build once for the host, checks it against a known digest, and shares it with the
  sandbox read-only. It picks the build that fits the image, also for an Alpine image. The log of the step
  tells of the download, which fails like that of an [image](#images) when the server sends nothing for
  one minute.
- An entry of `harnesses` whose `binary` is one of these names gets the build too. An entry whose `binary`
  is a path does not.
- On Linux, adding a build needs Linux 5.12 or later. On an older kernel, the step fails and says so.

For any other CLI, install it in the image or with [`setup`](#setup). Otherwise, the step fails and names
the CLI.

### Sign-in

Dagu copies no sign-in and no configuration of a CLI from the host. A CLI gets access to its model in one
of these ways:

- **An API key** in the variables of the step.
- **A model connection**, whose key [stays on the host](#model-connections-and-mcp-servers). A
  [driven provider](091-agent-node.md#driven-providers) of `agent.run` always uses one in a sandbox.
- **A namespace sign-in.** A person signs `claude` or `codex` in once, and the `harness.run` steps of a
  namespace use it. See [Sign-in for a namespace](#sign-in-for-a-namespace).
- **A sign-in in a named sandbox.** A person runs the CLI there once, for example with
  `dagu sandbox shell dev -- copilot`. This also works before a step used the sandbox. The sign-in lasts as
  long as the sandbox.

When `claude`, `codex`, `copilot` or `gemini` has neither a key nor a sign-in, the error of the step names
the variable for the key and the command for the sign-in. The command is `dagu sandbox sign-in` for
`claude` and `codex`, and `dagu sandbox shell` for the other two. For a run on a worker, the error also
names the worker on whose host the command must run.

### Sign-in for a namespace

A person can sign `claude` and `codex` in once for all steps of a namespace on a host. This command signs
`codex` in for the namespace `shop`:

```sh
dagu sandbox sign-in --namespace shop codex
```

A step of that namespace then runs `codex` without a key:

```yaml
steps:
  - id: review
    sandbox: true
    action: harness.run
    with:
      provider: codex
      prompt: Review the last commit.
```

Every `harness.run` step of the namespace that runs in a sandbox on this host uses the sign-in, with
`claude` or `codex` as its `provider` or in `fallback`, unless [another access](#which-access-a-cli-uses)
comes first. These do not use it:

- an entry of `harnesses`, even when it runs the same program
- `agent.run`, because in a sandbox it runs these CLIs only on a model connection

#### Signing in and out

**Signing in.** Use the command, or the page **Sandboxes** in the [UI](#ui-and-rest-api). The host needs no
browser: the CLI shows a link, which a person can open on any computer. Then the CLI asks for the code that
the page shows, or shows a code to enter on the page. Dagu runs the CLI for this in a new sandbox, which it
deletes afterwards, so the host must be [able to run one](#hosts-that-can-run-a-sandbox). This sandbox is
made from `node:26`, whatever default image the host sets.

A new sign-in replaces the earlier one. When it ends without success, the earlier one stays as it was.

**Where it holds.** For one namespace on one host. A run on a worker uses the sign-in on the host of that
worker, so a person signs the CLI in on each host that needs it.

**Signing out.** Use `dagu sandbox sign-out codex`, or the page **Sandboxes**. Dagu deletes the credential
from this host, but does not revoke it at the vendor. A step that runs the CLI at that moment can fail, and
a sign-in that a person is making at that moment keeps nothing.

**Deleted namespaces.** Dagu never deletes a namespace sign-in by itself. When a person deletes the
namespace, Dagu also deletes its sign-ins on the host of the server. Those on the hosts of workers stay
until a person signs the CLI out there.

The MCP tools of Dagu neither show nor change namespace sign-ins.

#### Who can use the credential

**Every agent that uses the sign-in** can read the credential, change it, and use it for anything that the
account allows. It can also send it to any address that its sandbox can reach. Other programs in the same
sandbox can do all this too, through the processes of the agent. So everyone who can write and run DAGs in
the namespace can use the account.

**A namespace sign-in is meant for one person.** For a team, or for steps that run on several workers, use a
[model connection](093-model-connections.md) instead. Its key stays on the host, and no agent gets it.

**On the host**, Dagu keeps the credential in a folder that only the Dagu user can open. Dagu itself never
reads, logs or sends it. A step that runs without a sandbox runs as this user, so it can read the credential
too.

Steps can use the sign-in at the same time. When the CLI renews the credential for one step, the others get
the new one. The settings and the sessions of the CLI stay in the sandbox.

#### Which access a CLI uses

`claude` and `codex` use the first of these that the step has:

1. the model connection of the step
2. a credential in the variables of the step
3. the namespace sign-in
4. what the sandbox has, such as a sign-in that a person made in a named sandbox

There is one exception: `codex` prefers a sign-in in its named sandbox to the namespace sign-in.

These variables count as a credential of the step, unless they are empty. A variable that only the image
sets does not count.

| CLI | Variables |
| --- | --- |
| `claude` | The key or a token: `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`. Also a variable that chooses another model provider, profile or credential folder, such as `CLAUDE_CODE_USE_BEDROCK`. |
| `codex` | The key or a token: `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`. Also `CODEX_HOME` and `HOME`, because `codex` keeps its sign-in in the folder that they name. |

When a CLI got the namespace sign-in and still says that it has none, the error of the step says to sign it
in again, or to update the CLI of the image. An old version may not find the sign-in. Claude Code finds it
from version 2.1.144 on.

### Permissions with `harness.run`

The sandbox protects the host, so the CLI does not need to ask before it acts. It also does not need a
sandbox of its own for its commands. Dagu starts `aider`, `antigravity`, `claude`, `codex`, `copilot`, `cursor`,
`deepseek`, `droid`, `gemini`, `grok`, `kiro`, `opencode` and `qwen` with the option that makes them work
without both. For another CLI, the sandbox changes no option.

The options of the step come first. When the step sets an option that decides what the CLI can do without
asking, or a settings file that can decide it, Dagu adds nothing.

### Permissions with `agent.run`

A sandbox changes where the agent runs, not what the step allows it ([Spec 091](091-agent-node.md#tools)).
Dagu adds no option that lets the agent work without asking, and a variable that holds the value of a
secret of the run does not reach the CLI, as on the host.

These rules hold for a driven provider:

- Without a built-in tool, the CLI runs in an empty folder. It sees none of the shared folders of the
  step: not the working directory, the folders of the run or a Git repository.
- Dagu does not look for the CLI in the shared folders. So it does not find a CLI that only the project
  has.
- The CLI does not read the system-wide configuration of the sandbox, because it could override what the
  step asks for. It sees an empty folder there, which nobody can write to. Other commands see the real
  folder.
- A program in the sandbox can change the CLI itself. A step that must not depend on this needs
  [a sandbox of its own](#what-is-not-protected).

| Provider | Folder of its system-wide configuration |
| --- | --- |
| `claude` | `/etc/claude-code` |
| `codex` | `/etc/codex` |
| `copilot` | `/etc/github-copilot` |
| `droid` | `/etc/factory` |
| `gemini` | `/etc/gemini-cli` |
| `goose` | `/etc/goose` |
| `kilo` | `/etc/kilo` |
| `opencode` | `/etc/opencode` |

When the sandbox has a file or a symbolic link at this path, the step fails, and the error names the path.

### Model connections and MCP servers

An agent in a sandbox uses [model connections](093-model-connections.md) and
[MCP servers](095-mcp-servers.md) as on the host. In this example, the agent reads the working directory
and runs the tests, but reaches no network:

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

Dagu offers the model and the servers at ports of `127.0.0.1` in the sandbox, while the CLI runs. They
work whatever `network` and `sandbox.deny_network` say. When a program in the sandbox already uses such a
port, the step fails, and the error names the port.

On the host, a system-wide configuration of the CLI
[fails the attempt](093-model-connections.md#options-and-places-that-do-not-work), because it can override
the connection. In a sandbox, the configuration of the host does not matter, since the CLI cannot read it.

Dagu does not look for one in the sandbox either. There, the image and the earlier steps decide what the
CLI finds, except in the folders that Dagu [hides for `agent.run`](#permissions-with-agentrun).

### Conversations and skills

[Chat steps and conversations](114-agent-conversations.md) and [skills](067-harness.md#skills) work in a
sandbox. Neither the sandbox nor the working directory keeps their files:

- The files of a conversation are in the sandbox only while the CLI runs. Meanwhile they hide what else
  the CLI keeps in the same folder, such as the memory of `claude` about a project.
- Skills are in a folder outside the working directory while the CLI runs, and the prompt names them.
- Skills from GitHub are installed on the host, again for each attempt. The installer uses the proxy,
  certificate and npm settings of the Dagu process, not those of the step.

## Reviewing an agent's changes

A person who reviews the work of an agent can read its changes as a diff. The UI shows an artifact as a
diff when its name ends in `.diff` or `.patch` and it holds a unified diff, as `git diff`, `git show`,
`git format-patch` and `diff -u` write it. Dagu makes no diff itself.

In this example, the diff starts at the commit before the agent, so it also has what the agent committed:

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

`git add -N` puts new files in the diff. It also marks them in the index of the working directory, and
stages deleted files.

**This diff is not proof.** The agent can change what Git reads, and the sandbox in which Git runs after
it. So it can make the diff leave out changes or show any text.

The UI shows the diff like this:

- Each file has its path, the number of added and removed lines, and its changes with line numbers. The UI
  also shows whether the file is new, deleted, renamed, copied, binary, an executable, a symbolic link or
  a submodule.
- A path with characters that a person cannot see or could misread is in quotes, with these characters
  escaped as Git does.
- Other text in the file, such as the message of a patch, shows as text. **Raw** shows the whole text as
  it is.

## Images

Dagu downloads images itself, without a container runtime. It takes the build for Linux on the CPU
architecture of the host. An image without such a build fails the step.

- `registry_auths` of the DAG gives the sign-in for a registry. Its password can be a stored secret
  [that no step gets](103-step-secrets.md#credentials-that-no-step-gets). Without `registry_auths`, and for a
  shell, Dagu uses the variable `DOCKER_AUTH_CONFIG` of its own environment.
- Dagu reaches a registry over HTTPS. A registry on the loopback interface, such as `localhost:5000`, can
  use HTTP.
- Dagu checks the content of the image against its digest.
- The files keep the owners and modes that the image gives them, but not their extended attributes.

**Tags that move.** Dagu downloads an image once and then uses its stored copy. When the tag points to
another image later, Dagu does not notice while it has that copy, also for a new sandbox. To get the other
image, delete the stored copy with [`dagu sandbox cache rm`](#the-cache): the next new sandbox downloads what
the tag points to then. A sandbox keeps the image that it was made from, so the copy can go only once no
sandbox needs it. Or name the other image by another tag or by its digest.

**One download at a time.** A host downloads one image at a time, also for different namespaces. A step or a
shell whose download waits for its turn says so in its log. The wait counts toward the timeout of the step.

**A server that does not answer.** A download fails when the registry, or a server that it uses, sends
nothing for one minute. The error names the server, or the proxy in between. A slow download that goes on
has no limit of its own, except the timeout of the step.

**Log.** When a sandbox is made, the log of the step names the image and its digest. During a download,
the log of each step that waits says so, and how far the download is.

## Hosts that can run a sandbox

| Host | Can run a sandbox |
| --- | --- |
| Linux on x86-64 or ARM64 | Yes, when a user without special rights can create user namespaces, and the data directory of Dagu is on a file system that allows programs to run (no `noexec`) |
| macOS on Apple silicon | Yes, with the ARM64 build of Dagu. A Mac that is itself a virtual machine often cannot. |
| Dagu in a container, on any host | No, whatever the container allows |
| Any other host, such as Windows or an Intel Mac | No |

Linux does not need hardware virtualization. On Ubuntu 23.10 and later, AppArmor stops `dagu` from
creating user namespaces, and no package of Dagu changes this. The error names the AppArmor profile that
allows it.

`dagu sandbox check` tells what a host lacks, and prints the commands that add it. The error of a step
that fails for this reason tells the same.

[Spec 108](108-peer-transport.md#environment) says how Dagu detects that it runs in a container.

**Programs that a sandbox needs.** Dagu runs sandboxes with programs of its own release, which are
installed beside `dagu`:

| Installation | Has the programs |
| --- | --- |
| Release archive, installer, `dagu upgrade`, Homebrew, `.deb` and `.rpm` packages, Dagu Desktop on macOS | Yes |
| npm package, Dagu Desktop on Linux, the command line tool that Dagu Desktop installs | No |

When they are missing or belong to another release, a step or a shell fails, and the error says how to get
them. After an upgrade, the error can also ask for a restart of Dagu.

**Shared sandboxes.** All Dagu processes on a host that use the same data directory share its sandboxes,
its [namespace sign-ins](#sign-in-for-a-namespace) and its limits. Each data directory has its own.

## Workers

A worker runs the sandboxed steps of a run on its own host, with its own configuration. The rest of this
spec applies there as on the host of the server.

### Choice of the worker

A run with a sandboxed step goes only to a worker whose host can run a sandbox. Dagu looks at every step
of the DAG file: steps in the body of `foreach`, handlers, and local DAGs that run in the same process.

- **A child run with a worker of its own**, for example through `worker_selector`, counts only its own
  steps.
- **A child DAG in another file that runs in the process of its parent** does not count. Its sandboxed
  steps fail when the worker cannot run a sandbox. To prevent this, give the child a `worker_selector`, or
  put it in the file of the parent.
- **The run of a step with `nodes` on a worker node** never needs a sandbox.

While no matching worker can run a sandbox, the run waits or fails, as for anything else that the matching
workers lack. The reason is:

```text
no matching worker can run a sandbox; "dagu sandbox check" on the host of a worker tells what it lacks
```

A worker checks its host when it starts. When the check fails, the worker logs this once, takes other
runs, and repeats the check each minute. It takes runs with sandboxed steps as soon as a check passes. A
worker of the embedded engine never takes such runs.

### Differences on a worker

- **Named sandboxes** belong to the namespace of the run, also when the worker does not know that
  namespace. When the coordinator does not tell the worker the namespace, for example because it is too
  old, the sandboxed step fails. Runs of the default namespace do not have this problem.
- **Sandboxes of the run** end with the run on the worker, also when the server stops the run, or when the
  worker stops or loses its coordinator. A retry on another worker starts with a new sandbox there.
- **Errors** about the sandbox name the worker. A command that such an error gives must run on the host of
  that worker.

## Limits

### Configuration

Each host has these settings:

| Key | Default | Meaning |
| --- | --- | --- |
| `sandbox.max_memory` | Half the memory of the host | The most `memory` that the running sandboxes have together |
| `sandbox.max_cpus` | `0`, no limit | The most `cpus` that the running sandboxes have together |
| `sandbox.max_disk` | `60GiB` | Space for all images, all sandboxes and all builds of agent CLIs together |
| `sandbox.keep_unused` | `0`, forever | How long Dagu keeps a [named sandbox that nobody uses](#disk-space) |
| `sandbox.default_image` | `node:26` | The `image` of a new sandbox whose description has none |
| `sandbox.default_cpus` | `2` | Its `cpus` |
| `sandbox.default_memory` | `4GiB` | Its `memory` |
| `sandbox.default_disk` | `20GiB` | Its `disk` |
| `sandbox.deny_network` | None | A list of destinations that no sandbox can reach |

On this host, all running sandboxes have at most 24 GiB of memory together. A new sandbox is made from
`python:3.13` with 2 GiB, unless its description says something else. Dagu deletes a named sandbox that
nobody used for two weeks:

```yaml
sandbox:
  max_memory: 24GiB
  keep_unused: 14d
  default_image: python:3.13
  default_memory: 2GiB
```

**Where a value comes from.** Dagu takes the first of these that sets the key:

1. the environment variable: `DAGU_SANDBOX_` and the key in capitals, such as `DAGU_SANDBOX_MAX_MEMORY`
2. the config file
3. the [UI](#settings-of-a-host), which can set every key except `deny_network`. This needs no restart.
4. the default

**Values.** Sizes are written as for `memory` and `disk`. `max_memory` and `default_memory` are at least
`64MiB`. `keep_unused` is a duration, such as `14d` or `12h`. When a variable or the config file has a
wrong value, each command of Dagu fails at its start, and names the key.

The default of `max_memory` is rounded to whole GiB, and is at least `512MiB`.

- **`max_memory` and `max_cpus`** count each running sandbox with its whole `memory` and `cpus`, until it
  has stopped. See [When a sandbox does not fit](#when-a-sandbox-does-not-fit).
- **The defaults** count only when Dagu makes a sandbox: for a step, for a shell, or in the UI. A new
  default changes no sandbox that exists. A default for `cpus` or `memory` above the limit of the host
  counts as the limit, so a sandbox without sizes can start on every host.
- **`deny_network`** takes the [entries of `network`](#entries-of-network). An entry without a port means
  every port:

| Entry | Effect |
| --- | --- |
| `host.internal`, or a loopback address such as `127.0.0.1:5432` | No sandbox reaches the services on the host, or the service on this port |
| `"*"` | No sandbox reaches a public address. A name is refused before it is looked up, unless `network` names it exactly. |

### When a sandbox does not fit

When a sandbox must start and `max_memory` or `max_cpus` leaves too little room, Dagu stops idle sandboxes,
the one that is idle the longest first. When this is not enough, the step or the shell waits:

- Its log names what the sandbox needs, what the running sandboxes have, and the limit.
- The wait counts toward the timeout of the step.
- Sandboxes start in the order in which they asked, so that small ones do not hold up a large one.
- A sandbox that restarts with another size waits for room too.

When a sandbox alone is larger than a limit, the step or the shell fails. The error names the size, the
limit and its key.

A lower limit stops no running sandbox. It counts for the next start, and for the steps that wait already.
But a step fails when its sandbox alone is over the new limit, also while this sandbox still runs.

### Memory and disk of one sandbox

**`memory`.** When the processes need more, one of them is killed. A step whose command is killed fails,
and its log names the limit. A sandbox that stays over the limit ends, for example because of files that
it keeps in memory.

**`disk`.** A write over the limit fails as on a full disk, and the log of the step names the limit. The
working directory does not count.

On macOS, the system of the virtual machine uses a part of `memory` and `disk`. A step can make `disk`
larger for a sandbox that has files, but [not smaller](#after-a-crash). For a larger `disk`, the data
directory of Dagu must be on a volume that can clone files, such as an APFS volume. Otherwise the step
fails, and the sandbox keeps its disk.

### Disk space

Dagu deletes some things by itself:

| What | When |
| --- | --- |
| An image that no sandbox needs, and a build of an agent CLI that no step or shell uses | After 14 days without use. Earlier when a new sandbox, image or build would not fit in `max_disk`, starting with the one that nobody used for the longest time. |
| A named sandbox that no step and no shell uses | Only when the host sets `keep_unused`, after that time. |

Dagu checks these times when a sandbox on the host starts or stops. A host that runs no sandbox any more
keeps its images, builds and named sandboxes until a person deletes them: the sandboxes with
`dagu sandbox rm`, and the images and builds with [`dagu sandbox cache rm`](#the-cache).

It never deletes these to get space:

- a named sandbox
- files of a working directory
- a [namespace sign-in](#sign-in-for-a-namespace), which does not count toward `max_disk` either

When there is still not enough space, the step or the shell fails. The error names the limit and the named
sandboxes of the namespace that nobody uses, the largest first, and says how to delete one. It also gives
the space that the sandboxes of other namespaces take.

During the download of an image, the downloaded data and the stored image together must fit in `max_disk`.
Until the download ends, the space in use can pass `max_disk` by the size of what is being downloaded.

**Deleted namespaces.** The named sandboxes of a deleted namespace stay on the host, under the same rules.
A person can [stop and delete them](#sandboxes-of-other-namespaces). No step or shell makes a new sandbox
in a namespace that does not exist.

Besides what this section counts, a run leaves only its working directory, logs and artifacts on the host,
and a namespace sign-in that its agent renewed.

## Commands

| Command | Result |
| --- | --- |
| `dagu sandbox check` | Tells whether this host can run a sandbox. If not, it lists what is missing, prints the commands that add it, and exits with 1. |
| `dagu sandbox ls` | Lists the named sandboxes with their state, image, size and last use, and with the CPUs, memory and disk with which each last started. Below the list, it says why the files of a stopped sandbox [may lack changes](#after-a-crash). `--json` prints all this as JSON. |
| `dagu sandbox shell NAME [-- COMMAND]` | Opens a shell in a sandbox, or runs one command there. |
| `dagu sandbox stop NAME` | Stops a sandbox and keeps its files. The command waits until the sandbox has stopped. When Dagu cannot save the files, the sandbox still stops, but the command fails and says why. |
| `dagu sandbox rm NAME` | Deletes a sandbox and all its files, also the sign-ins in it. The command waits until they are gone. |
| `dagu sandbox sign-in CLI` | Signs an agent CLI in [for a namespace](#sign-in-for-a-namespace), and says whether it worked. Without `CLI`, lists the CLIs that a person can sign in this way, and whether each is signed in. |
| `dagu sandbox sign-out CLI` | Deletes the sign-in of the CLI for a namespace. It fails when there is none. |
| `dagu sandbox cache ls` | Lists the images and builds of agent CLIs that the host keeps, with their ID, names, size and last use, and the sandboxes that need each image. `--json` prints this as JSON, with the whole IDs. See [The cache](#the-cache). |
| `dagu sandbox cache rm ID...` | Deletes images and builds of agent CLIs, and prints the space that it freed. `--unused` deletes all that nothing needs. |

`stop` and `rm` fail while the sandbox is in use or a step waits for it.

The commands work on the host where they run, and need the rights of the Dagu user there. All except
`check` and `cache` take `--namespace`; `cache` refuses it, as the cache belongs to the host. Without it, `ls`
lists the sandboxes of all namespaces.

Where Dagu can never run a sandbox, such as in a container or on Windows, the help shows only `check`.

### Opening a shell

`dagu sandbox shell` opens a shell for a person, for example to sign in an agent CLI or to look at the
files:

- **A new sandbox.** When there is no sandbox of this name, the command makes one and says so. It uses the
  [defaults of the host](#configuration), and the image of `--image`. A later step that sets something else
  [changes the settings](#other-settings).
- **An existing sandbox.** The shell uses the sandbox as it is. With `--image`, the command fails when the
  sandbox was made from another image. When `sandbox.deny_network` changed, the shell waits until the
  sandbox is idle, and Dagu restarts it.
- **What the shell sees.** It starts in `/root` and sees no shared folder and no
  [namespace sign-in](#sign-in-for-a-namespace). It does not run a `setup` script.
- **Agent CLIs.** The shell finds each build of an agent CLI that Dagu downloaded on this host. When the
  command is a CLI that [Dagu can add](#where-the-cli-comes-from), such as `copilot`, Dagu downloads it if
  needed. On Linux before 5.12, the shell starts without the builds and says why.
- **Exit code.** It is the exit code of the shell or the command. After a signal, it is 128 plus the
  number of the signal.

The command gets a terminal when the input and the output of `dagu sandbox shell` are terminals.
Otherwise, it reads and writes them as they are, so that it works in a script. The shell is the login
shell of root in the sandbox, or `/bin/sh`.

### Sandboxes of other namespaces

`--namespace` takes the name of a namespace. Some sandboxes belong to a namespace that this host does not
know by name:

- **A deleted namespace.** `ls`, `stop` and `rm` take its ID, but not its name, which a new namespace can
  have. `ls` shows the ID beside the old name. `shell` does not open in it.
- **A namespace of the server, on the host of a worker.** The commands take its name or its ID. When
  several such namespaces had the same name, they take only an ID, and the error lists the IDs. When the
  error of a step gives the command `dagu sandbox rm`, it has the ID. The host cannot know that the server
  deleted such a namespace, so `shell` can still make a sandbox in it.
- **A namespace of the server that has no sandbox on the host of the worker.** `sign-in` and `sign-out`
  take its ID, but not its name. The error of a step without a sign-in gives the command with this ID.

### The cache

The images and builds of agent CLIs belong to the host: the sandboxes of all namespaces share them.
`dagu sandbox cache ls` shows each with:

- **An ID**, the digest of the image or of the file of the build. The table shows its first 12 digits.
- **Names**: the tags of an image as people write them, such as `node:26`, and an agent CLI with the version
  that this release of Dagu downloads, such as `claude 2.1.0`. A tag names one image, so an image can have
  no name. An agent CLI that another release downloaded has its name alone.
- **The sandboxes that need an image**: each sandbox made from it, also a stopped one, and the sandbox of a run
  or a sign-in.

`dagu sandbox cache rm` takes an ID whole, or a start of it that no other ID has. It never deletes:

- an image that a sandbox needs, also while the sandbox is stopped, as the sandbox could not start again.
  The error names the sandboxes.
- a build of an agent CLI that a step or a shell uses.

It deletes what it can, and prints each deletion on its output and the space freed. For an ID that it cannot
delete, such as an unknown one, the start of several IDs, or one in use, it prints why on its error output.
It then exits with 1. `--unused` deletes every image that no sandbox needs and every build that no step or
shell uses. When one of these deletions fails, it still deletes the others, and exits with 1. It also removes
what downloads and deletions that were stopped before they finished left on the disk.

Dagu downloads a deleted image or build again when a sandbox needs it. A tag can then give a
[newer image](#images). When a person deletes an image while a new sandbox is made from it, Dagu downloads
it again once for that sandbox.

## UI and REST API

The UI shows the named sandboxes on the host of the server and on the hosts of
[workers](#hosts-of-workers).

| Place | Content |
| --- | --- |
| The page **Sandboxes**, for each sandbox | Its name, namespace, state, image, size, last use, links to the runs that use it now, and a mark when its kept files [may lack changes](#after-a-crash) |
| The page **Sandboxes**, for each host | Which agent CLIs have a [namespace sign-in](#sign-in-for-a-namespace) for the selected namespace. When the host cannot run a sandbox: what is missing, and the commands that add it. The [settings of the host](#settings-of-a-host) and what takes its disk, unless Dagu can never run a sandbox there. |
| The page of a sandbox | The same facts about the sandbox, its CPUs, memory and disk, why its kept files may lack changes, the digest of the image, the YAML that uses the sandbox in a DAG, and a terminal |
| The details of a step | The sandbox of the step, what it refused, and a sign-in that is missing. See [Details of a step](#details-of-a-step). |
| The page of a DAG | A sign-in that is missing, before a run. See [Notice before a run](#notice-before-a-run). |
| The form of a step in the editor | Where the step runs. See [Form of a step](#form-of-a-step). |
| The list of steps in the editor | The sandbox that a new step gets. See [Sandbox of a new step](#sandbox-of-a-new-step). |

The pages change no settings of a single sandbox, because the DAG describes them. They read the sandboxes
when a person opens them or does something there. Only while a sandbox is stopping do they refresh by
themselves, every 5 seconds.

### Rights

| Action | Needed right |
| --- | --- |
| See the sandboxes and the sign-ins of a namespace | To see the DAGs of the namespace |
| Stop a sandbox | To run the DAGs of the namespace |
| Delete a sandbox | The role `admin` in the namespace |
| Make a sandbox, or open a terminal in one | The role `admin`, a server with built-in authentication, and the server permissions `write_dags` and `run_dags` |
| Sign an agent CLI in for a namespace | The same as for a terminal |
| Sign an agent CLI out | The role `admin` in the namespace |
| See the settings of a host | To see the DAGs of a namespace |
| Change the settings of a host | The role `admin` |
| See the images and builds of agent CLIs that a host keeps, or delete them | The role `admin` |

A terminal needs these rights because its shell runs commands where the steps of DAGs run.
`terminal.enabled` does not matter here. It controls only the terminal of the host itself.

The [cache](#the-cache) of a host serves the sandboxes of all namespaces, and its list names these
sandboxes. So only an admin sees it.

A sandbox whose namespace the server does not have, for example a deleted one, is visible only to a person
who can see the DAGs of every namespace. To stop or delete it, a person needs the right in every
namespace. No terminal opens in it. The UI marks it, and the REST API names its namespace by ID.

**Audit log.** The audit log has:

- each stop and deletion that Dagu agreed to, also when the person did not wait for the end
- each sign-out
- each change of the settings of a host, with the old and the new values
- each deletion of images and builds of agent CLIs, with the ID, the kind, the names and the size of each that
  went. When others failed to go, its `outcome` is `partial`.
- the start and the end of each terminal, with the person, the time and the address. The start names the
  sandbox, or the agent CLI that a person signs in. The end says why the terminal ended.

The audit log never has what a person types in a terminal, because it can be a password or a key. The audit
log needs an active [license or trial](112-api-keys-and-service-accounts.md#how-to-see-who-used-a-key).

### Terminal

A person can open a terminal on the page of a sandbox. It is a [shell](#opening-a-shell) as in
`dagu sandbox shell`: the sandbox is in use while it is open. The limits of the web terminal on the number
of sessions apply.

- A visit or a link never makes a sandbox, starts one or opens a shell. A person must ask for it.
- To make a sandbox, a person gives its name, an image and a namespace, on the host of the server or of a
  connected worker. The UI shows the default image and sizes of this host. It opens the terminal of the new
  sandbox at once. For a name that exists, it leads to the page of that sandbox.
- A [namespace sign-in](#sign-in-for-a-namespace) opens in a terminal of its own, which ends with the CLI.
  The UI then says whether the CLI is signed in.
- Where the server does not allow a terminal, or the sandbox is on a remote node, the UI gives the command
  `dagu sandbox shell` or `dagu sandbox sign-in` instead, and names the host where it must run.
- On a host where Dagu can never run a sandbox, the UI offers neither a terminal nor a new sandbox.

### Details of a step

The details of a step show the name of its sandbox, the image and its digest, each limit that the sandbox
reached while the step ran, and the refused destinations. The steps in the body of `foreach` show no
sandbox.

**Sign-in.** When a `harness.run` step failed, the details help an admin to sign its CLI in:

- **`claude` or `codex` had neither a sign-in nor a key.** The details offer a
  [namespace sign-in](#sign-in-for-a-namespace) for the namespace of the run, on the host where the step
  ran. When it succeeds in the terminal of the UI, the UI then opens the retry of the step, for a person
  who can retry it.
- **Any other failure in a named sandbox.** The details link to the page of that sandbox, where a person
  can sign the CLI in.

When the UI cannot open a terminal on the host, it names the host and gives the command that must run there.
For a namespace sign-in on the host of a worker that is not connected, it refers to the command in the error
of the step.

**Allowing a refused destination.** A refused destination has a button when an entry of `network` can
allow it. The button adds the entry to the YAML in the editor. It saves nothing and starts no run, and
undo takes it back.

- The entry goes to the place that describes the sandbox: the step, the DAG, or each place that describes
  the name. A sandbox without `network` gets `["*", <entry>]`, since it reaches every public address.
- For an address of the host, the entry is `host.internal` with the port.
- A [destination that is always refused](#destinations-that-are-always-refused) has no button. Neither has
  one in which Dagu masked a secret, because the entry could hold a part of the secret.
- There is no button for a person who may not edit the DAG, or when the editor does not show the YAML of
  the DAG that ran. When the YAML does not show where the sandbox is described, for example because a
  custom action sets it, a text says so.
- An allowed name can still be refused in a later run, because of the addresses that it leads to.

### Notice before a run

The page of a DAG shows a notice when a `harness.run` step would run `claude` or `codex` in a sandbox
without a model connection, a credential of its own, or a
[namespace sign-in](#sign-in-for-a-namespace). It shows to people who can run the DAG, once for each CLI,
and names the CLI and the host.

- An admin can sign the CLI in from the notice.
- A person who can edit the DAG can go to the model connection in the form of the step, when a connection
  can serve the CLI there.
- The notice never stops a run. When the CLI still has no sign-in, the step fails.

Dagu shows no notice when it cannot be sure, for example when the run goes to a worker, or when the sandbox
is made from another image than `node:26`, which can have a sign-in of its own.

### Form of a step

The form in the editor offers these places for a step: the host, the sandbox of the DAG, or a sandbox of
its own with its name, image, setup, network, excluded folders and limits. For a step that cannot run in a
sandbox, it says why.

- The form shows a setting that is not set as its default, and an empty `network` as no network. No choice
  gives the sandbox more access than the form shows. The defaults of an image and a size depend on the host
  that runs the step, so for them, the form only says that the host decides.
- For the name, the form suggests the names in the DAG and the named sandboxes on the host of the server.
  It takes any other name too. For a name that another part of the DAG describes, it writes only the name,
  and says whose settings apply.
- The form does not change the `sandbox` of the DAG. A person edits it in the YAML.
- When the host of the server cannot run a sandbox, the form still offers one. It says that a worker must
  run the DAG.

### Sandbox of a new step

When a person adds a `harness.run` step from the list of steps in the editor, the editor gives the step a
sandbox with the name of the DAG. In the DAG `Daily-report`, the new step is:

```yaml
steps:
  - name: harness_run
    action: harness.run
    with:
      prompt: TODO
      provider: claude
    sandbox:
      name: daily-report
```

The name is in lowercase, and a `-` replaces everything that is not a letter from `a` to `z` or a digit. Two
cases differ:

- When another part of the DAG describes this name with other settings, the step takes these settings.
- When the name of the DAG gives no valid name for a sandbox, the step gets `sandbox: true`.

The editor gives the step no sandbox in these cases:

- The DAG has a sandbox, or the step [cannot have one](#which-steps-run-in-a-sandbox).
- No host to which the runs of the DAG go can run the sandbox now. On the host of the server, this includes
  its limits. A worker does not report its limits.
- Dagu [cannot add](#where-the-cli-comes-from) the agent CLI of the step, or of a `fallback` that the DAG
  gives it, to a sandbox.

The list shows the sandbox before the person adds the step. A new `agent.run` step gets none, since its
agent has no tools until the author adds them. The editor adds no sandbox to a step that is already in the
DAG, or that a person copies or writes in YAML.

### Hosts of workers

The page **Sandboxes** shows the sandboxes of each host apart. The same name on two hosts names two
sandboxes.

- **What counts as one host.** Workers that share a data directory are one host, also on several machines.
  When they share the data directory of the server, they are the host of the server. A host keeps its ID
  when its workers restart.
- **Name of a host.** The UI shows the ID that was set for one of its workers, or else the name of its
  machine.
- **Missing hosts.** A worker that does not take the request within 5 seconds, or a host without a
  connected worker, does not hold up the others. The page says which host did not answer, and also when it
  could not read the list of workers.
- **Equal worker IDs.** When workers on different hosts have the same ID, the page shows only the host of
  the one that reported last.
- **Workers without a host here.** The page does not show the host of a worker of an older release, or a
  host where Dagu can never run a sandbox.
- **Lost answers.** When a worker did not take a request, nothing happened, and the UI says so. When the
  worker took it but its answer was lost, the UI says that the outcome is unknown, and reads the sandboxes
  again. It does not repeat the request. When the worker agreed to a stop or a deletion and only the answer
  about its end was lost, the UI shows it as one that goes on.
- **Terminals.** A terminal on a worker ends with its shell when the page closes, when the connection
  breaks, or when the server, the coordinator or the worker stops.

The audit log names the host and the worker. It also has a stop, a deletion, a sign-out or a change of the
settings with an unknown outcome: its `outcome` is `unknown`. Its entry of a deletion of images and builds
then has the ID of the request, or that it asked for all unused ones.

**Trust.** Dagu does not check that a worker belongs to the host for which it answers. So any worker that
the coordinators accept can answer for any host, also for a terminal or a sign-in.

### Settings of a host

For each host, the page **Sandboxes** shows the memory, the CPUs and the disk that its sandboxes use, each
with its limit, and when Dagu deletes an unused sandbox.

An admin can change the [settings](#configuration) in a dialog. It has the limits, the defaults of a new
sandbox, and the days after which Dagu deletes an unused sandbox.

- A value that a variable or the config file sets cannot be changed here. The dialog names the variable or
  the file.
- An empty field returns the setting to its default.
- All values are saved together. They count at once for what Dagu starts next on the host.

For an admin, the disk figure opens a dialog of what takes the disk. It splits the figure into the sandboxes
and the [cache](#the-cache), and lists the images and agent CLIs of the cache, the largest first, with the
size and the last use of each, and the sandboxes that need an image.

- **Delete** deletes one image or agent CLI, and **Delete unused** each one that nothing needs, by the rules
  of [The cache](#the-cache). An image that a sandbox needs has no **Delete**. Both ask first.
- The space that nothing needs is an upper bound: the list does not tell an agent CLI that a step or a shell
  uses, which **Delete unused** keeps.
- After a deletion, the dialog and the page show the new list and disk.
- With workers, each host has its own disk and dialog.

### REST API

| Request | Result | Needed right |
| --- | --- | --- |
| `GET /api/v1/sandboxes/hosts` | The hosts, with the one of the server first | To see the DAGs of a namespace |
| `GET /api/v1/sandboxes` | The named sandboxes of a host | As in [Rights](#rights) |
| `GET /api/v1/sandboxes/check` | Whether a host can run a sandbox, and what it lacks | To see the DAGs of a namespace |
| `POST /api/v1/sandboxes/{namespace}/{name}/stop` | Stops a sandbox | As in [Rights](#rights) |
| `DELETE /api/v1/sandboxes/{namespace}/{name}` | Deletes a sandbox | As in [Rights](#rights) |
| `GET /api/v1/sandboxes/sign-ins` | The agent CLIs that a person can sign in for a namespace, and whether each is signed in | As in [Rights](#rights) |
| `DELETE /api/v1/sandboxes/sign-ins` | Signs an agent CLI out | As in [Rights](#rights) |
| `GET /api/v1/sandboxes/settings` | The settings of a host: the value, the default and the source of each, and for a limit, what the sandboxes use now and what the host has | As in [Rights](#rights) |
| `PUT /api/v1/sandboxes/settings` | Sets everything that the UI can set, at once. A setting that the request leaves out returns to its default. | As in [Rights](#rights) |
| `GET /api/v1/sandboxes/cache` | The [cache](#the-cache) of a host: the ID, the kind, the names, the size and the last use of each image and build, and the sandboxes that need each image | As in [Rights](#rights) |
| `DELETE /api/v1/sandboxes/cache` | Deletes the image or build whose whole ID `id` gives, or with `unused=true` each one that nothing needs, and returns what it deleted | As in [Rights](#rights) |
| `GET /api/v1/dags/{fileName}/sign-ins` | What the [notice before a run](#notice-before-a-run) says: the host, and each CLI with the first step that runs it, and whether a model connection of this step can serve it | To see the DAG |

In a request below `/api/v1/sandboxes`, the query parameter `host` names the host of a worker by its ID.
Without it, the request goes to the host of the server.

For `/api/v1/sandboxes/sign-ins`, the query parameter `namespace` names the namespace. Without it, the
request is for the default namespace. A sign-out names the CLI in `cli`. No request signs a CLI in, since
this needs a terminal.

In the settings, memory and disk are in bytes, and `keepUnused` is in seconds. Without a limit, or when
Dagu keeps unused sandboxes forever, `value` is absent in the answer. In a request, this is `0`. The source
is `env`, `file`, `ui` or `default`.

| Status | Meaning |
| --- | --- |
| `202` | Dagu agreed to the stop or the deletion, but did not see its end within 10 seconds. It goes on. |
| `204` | The stop, the deletion or the sign-out is done. |
| `400` | A setting has a wrong value, or the request has an unknown field. A deletion from the cache has neither `id` nor `unused=true`, or both. |
| `403` | The caller lacks the right. |
| `404` | There is no such sandbox, image, build, host or sign-in, or the caller cannot see its namespace. |
| `409` | The sandbox is in use. For the settings: a variable or the config file sets one of them. For an image: a sandbox needs it, and the message names the sandboxes. For a build: a step or a shell uses it. Nothing changes. |
| `500` | The host failed. A deletion with `unused=true` may have deleted some images and builds first: the message says how many, and the audit log names them. |
| `501` | The worker of the host is of an older release and cannot do the request. Nothing happened. |
| `502` | The answer of the worker was lost, so the outcome is unknown. |
| `503`, `504` | The worker is not connected or did not take the request. Nothing happened. `504` can also mean, on any host, that the sandbox did not answer within 10 seconds. |

After a `202`, the list of sandboxes shows the sandbox as `stopping` until it has stopped. A deleted sandbox
is no longer in the list. When the stop or the deletion fails after the answer, the reason is in the log of
the server, or in the log of the worker for a sandbox on its host.

Other parts of the API are about sandboxes too:

- **A run** has what the details of a step show, in the field `sandbox` of each step.
- **The definition of a DAG** says for each step and handler whether a sandbox of the DAG is its default,
  in the field `dagSandboxDefault`.
- **The details of a DAG** say in the field `sandboxSignIns` whether the request for its sign-ins can name
  a CLI.
- **The validation of a DAG** says in the field `newStepSandboxes` which
  [sandbox a new step gets](#sandbox-of-a-new-step) in the editor.
