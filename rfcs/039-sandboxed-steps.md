# RFC 039: Sandboxed Steps

- **Status:** Implemented, in beta
- **Date:** 2026-12-23
- **Builds on:** Spec 067 (`harness.run`), Spec 091 (`agent.run`), Spec 094
  (model gateway), and Spec 095 (MCP gateway)
- **Affected areas:** `spec` and `ir` (the key `sandbox`), `runtime` (steps in
  a sandbox), `sandbox` (new: sandbox processes, the gVisor and macOS drivers,
  init, images), `service/worker` and `service/coordinator` (routing),
  `cmn/config` (host limits), `cmd` (`dagu sandbox`), `api/v1`, `ui`, `desktop`
  (macOS helper), `specs`, `conformance`, and `docs`

## Summary

Let a step run in a sandbox, and let steps and DAGs share one.

```yaml
steps:
  - id: fix
    sandbox: { name: dev }
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
```

The agent works in the step's own working directory, as it does without a
sandbox. It cannot touch the rest of the machine. The sandbox named `dev` keeps
what is installed in it, so the next step, run, or DAG that names it finds its
tools and caches in place.

On Linux a sandbox is a gVisor sandbox. On a Mac it is a small Linux VM. The
YAML is the same. Dagu itself runs on that Linux host or Mac, as the server or as
a worker, and not in a container.

The author decides which steps run in a sandbox and which one they share. Dagu
does the rest: it starts the sandbox, shares the working directory, stops the
sandbox when it is idle, and deletes it when nobody has used it for a while.

## Problem statement

A coding agent works best when it can run any command without asking. On the
host it then runs with every right of the Dagu user: it can read keys, delete
files outside the project, and change what is installed (Spec 103, Limits).

`container` isolates a step today. It needs Docker, shares the host's kernel,
and keeps the installed tools only if the author manages a container or an
image. On a Mac it also needs Docker Desktop or a replacement.

## Principles

1. **The author decides.** Dagu does not require a sandbox, and does not judge
   which steps should share one.
2. **A sandbox changes where a step runs, not what it can do.** Adding the key
   is enough: a step that works on the host works in a sandbox with the same
   files, model, tools, and git, and needs no list of them.
3. **Reuse is the point of a name.** What a step installs stays for the next.
4. **Results live on the host**, in the working directory. What a sandbox holds
   can be made again, but for what a person did in it, such as a sign-in. Dagu
   deletes a named sandbox by itself only after a time that a person sets,
   never to free space, and never because a DAG asks for another image.
5. **Fail closed.** Dagu never runs a sandboxed step outside a sandbox.

## Goals

1. An agent runs with full freedom inside a sandbox, or with what its
   `agent.run` step grants, and cannot reach the host beyond the step's working
   directory and the repository of a [git worktree](#git).
2. Steps and DAGs share a sandbox by name.
3. A sandbox works on an ordinary Linux server and on a Mac, with no Docker
   daemon and no hardware virtualization on Linux.
4. An unattended host does not fill up.

## Non-goals

- Protecting a step on the host from files that a sandboxed step wrote.
- Separating the steps that share a sandbox from each other.
- Running code from strangers next to code that must stay secret from them.
- macOS or Windows programs, GPUs, and containers or VMs inside a sandbox.
- Windows hosts. A Windows server can send the DAG to a worker.
- Isolation with containers. The key `container` does that.
- Sandboxes where Dagu runs in a container, on Docker or Kubernetes. There the
  platform makes and scales the containers, and Dagu would not own the sandbox. That
  is another design, for an RFC of its own.

## Guarantees

- **G1.** A process of a sandboxed step makes no system call to the host's
  kernel itself. gVisor's kernel or the VM's kernel answers it.
- **G2.** It sees no file of the host except the step's working directory, the
  repository of a [git worktree](#git), and the files that Dagu passes to the
  step.
- **G3.** It gets only the environment that the DAG gives the step, and nothing
  of the host's own but the name and email address of its git. A key of a model
  connection stays on the host.
- **G4.** It has no network of the host. Every connection goes through Dagu,
  which refuses the host itself and cloud metadata addresses.

## Example

```yaml
# fix-and-push.yaml
type: chain
working_dir: ~/src/shop
secrets:
  - name: SHOP_TOKEN
    provider: env
    key: SHOP_TOKEN
steps:
  - id: fix
    sandbox: { name: dev }
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests and commit the fix.

  - id: test
    sandbox: dev
    run: npm ci && npm test

  - id: push
    sandbox: true
    secrets: [SHOP_TOKEN]
    run: git push "https://x-access-token:$SHOP_TOKEN@github.com/acme/shop.git" HEAD
```

- `fix` and `test` run in the sandbox `dev`, on the files of `~/src/shop`.
  Codex is signed in there, as [Agents](#agents) describes.
- `push` runs in a new sandbox, which only this run uses. The agent can change the
  hooks and the configuration in `.git`, which `git push` runs. On the host they
  would run with the host's rights. Here they reach a token of this repository at
  most, which no other step gets.
- If `test` fails, retrying it does not run the agent again. The changed files
  are in `~/src/shop`, as after any step.
- Another DAG that names `dev` uses the same sandbox.

A sandbox for the whole DAG, with one step left out, which reads no file of the
working directory:

```yaml
sandbox: { name: dev, image: node:22 }
steps:
  - id: test
    run: npm test
  - id: report
    sandbox: false
    run: uptime
```

## Design

### Overview

```text
 host                                             sandbox "dev"
 -----------------------------------              ---------------------
 DAG-run A - step fix  -+                         init
 DAG-run A - step test -+--> sandbox process ---> |- command of fix
 DAG-run B - step lint -+     |                   |- command of lint
                              |                   '- virtual network
 ~/src/shop  <----------------+---- shared ---->  ~/src/shop
                              |- connections to the Internet
                              '- model relay of each step
```

Dagu's runner stays on the host. Only the command of the step runs in the
sandbox. Scheduling, retries, approvals, child DAGs, logs, and outputs therefore
work as for any step.

The first step that needs a sandbox starts a **sandbox process** for it. The
process owns the sandbox, and later steps on that host connect to it. It ends
with the sandbox. Dagu has no new service to run. When a run's process dies, its
connection closes and the commands of that run end. When the sandbox process
dies, the sandbox ends with it.

The same init runs in gVisor and in the VM. It starts the commands and makes the
virtual network. Only the way to start the sandbox, to share a folder, and to
keep the disk differs.

### The key `sandbox`

`sandbox` is valid on a step and at the root of a DAG, as `container` is.

| Form | Meaning |
| --- | --- |
| An object | The sandbox to use, with the keys below |
| `true` | The same as an object without keys |
| A name | The sandbox of that name, which another place in the same document describes with an object |
| `false` | On a step only: run on the host although the root has `sandbox` |

| Key | Required | Meaning |
| --- | --- | --- |
| `image` | No | An OCI image reference: the sandbox's file system. Without it, a named sandbox is used as it is, and a new one is made from the default image of the host, `node:26` unless set, which has the tools that agents use most |
| `name` | No | The sandbox to share |
| `setup` | No | A script that installs tools in the sandbox, [once](#setup) |
| `exclude` | No | Folders of the working directory that are not shared. The sandbox has its own at that path. The default is `[node_modules, .venv]`, at any depth, on macOS, and none on Linux |
| `network` | No | The only destinations that the sandbox can reach. Without it, the Internet |
| `cpus`, `memory`, `disk` | No | Limits of the sandbox. Without one, a named sandbox keeps the one it has, and a new one gets the default of the host: 2, `4GiB`, and `20GiB` unless set |

The root key is the default of the steps that can run in a sandbox: commands,
scripts, `harness.run`, and `agent.run`, in lifecycle handlers too. Other
steps, such as `http.request` or `dag.run`, run on the host as before, and
`sandbox` on one of them is an error. So is `sandbox` with `container` on the
same step or root. Preconditions and command substitution run on the host. A
child DAG does not inherit the sandbox of its caller.

Every document that uses a name describes it, so a DAG still runs from its
YAML alone. One document cannot describe a name twice in different ways.

### Which sandbox a step gets

- **With a name**, the sandbox of that name on the host that runs the step. All
  DAGs of a namespace share its names. A namespace created again under the
  name of a deleted one starts with none of its sandboxes.
- **Without a name**, a sandbox of the DAG-run. Its steps with the same settings
  share it, and it is deleted when the run ends.

Many steps, also of different runs, DAGs, and working directories, can run in
one sandbox at once. They share its files, its processes, and its memory. An
author who wants them apart gives them different names.

A sandbox runs with one set of settings at a time. When a step asks for a name
with another `network` or limit, it starts after the steps in that sandbox have
ended. The sandbox restarts and keeps its disk.

A step that asks for a name with another `image` fails, and the error names both
images. Two DAGs that chose one name by chance would otherwise delete each other's
tools and sign-ins at every run. Either DAG can use another name, or a person can
delete the sandbox.

A tag that moves in the registry does not rebuild a sandbox. `dagu sandbox rm`
does, at the next use.

### Setup

```yaml
sandbox:
  name: dev
  setup: |
    corepack enable
    apt-get update && apt-get install -y ripgrep
```

`setup` makes a sandbox disposable. Without it, tools that a person installed in
a terminal are missing on another worker, and after a deletion. With it, the YAML
alone describes the sandbox.

- The script runs as root in `/bin/sh -e` of the sandbox, before the first step
  that asks for it. One script runs in a sandbox at a time, so that two package
  managers do not collide: a step whose text has not run waits, and others do not.
- Each distinct text runs once in a sandbox. DAGs that share a name can have
  different ones, which add to each other. A text that changed runs on top of what
  is there, and `dagu sandbox rm` starts anew.
- The mark that a text ran is in the files of the sandbox, so that a sandbox that
  comes back [without its last changes](#life-of-a-named-sandbox) runs it again.
- It sees no folder of the host, no secret, and no variable of the step, so its
  result depends on the image and the text alone, apart from the name and email
  address of [git](#git) on the host, which every command gets. The packages of a
  project belong in a step instead, which runs again when the lockfile changes.
- It uses the network of the sandbox, `network` included.
- Its output is in the log of the step that ran it. When it fails, that step
  fails, and the next one runs it again.

A sandbox without a name runs it in each run.

### Life of a named sandbox

| State | When | Uses |
| --- | --- | --- |
| Running | A step uses it, and one minute longer | Memory and disk |
| Stopped | It is idle | Disk |
| Deleted | A person deletes it, or no step and no shell used it for `keep_unused`, if a person set it | Nothing |

A stop keeps the disk, not the processes. When a step ends, Dagu ends its
processes as on the host. A process that detached itself lives until the sandbox
stops. Starting again takes under a second in the [prototype](#prototype).

After an upgrade of Dagu, a running sandbox ends when its steps have, and starts
again with the new version.

**Keeping the disk.** The VM on a Mac has a disk of its own. A VM that is
killed comes back with its disk as after a power loss: ext4 recovers, and what
the VM had not written to the disk yet is lost. gVisor holds what was written
to the image's files only while it runs. So Dagu saves a sandbox before it
stops or ends at its memory limit, and a named sandbox also once no step has
used it for half a minute: the VM writes to its disk what it still holds in
memory, and gVisor writes all that the sandbox ever wrote. The half minute
spares steps that follow each other from a save. A step that comes during the
save of an idle sandbox gets it at once, and its commands wait only while
gVisor writes the save, which pauses the sandbox. A step that comes while the
sandbox ends at its memory limit waits for the end, and starts it again. The
end of a DAG run deletes its sandbox without a save. A gVisor sandbox that is
killed comes back as it was last saved, and a VM as after a power loss, which
can also keep changes made after the last save. The log of the next step says
that it may lack changes. Either loses installed tools at most, because the
results are in the working directory.

### Files

The sandbox sees the working directory itself, at the same path as on the host.
Nothing is copied. A change on one side is there on the other at once, and
retries, artifacts, and later steps see the files as they do today. Steps that
use one directory at the same time affect each other as they do on the host.

- **Several directories.** A sandbox that runs gets the directory of each new
  step, and does not restart. A command sees the folders of its own step, while
  it runs, and not those of another step.
- **Excluded folders.** The sandbox has its own folder at that path, which it
  keeps until the folder of the host that holds the path is gone, as a removed
  worktree is. The host's stays as it is, but on a Mac a command can remove the
  folders, so that `rm -rf node_modules` and `git worktree remove` work as on
  the host; the host's own packages stay. On a Mac, the defaults hold programs
  built for macOS, so the Mac and its Linux VM each keep theirs. On Linux, the
  host and the sandbox run programs for the same system, so nothing is
  excluded unless a DAG says so. An entry without a slash
  names each folder of that name below the working directory, as a repository
  with several packages has. For `node_modules`, that includes each place where an
  install puts one, beside a `package.json` that declares dependencies or
  workspaces and beside a `pnpm-workspace.yaml`, so that a first install goes to
  the sandbox too. Dagu looks for them when a command starts, and not in excluded
  folders and `.git`. It makes an empty folder on the host where there is none,
  since the sandbox's own needs a place.
- **The step's own folders**, such as its artifact folder, and its output file
  are shared too.
- **Owners.** What a step writes belongs to the Dagu user on the host.
- **Links.** The path of a working directory can pass through symbolic links of
  the host, such as `/tmp` on a Mac. A program in a sandbox can make a link in a
  shared folder, and a later step with that path would share whatever it leads to.
  So Dagu keeps the list of the folders that it shared, and refuses a path through
  a link that lies in one of them. Folders that are gone leave the list.

#### Git

- **Name and email address.** Commits have those of the Dagu user on the host,
  also in a setup and in a shell of a person. Dagu reads them from the
  configuration of the user and of the system, not from the repository, which an
  agent can change. Init writes them to a file of the sandbox that
  `/etc/gitconfig` includes at its top, before each command. So they rank below
  every other configuration: the repository, the image, and the step can set
  others, and `git config --system` works as without them. If init cannot change
  `/etc/gitconfig`, as when it is a symbolic link, the command runs, and the log
  says why. Git has read includes since 1.7.10, and git from the packages of a
  distribution reads `/etc/gitconfig`, so it gets them. Other git reads
  `/etc/gitconfig` only when built for it: git built from source into
  `/usr/local` reads `/usr/local/etc/gitconfig`, and gets none. Dagu does not
  know which git a command runs, so the log cannot say so; the image or the step
  sets them for such git. No variable ranks them right for every git:
  `GIT_CONFIG_SYSTEM` replaces `/etc/gitconfig` and needs git 2.32, and
  `GIT_CONFIG_COUNT` ranks above the repository.
- **Worktrees.** The `.git` of a linked worktree is a file that names a folder in the
  main repository. Without that repository, git does not work, and worktrees are
  how several agents work on one project at once. So the sandbox also sees the
  `.git` folder of the main repository, at its path and with write access. An
  agent can change its hooks and configuration as those of the working directory,
  and git on the host that runs there later does what they say, as the
  [non-goals](#non-goals) accept. A step that makes worktrees for agents runs in
  the sandbox too.

An agent can write that file, and could name any folder of the host in it for the
next step. So Dagu shares a repository only if the repository itself lists the
worktree: the file must name `<repository>/worktrees/<id>`, and the file `gitdir`
there must name the `.git` file of the working directory. Dagu takes `<repository>` from that path
alone, and never follows the file `commondir` beside it. An agent can write the
file `gitdir` too when it lies in a folder that Dagu shared: with the working
directory `~/worktrees/x`, both files would give the next step the home folder.
So that file counts only if each shared folder that holds it, where its links
lead, holds the repository too: the innermost such folder of each is the same. A
sandbox that could write the file then had the repository already. If the two do
not agree, nothing more is shared, and the step's log says why. A submodule has
no such file, and is not shared.

A working directory below the top of a repository does not get its `.git`. Git
would take every file outside the working directory for a deleted one.

#### Without a working directory

Without `working_dir`, the step uses the working directory that Dagu gives it
today. A working directory that is the home folder, or that holds the Dagu data
directory, shares more than most authors intend, so `dagu validate` warns.

### Environment, secrets, and users

A step gets the image's environment, then the variables that the DAG gives it,
such as `env`, `secrets`, params, and Dagu's own `DAG_RUN_*`. It gets no
variable of the host, such as `PATH` or `HOME`.

A secret that the DAG gives to a sandboxed step is in the sandbox while the step
runs. Every process in it can read the secret, and a program can store it on the
sandbox's disk. That is the author's choice. `dagu validate` does not refuse it.

Commands run as root in the sandbox, whatever user the image names, so that they
can install packages and write the working directory. That root has no right on
the host: there it is the Dagu user, or the user of the VM. It has the
capabilities of root in a container, which do not let it undo what keeps the
folders of each step from the others. Dagu tells CLIs that
refuse to work as root that they are in a sandbox. The entrypoint is ignored.
`registry_auths` gives the login for a private registry, and stays on the host.

### Agents

`harness.run` and `agent.run` run the agent's CLI in the sandbox.

- If the image has the CLI, the step uses that one.
- Otherwise Dagu downloads the Linux build that the vendor publishes, at the
  version that the adapter supports, and adds it to the sandbox read-only.
- A CLI with no such build must be in the image or installed in the sandbox. The
  step fails and says so.

A sandbox changes where the CLI of `agent.run` runs, not what the step grants
it (RFC 041): it gets no option to work without asking, and finds the folder in
which its system configures it empty, since the image and other steps decide
what is there.

Everything that an agent step can have on the host, it can have in a sandbox:
model connections, MCP servers, `ask_user`, chats, conversations, skills, and the
report of its token usage. Skills and conversations are files. Each attempt gets
copies of its own, at the paths where the CLI looks for them, and the sandbox keeps
none. The others need a way to Dagu.

#### The way to Dagu

On the host, Dagu serves each attempt of an agent on a port of `127.0.0.1` of its
own: the model relay, the MCP gateway with the tools of Dagu, and the receiver of
token usage. Each takes only a secret of that attempt. In a sandbox, the same
address leads to the same port:

```text
sandbox                                       host
agent --> 127.0.0.1:41873 --> init --> sandbox process --> 127.0.0.1:41873
                              listens while                relay of the attempt
                              the command runs             adds the key
```

- The adapter of a CLI needs no change, and a CLI that takes plain HTTP only from
  `127.0.0.1` works.
- Only the ports that Dagu names with a command are reachable, and only while it
  runs. They are not destinations of `network`: they work with an empty list, and
  `deny_network` does not name them. So `network` keeps one meaning, the places that
  the author lets the sandbox reach.
- The step hands its ports to the sandbox process with the command, and does not
  know how a connection travels. A sandbox on another machine than the step can
  carry it another way.
- Steps that share a sandbox share its loopback interface, so another step can
  reach the port. The secret keeps it out. A step that must not read that secret
  needs another sandbox.

#### The model

An agent reaches its model in the first of these ways that applies:

1. **A model connection** (Spec 093). The key stays on the host. It works in each
   sandbox and on each worker with nothing to set up there, and suits teams,
   fleets, and agents that read text from strangers.
2. **An API key** in the step's `secrets` or `env`.
3. **The CLI's own sign-in**, such as a subscription.

**A person signs in once for each host**, not for each sandbox. Dagu keeps a folder
for each CLI and namespace that holds only the credential of the CLI, which the CLI
itself writes. The commands of agent steps that use this CLI and neither of the
first two ways get the credential. A step that gives the CLI a token or another
provider of the model gets none either: the CLI would not use it, and its agent need
not reach the credential of a person. The CLI keeps its settings and the history of
its sessions in the sandbox, as with a key, so a setting that `setup` made applies,
and no agent sees the sessions of another. A `run` step does not get the credential,
though a program of the sandbox reaches it through the processes of a command that
has it. So a sandbox can be deleted without a new sign-in, and one without a name
can use it.

- The button **Sign in** in the UI, or `dagu sandbox sign-in claude` on the host,
  opens a sandbox made for it, with the CLI in it, and starts the sign-in of the
  CLI in the form that works there: one with a code, since the sandbox takes no
  connection from a browser. It needs the rights of a terminal.
- Dagu never reads the sign-in, copies it to another host, or takes one from the
  host's own CLI. A subscription is for the work of the person who holds it, and
  Anthropic, for one, [does not let](https://code.claude.com/docs/en/legal-and-compliance)
  other software collect or pass on its sign-in. So each host of a worker needs its
  own, and a team uses a connection.

Claude Code 2.1 and Codex 0.180 keep their credentials as follows, tested on Linux
with made-up credentials:

| CLI | Credential | How a command finds it | Renewal |
| --- | --- | --- | --- |
| Claude Code | `.credentials.json` | `CLAUDE_SECURESTORAGE_CONFIG_DIR` names its folder; `CLAUDE_CONFIG_DIR` stays the folder of the rest | Replaces the file in that folder |
| Codex | `auth.json` | A symbolic link at its place in `CODEX_HOME` leads to the file in the folder | Replaces the file that the link leads to, under `flock` of `auth.json.lock` beside it, and keeps the link |

- Claude Code knows `CLAUDE_SECURESTORAGE_CONFIG_DIR` from 2.1.144 on, and the
  vendor does not document it. An earlier version finds no credential, so the
  error of the step says to sign in again or to update the CLI of the image.
- Claude Code replaces a link at `.credentials.json` with a file, so a link does
  not work for it. Codex keeps the link, as
  `codex-rs/login/src/auth/storage_file.rs` of `rust-v0.180.0` says.
- Init makes the link of a command when the command starts, and removes it when
  the command ends, as it does the mount points of the command, so that no link
  stays in a named sandbox. A file at its place is a sign-in that a person made in
  the sandbox: Dagu leaves it, and Codex uses it.
- `flock` does not cross the VMs of a Mac, so two Codex steps in two VMs that renew
  at the same moment may make one of them fail.
- `claude auth login` shows a link, and takes the code that the page shows.
  `codex login --device-auth` shows a link and a code to enter there within 15
  minutes.
- The sandbox of a sign-in does not reach the credential as a step does. The CLI
  writes it in an empty folder, and Dagu moves it into the folder of the
  namespace once the sandbox is gone. `codex login` logs out before it signs in
  (`clear_existing_auth_before_login` in `codex-rs/cli/src/login.rs` of
  `rust-v0.180.0`): through a link, it would remove the link, write its file in
  the sandbox, and revoke the tokens of the credential that the steps use. So a
  sign-in that a person abandons leaves the credential of the namespace as it
  was.
- Gemini CLI keeps its settings and its credential in one folder, and Dagu knows
  no Linux build of it. A person signs it in with
  `dagu sandbox shell NAME -- gemini` in a named sandbox whose image has it.

### Network

Without `network`, a sandbox reaches the Internet, so `npm install`, `pip`, and
`git clone` work. Private addresses, such as `10.0.0.0/8` or `192.168.0.0/16`,
are refused.

With `network`, it reaches only what the list names. The default port is
443, and another port must be written. A listed name can resolve to a private
address. A wildcard, such as `*.github.io`, leads to public addresses only. An
empty list allows nothing.

```yaml
network:
  - registry.npmjs.org        # port 443
  - deb.debian.org:80
  - db.example.internal:5432
```

An author who wants a service of the host, such as a database for the tests, lists
its port as `host.internal:5432`. The name leads to the loopback interface of the
host, on listed ports only. The entry `"*"` stands for the Internet, so that a list
can have both.

But for `host.internal`, loopback, link-local, and unspecified addresses, every
address of the host, and the metadata addresses of clouds are always refused. Dagu
checks the address that it dials, each time.

```text
sandbox                                    host
program --> virtual interface --> init --> sandbox process
            registry.npmjs.org:443         allowed?
                                           |- yes: resolve and connect
                                           '- no: refuse and log
```

Init makes a virtual interface in the sandbox, and answers DNS itself with an
address that stands for the name. When a program connects to it, init asks the
host for the name and the port. A program needs no proxy setting, and any
protocol over TCP works. There is no UDP but name lookups, and no ICMP, and the
sandbox accepts no connection from outside. Init reaches the host over Unix
sockets that the host hands to it in gVisor, so that no other socket of the host
is reachable, and over vsock in the VM.

- The step's log names each refused host and port. When several steps share
  the sandbox, the line is in the log of each.
- With `network`, a refused name is not looked up. A wildcard entry lets the
  sandbox send data in the names below it.
- A list limits the names and ports, not what a program sends to them.

### What a sandbox is

| Host | Sandbox | Needs |
| --- | --- | --- |
| Linux, x86-64 or ARM64 | gVisor | Unprivileged user namespaces |
| macOS on Apple silicon | A Linux VM, with the Virtualization framework | Nothing to set up |

A Dagu in a container runs no sandbox, whatever the container allows.

Programs in a sandbox are Linux programs of the host's CPU architecture. A host
that cannot start a sandbox fails the step before its command runs, and names
the reason and the fix. It never runs the step on the host or in a container
instead.

**Linux.** gVisor is a kernel that runs as an ordinary program. It answers the
system calls of the step, so an attacker must break gVisor and then what
confines it. This is stronger than a container and weaker than a VM. It needs
no root and no `/dev/kvm`, so it also runs on servers that are themselves VMs.
A few Linux features are missing, and programs that use them fail in the
sandbox.

Where AppArmor restricts unprivileged user namespaces, as Ubuntu does since
23.10, a profile for `dagu` must allow them. No package adds it. Every program
that `dagu` runs, gVisor and also the command of a step on the host, stays
under that profile and can make user namespaces too, so the operator who turns
sandboxes on decides. `dagu sandbox check` prints the profile and the command
that loads it.

**macOS.** The VM has the image, a disk of its own, the shared folders, vsock,
a clock, and a source of random numbers, without which its kernel cannot seed
its own. It has no other device: no network card, no console, and no memory
balloon, since the framework's balloon cannot return memory that the guest
freed. Dagu builds the guest kernel from upstream Linux with only what the VM
and the programs of a sandbox need.

### Image

The host pulls the image from its registry, without a container daemon, over
HTTPS. Only a registry on the loopback interface may use HTTP. It takes the
Linux image of the host's CPU architecture, and the step fails if the reference
has none. Sandboxes of one digest share the unpacked image, which is read-only,
and each keeps what it writes for itself.

The host unpacks an image into one file in EROFS, a read-only file system of
Linux. Writing the file needs no root, so the file keeps the owner and mode of
each file of the image, and its links, hard links, and device files. gVisor
mounts the file as the root of a sandbox, with an overlay above it for what the
sandbox writes. The VM on a Mac mounts the same file as a disk. Extended
attributes, such as file capabilities, are not kept, because gVisor cannot read
a file that has them in EROFS.

A test with runsc release-20261223.0 pulled `postgres:17-alpine` and ran it
without root: PostgreSQL started as the image's `postgres` user. Linux mounted
the same file, and each file of the image had the owner, mode, and size that
Docker gives it. gVisor keeps the overlay in a host folder only when the flag
`--overlay2=root:dir=<folder>` names the folder and the sandbox shares a folder
with the host. Otherwise the sandbox fails to start. An overlay in memory needs
neither.

The other ways lose owners or need more:

- Unpacking into a folder without root makes every file the Dagu user's.
- Unpacking with mapped IDs needs subordinate IDs that root sets up.
- gVisor refuses ext4 and squashfs as its root.
- gVisor can load a tar of the files into its overlay, behind a flag, at every
  start.

An image is untrusted. The host checks each layer and the config against its
digest, applies the layers in memory so that no path or link of a layer leads
out of the image, bounds what a pull downloads, unpacks, and stores, and runs
no program of the image outside a sandbox. A registry that sends nothing for a
minute fails the pull; a slow download that still moves does not.

### Disk space

A host keeps images, the builds of CLIs that Dagu adds, and what each named
sandbox wrote. A failed run leaves nothing behind but its files on the host,
so the number of runs does not matter.

- A named sandbox holds what its author set up, which only the author can judge.
  Dagu deletes one by itself only when a person set `keep_unused`, which is off
  by default: then one that no step and no shell used for that long. Their
  number grows with the names that people use, not with runs.
- Images and builds of CLIs are caches. One that no sandbox used for 14 days is
  deleted.
- `max_disk` limits all of it together. Before Dagu adds an image, a build of a
  CLI, or a sandbox, it deletes unused images and builds, those unused the
  longest first, until the space in use is below the limit, and so again once
  an image or a build is there. If that is not enough, the step fails, and
  names the limit and the unused sandboxes of its namespace, the largest
  first, with the command that deletes one.
- One image downloads at a time on a host, so that the check before a download
  counts the images of the downloads before it. The turn lasts until the sandbox
  that needs the image is made, so that the next check does not take the image
  for unused. A download waits for the one before it, also of another namespace.
- A sandbox that a step uses is never deleted, nor a build of a CLI that a
  step or a shell uses.
- Dagu cleans up when a sandbox process starts or ends. There is no scan while
  sandboxes are not used.

A running sandbox can still grow to its own `disk`, so `max_disk` can be passed
until the next cleanup. A download can pass it by what it wrote, until the check
once it is there.

### Host settings

```yaml
# Dagu configuration. Every key is optional.
sandbox:
  max_memory: 16GiB     # of the sandboxes that run, together; half the host's
  max_cpus: 0           # of the sandboxes that run, together; 0 for no limit
  max_disk: 60GiB       # images, builds of CLIs, and sandboxes together
  keep_unused: 0        # 0 for never
  default_image: node:26
  default_cpus: 2
  default_memory: 4GiB
  default_disk: 20GiB
  deny_network: ["*.internal"]
```

Sandboxes differ in size, so a number of them is no measure of a host: the
limits count the memory and the CPUs that the running sandboxes hold. A step
whose sandbox does not fit stops idle sandboxes, those idle the longest first,
or waits in turn, so that small ones do not starve a large one. A sandbox that
alone is over a limit fails before its command, with the size, the limit, and
its key. `deny_network` wins over the DAG's list, and applies to the name and
to each address that it resolves to.

The defaults count only when Dagu makes a sandbox, and their `cpus` and
`memory` never pass the limits, so that a DAG without sizes runs on a laptop
and on a large server. Each key has a variable, and all but `deny_network` can
be set in the UI as well, for each host apart: a laptop and a large server
need different ones. The UI writes one small file in the folder of the
sandboxes of the host, which every Dagu process of the host reads, so a value
set there needs no restart.

### Workers

A step in a sandbox runs on the worker that runs its DAG-run. The working
directory follows the rules that workers have today. Each host has its own
sandbox of a name. The first use on another worker starts fresh, which costs
time and loses no result. `worker_selector` keeps a DAG on one worker.

A worker reports whether it can start a sandbox, and the coordinator sends a DAG
that uses `sandbox` only to one that can. If no matching worker can, the run
waits and shows the reason. The worker checks its host when it starts, and then
each minute only while the host cannot, so that a repair needs no restart. It
does not check on each poll, since a check hashes the sandbox programs, and on
Linux starts one. A worker knows no namespace of the server, so the coordinator
gives it the namespace of each run, whose ID its named sandboxes belong to.

### What Dagu ships

| Host | Files beside `dagu` |
| --- | --- |
| Linux | gVisor and init |
| macOS | A signed helper that starts VMs, the guest kernel, and a RAM disk with init and `mke2fs` |

gVisor adds tens of megabytes to a Linux package. macOS lets only a program with
the virtualization entitlement start a VM. The helper has it, so `dagu` needs
neither the entitlement nor cgo. macOS has no tool to format a Linux disk, so
init formats the disk of a new sandbox at its first start, with an `mke2fs`
that Dagu builds with the kernel.

The packages of Dagu for a host that runs sandboxes hold these files, in
`dagu-sandbox` beside `dagu`: the release archives, which the installer and
`dagu upgrade` install, Homebrew, the `.deb` and `.rpm` packages, and Dagu
Desktop on macOS. The container images, the npm package, Dagu Desktop on Linux,
and the command line tool that Dagu Desktop installs do not. `dagu` uses only the
versions of its own release, checks their digests before it runs them, and
never takes a `runsc` from `PATH`. A `dagu` binary that was installed or
upgraded alone lacks them. A sandboxed step then fails, and it and
`dagu sandbox check` say how to get them, in the words of the install.
`dagu upgrade` replaces nothing unless the new `dagu` runs from the folder of
the old one and reports its release. An upgrade puts the new programs in place
before the new `dagu`, so an interrupted one leaves a `dagu` that refuses them
instead of running them. A sandbox that runs keeps the programs of its release
until it stops: on Linux, its owner runs a copy of them in the data directory,
which no upgrade replaces or removes, and on a Mac, a VM starts with the files
that its owner checked, or not at all. A Dagu process
whose `dagu` an upgrade replaced opens no sandbox, and its error says to
restart Dagu. Each release offers the source code of the guest kernel and
`mke2fs` beside its archives, as their license asks. Dagu releases an update
when gVisor or the guest kernel fixes a flaw that a step can use.

### CLI and UI

```sh
dagu sandbox check          # what this host can run, and how to fix the rest
dagu sandbox ls             # sandboxes, their images, sizes, and last use
dagu sandbox sign-in claude # sign Claude Code in, once for this host
dagu sandbox shell dev      # a shell in it, to look around or install a tool
dagu sandbox stop dev       # stop it and keep its files
dagu sandbox rm dev         # delete it; the next use makes it again
```

`shell` makes the sandbox if there is none. The commands need the rights of the Dagu
user on that host.

Most people use Dagu in a browser, often on a remote server. So the UI has a page
Sandboxes with the same list and actions, and a page for each sandbox with its
terminal, built on Dagu's web terminal and its rules: for administrators under
built-in authentication, with its limit on sessions and its audit log. It needs no
setting. `terminal.enabled`, off by default, turns on a shell on the host of the
server, with the rights of Dagu; a shell in a sandbox is apart from the host, and a
person should not have to turn on the first to use the second. A person makes a
sandbox in the UI as `shell` does, and its terminal opens at once; a visit or a
link opens none. The details of a step show its sandbox, the image digest, the
refused destinations, and the limits that it reached. Around an agent step, the UI
leaves nothing to look up:

- **Before a run**, it says which agent has no connection, key, or sign-in on the
  host of the run, where the server can tell, as for a run on its own host, with
  the buttons to sign in and to choose a connection. It does not stop the run,
  since it cannot tell whether a sign-in still works.
- **A new agent step** starts in a sandbox named after its workflow, where a host
  can run one. On the host, a CLI that asks before it acts skips each such action,
  so a first agent step does little there. The editor writes the field in the
  YAML. A step without the field still runs on the host, and no DAG changes.
  Only a `harness.run` step starts in one, since its CLI works without asking
  there; a new `agent.run` step grants its agent nothing, so a sandbox would add
  the download of an image and no protection, and its author adds one with the
  key.
- **While it works**, the step shows what the agent says and runs, and how far a
  download is. A step on the host shows the same.
- **A refused destination** has a button that adds the entry that allows it to
  `network` in the YAML: `host.internal` with the port for the host itself,
  and none for an address that no entry allows, such as a cloud metadata one.
- **After a failed sign-in**, one button signs in and retries the step.
- **A diff** that a step saves as an artifact is shown as one. Dagu makes none
  itself.


A worker has the sandboxes of its own host, which the server cannot read, and
a worker only connects out. So the UI reaches them through the coordinator, as
it reaches the screen that a worker shares: a request of the server waits at
each coordinator, the next heartbeat of the worker names the coordinator that
holds it, and the worker opens a stream to that coordinator, which joins it to
the request. Through that stream the worker lists, checks, stops, or deletes
sandboxes, or runs a shell with its input, output, size, and signals. Each hop
bounds what it holds: the input of a shell flows within a credit that the
worker gives, and the output as fast as the browser reads it. Only the server
may make a request, and a worker answers only those to the host that its
heartbeats report, which the coordinator trusts as it trusts the rest of a
heartbeat. A worker that waits for its runs before it stops answers until it
stops. A host is named by an ID that Dagu writes in its folder of sandboxes, so
that workers that share the folder are one host, and a link to a sandbox
outlives a restart of its worker. The namespaces and the rights are those of
the server. A request that the worker did not take did nothing; one whose
answer was lost may have been done, so the UI reads the sandboxes again instead
of repeating it.

The UI does not edit sandboxes, since the DAG describes them, and draws no live
graphs of their use. The pages read the folder of each named sandbox when they
open, when the reader asks again, and after a terminal, a stop, or a deletion, and
do not poll. Their sizes come from what the last save or cleanup measured. The
commands and the API use the same package.

The owner of a sandbox writes in its folder whether the sandbox runs and which
steps use it. The list trusts that file only while the owner holds its lock, so
that a killed owner leaves a stopped sandbox, and it starts no owner. A stop or a
deletion asks the owner, which refuses while a step or a shell uses the sandbox or
waits for it. The owner decides in the order of its requests, so a step that asks
at the same moment either keeps the sandbox or comes after the deletion and makes
a new one. A deletion of a sandbox without an owner holds the locks that a starting
owner takes, and moves the folder out of the named ones at once before it removes
the files. A process that waited for a lock then finds that the folder moved and
makes a new one, and a removal that stops halfway leaves no part of a sandbox in
its place.

## What it does not protect

- **The Internet.** Without `network`, an agent can send the working directory, and
  the variables and secrets of its step, to any public address. Give a step only
  the secrets that it needs.
- **The working directory.** An agent can change or delete every file in it,
  and `.git` too. Commit or push what must not be lost.
- **What the host does with the results.** An agent can write a script, a
  `Makefile`, or a git hook in the working directory. A host step that runs it
  runs it with the host's rights. Run such steps in the sandbox too. The same
  holds for `.env`: Dagu loads it from the working directory when a run starts,
  so an agent that writes it sets variables, such as `PATH`, for the host steps
  of the next run.
- **What the working directory holds.** The agent can read `.env` there, and
  can send it to the Internet. Keep secrets outside the directory, or use
  `network` to limit where it can go.
- **Steps that share a sandbox.** One can read and change what another left
  there. An agent that reads text from strangers should not share a name with work
  that must stay private.
- **The sign-in of a CLI.** An agent that uses it can read it, and can send it to
  the Internet. A model connection has nothing to read.
- **The repository of a worktree.** An agent in one worktree can change the
  branches, the hooks, and the configuration that all of them share, as it can in an
  ordinary repository.
- **A shared folder that a person moves.** Dagu knows the folders that it
  shared by their place on the host. One that a person moves can leave the
  list, and a link that a sandbox made in it is then followed. The same holds
  for a folder on a disk that is mounted again at another path, or that another
  disk replaced for a time.
- **A copy of a link.** A link that a sandbox made is an ordinary link once
  something on the host copies it, as `cp -a` or `git clone` does, to a folder
  that Dagu did not share. Dagu follows it there. The list of shared folders is
  also that of one data directory: a Dagu with another one does not know it.
- **Flaws in the sandbox.** A bug in gVisor, in the VM software, or in the CPU
  can break the boundary.

## Failure behavior

| Event | Result |
| --- | --- |
| The host cannot start a sandbox | The step fails before its command runs, with the reason and the fix |
| The image cannot be pulled | The step fails. An image that the host already has needs no registry |
| A destination is refused | The program's connection closes, and the step's log names it |
| The sandbox runs out of disk | The command fails as on a full disk, and the log names the limit |
| The sandbox dies | Every step in it fails and follows its own `retry_policy`. The next step starts it again, as [Keeping the disk](#life-of-a-named-sandbox) says: a VM as after a power loss, gVisor as last saved. Its log says so |
| What a sandbox saved is damaged | When Dagu finds it before the start, it starts the sandbox fresh from its image, and the log says so. Damage that only the start finds fails the step, and the files stay for a later start |
| `setup` fails | The step fails with its output, before its command runs. The next step runs it again |
| An agent has no connection, key, or sign-in | The step fails, and the error and the UI say how to sign in |
| The port of an attempt is taken in the sandbox | The step fails before its command runs, and names the port. A retry gets another one |
| A worktree and its repository do not name each other, or a sandbox can have written the file of the repository | The repository is not shared, and the log says why. Git fails as without it |
| A stop or a timeout of a step | The processes of that step end after the usual grace period. The sandbox and its other steps go on |
| The host restarts | Sandboxes are stopped. One that is killed instead comes back as [Keeping the disk](#life-of-a-named-sandbox) says: a VM as after a power loss, gVisor as last saved |

## Performance

- **DAGs without `sandbox`.** No cost.
- **Per command.** One look through the folders of the working directory for
  excluded ones, which reads the names in each folder, and a `package.json` only
  where no `node_modules` is beside it. Nothing else grows with the size of the
  working directory.
- **The way to Dagu.** A listener in the sandbox for each port of an attempt, which
  ends with its command. No polling.
- **In the sandbox.** Starting many processes and working on many small files
  is slower than on the host, several times in the worst case. In the
  prototype, an install or a test run on gVisor took up to twice as long.
  Excluded folders, such as `node_modules`, are faster than shared ones on a
  Mac.
- **Per sandbox.** One start after each idle time. On Linux, a save at each
  stop, and for a named sandbox one after half a minute of idle time, each of
  which grows with what was installed. The first use of an image also downloads
  and unpacks it, which can take minutes on a slow network.
- **Memory.** What the steps use, up to `memory` for each sandbox.
  `max_memory` bounds the total. A stopped sandbox holds none. On a Mac, a VM
  holds the most that its steps used until it stops, because it returns no
  memory that its guest freed. So an idle sandbox stops after one minute, and
  the next step starts it again in under a second.
- **Disk.** Bounded by `max_disk`, as [Disk space](#disk-space) states. It does
  not grow with the number of runs.
- **Stored per run.** The sandbox name and digest of each step, and the refused
  destinations, up to a fixed number.
- **The sandboxes of workers in the UI.** Nothing while nobody uses the pages:
  a heartbeat carries a few more bytes, and the server sends no request. Each
  read or action is one stream through one coordinator to one worker, and a
  terminal holds one while it is open. Before each, the server lists the
  workers, which has each coordinator read the stored heartbeat of each of
  its workers. The page Sandboxes lists them once for the hosts and once for
  each host of a worker, when it opens or is read again.
- **When it stops.** The sandbox process and its timers end with the sandbox.
- **Upgrade.** No index change and no migration.

## Compatibility

`sandbox` is a new key. An older binary must refuse a DAG that has it, not run
the step on the host. The coordinator never sends such a run to a worker that
does not report sandbox support. No existing DAG changes.

### Prototype

A [prototype](https://github.com/dagucloud/dagu/tree/prototype-rfc039-sandbox/prototype/sandbox)
ran on Apple silicon, on x86-64 Ubuntu 22.04 and 24.04, and in Docker on both. It
settled these points:

- gVisor runs without root and without KVM. In a container it also needs Docker's
  seccomp profile turned off, and AppArmor's where the host has it.
- One init and one virtual network serve gVisor and the VM. The network carries
  programs that have no proxy support, and refuses what is not allowed.
- Both share a folder with the host. The VM takes another one while it runs.
- Steps of several runs use one sandbox at once. What they install is there
  after it stopped.
- gVisor's saved files keep their owners, which packages such as PostgreSQL
  need.
- The CLIs of Claude Code and Codex start in both. In the VM, Codex fixed a
  small project through a model gateway, with a local model and with the key
  only on the host.
- Codex and Claude Code can start their own sign-in in the VM, with a code that
  a person enters in a browser or pastes.

gVisor saves its files when a sandbox stops and has them back at the next start,
with owners and deletions. Without root, limits on CPU and disk hold.

It did not test a completed sign-in, an agent's work in gVisor, a limit on memory
in gVisor, or network disks.

## Verification and acceptance criteria

- A sandboxed step cannot read a host file outside its working directory, a
  variable of the Dagu process, the control files of its sandbox, or the key of
  a model connection.
- A package that one DAG installs in a named sandbox is there for another DAG,
  also after the sandbox stopped, and its files have the same owners.
- Two steps of different DAGs and directories run in one sandbox at once, and
  the second does not disturb the first.
- A step changes, adds, and deletes files, and the host sees all three. The
  files belong to the Dagu user.
- On a Mac with macOS programs in `node_modules`, `npm ci` in the sandbox works
  and the host's folder is unchanged.
- Retrying a failed step does not run the steps before it.
- `npm install` works with no `network` key. The host, a private address, and
  `169.254.169.254` are refused, also through a name that resolves there.
- With `network`, an unlisted host and another port of a listed one are
  refused.
- Many failing runs do not grow the disk use of the host's sandboxes.
- With `max_disk` reached, a new image removes unused images and builds, and no
  sandbox.
- Two DAGs that use one name with different images do not change each other's
  sandbox.
- A person signs a CLI in from the browser, in a sandbox that no step used before,
  and a step then uses the sign-in.
- After `kill -9` of the sandbox process, no process of the sandbox is left and
  the next step works.
- A Linux host without `/dev/kvm` runs a sandboxed step. One that refuses
  unprivileged user namespaces fails it, and nothing of it ran on the host.
- With Dagu in a container, a sandboxed step fails, and nothing of it ran there.
- The example of this RFC runs with the same YAML on Linux and macOS.

- An agent step with a model connection works in a sandbox with `network: []`, and
  its token usage is in the run. No process of the sandbox can read the key.
- A command of another step, and one that starts after the agent ended, reach no
  model through its port.
- After one sign-in on a host, agent steps in two sandboxes use it, one of them
  without a name. A `run` step in the same sandbox does not find it.
- A worker that never ran a DAG with `setup` runs it with no step by a person.
- Two agents commit in two worktrees of one repository at once. With a `.git` file
  that names another folder of the host, that folder is not shared, nor with a
  `gitdir` file that a sandbox wrote.
- On a Mac, `npm install` in a package below the working directory leaves the
  host's `node_modules` of that package unchanged.

Conformance tests for macOS need Apple silicon runners.

## Alternatives considered

- **The whole DAG-run in a sandbox.** An earlier draft of this RFC. It also
  protected host steps from the agent's files, but every push or approval
  needed a second DAG, each file and host had to be listed, and nothing stayed
  for the next run.
- **Firecracker on Linux.** The second draft. A VM is a stronger boundary, and
  file work is faster in it. But it needs `/dev/kvm`, which many servers lack,
  and has no shared folders. It fits hosts that run code from strangers, and
  could come later as an option.
- **Copying the working directory in and out.** Needed with Firecracker, and
  tested. It is fast after the first copy. But there are then two copies of
  each file, changes appear only at the end of a step, and edits on both sides
  conflict.
- **gVisor on a Mac.** It runs on Linux only.
- **A new sandbox for every step or run.** Clean, but it installs everything
  again each time. A sandbox without a name still does this per run.
- **Containers.** `container` stays for authors who want one. It shares the
  host's kernel and needs Docker.
- **gVisor inside Dagu's container.** It works only with Docker's seccomp
  profile off, and AppArmor's where the host has it, for the server and every step in that container. The baseline Pod Security
  Standard of Kubernetes forbids that.
- **No network by default.** Safer for the files in the working directory, but
  the first `npm install` fails, and most authors would open everything.

- **A sign-in for each named sandbox.** A person signs in again
  for each name and after each deletion, a sandbox without a name cannot use a
  subscription, and every step in the sandbox can read the sign-in.
- **`host.internal` as the way to Dagu.** It needs no listener in the sandbox. But
  each adapter would need a second address, some CLIs refuse plain HTTP to it, and
  the ports would mix with those that an author lists.
- **Keys of any service added on the way out.** The host would open the TLS of each
  connection, with a certificate of its own in the sandbox. It would also keep a
  token for `git push` out of the sandbox. Programs with their own list of
  certificates fail, so it could come later as an option for one host at a time.
- **`setup` in the working directory.** It could install the packages of a project,
  but would not run again when they change, and its result would depend on which DAG
  came first.

## Consequences

- Dagu ships gVisor, a guest kernel, and a macOS helper, and must release fixes
  for each. Its packages grow by their size.
- The boundary is a VM on a Mac and gVisor on Linux. A program can work in one
  and fail in the other.
- A shared sandbox keeps state between runs, so a run can depend on what an
  earlier one installed. `dagu sandbox rm` shows whether it does.
- Agents use the network and the working directory freely unless the author
  limits them.

## Open questions

1. How gVisor's save of a file system, which its authors call experimental,
   holds up. The other way keeps what a sandbox writes in a host folder. It
   needs no save, but files there cannot have several owners, so some packages
   do not install.
2. How well Dagu can hold `memory` in gVisor without root. gVisor reports what a
   sandbox uses but does not limit it, so Dagu must watch it and act.
3. Whether `exclude` needs more defaults, such as `target` or `vendor`.
4. How often the guest kernel for macOS is rebuilt. Dagu builds it from a
   pinned release of a long-term line of Linux, with the configuration in
   `internal/sandbox/vm/kernel`. A fix of that line that a step could use
   needs a new release of Dagu.