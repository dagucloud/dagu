# RFC 039: Sandboxed Steps

- **Status:** Proposed
- **Date:** 2026-12-23
- **Builds on:** Spec 067 (`harness.run`), Spec 091 (`agent.run`), Spec 094
  (model gateway), and Spec 105 (egress proxy)
- **Affected areas:** `spec` and `ir` (the key `sandbox`), `runtime` (steps in
  a VM), `sandbox` (new: VM processes, VM drivers, guest init, images, file
  copies), `service/worker` and `service/coordinator` (routing), `cmn/config`
  (host limits), `cmd` (`dagu sandbox`), `api/v1`, `ui`, `desktop` (macOS
  helper), `specs`, `conformance`, and `docs`

## Summary

Let a step run inside a virtual machine, and let steps and DAGs share one.

```yaml
steps:
  - id: fix
    sandbox: { name: dev, image: node:22 }
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
```

The agent works on the files of the step's working directory, as it does
without a sandbox. It cannot touch the rest of the machine. The VM named `dev`
keeps its disk, so the next step, run, or DAG that names it finds its tools and
caches in place.

The author decides which steps run in a VM and which VM they share. Dagu does
the rest: it starts the VM, copies files in and out, stops the VM when it is
idle, and deletes it when nobody has used it for a while.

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
2. **Adding the key is enough.** A step that works on the host works in a
   sandbox with the same files, and needs no list of them.
3. **Reuse is the point of a name.** What a step installs stays for the next.
4. **A sandbox is a cache.** Results live in the working directory on the host.
   Dagu can rebuild a sandbox at any time that no step uses it.
5. **Fail closed.** Dagu never runs a sandboxed step outside a VM.

## Goals

1. An agent runs with full freedom inside a VM, and cannot reach the host
   beyond the files of its working directory.
2. Steps and DAGs share a VM by name.
3. A sandbox works on Linux and on a Mac with no Docker.
4. An unattended host does not fill up.

## Non-goals

- Protecting a step on the host from files that a sandboxed step wrote.
- Separating the steps that share a VM from each other.
- macOS or Windows guests, GPUs, and VMs inside a sandbox.
- Windows hosts. A Windows server can send the DAG to a worker.
- Isolation with containers. The key `container` does that.

## Guarantees

- **G1.** A process of a sandboxed step runs in a VM with its own kernel.
- **G2.** It sees no file of the host except copies of the step's working
  directory and of the files that Dagu passes to the step.
- **G3.** It gets only the environment that the DAG gives the step, and nothing
  of the host's own. A key of a model connection stays on the host.
- **G4.** The VM has no network device. Every connection goes through Dagu,
  which refuses the host itself and cloud metadata addresses.
- **G5.** What the VM sends back changes no host file outside the working
  directory and the step's own folders.

## Example

```yaml
# fix-and-push.yaml
type: chain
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
    run: |
      git commit -am "Fix the failing tests"
      git push
```

- `fix` and `test` run in the VM `dev`. `test` sees the files that `fix`
  changed.
- `push` runs on the host, with the host's git credentials, which the VM never
  has.
- If `test` fails, retrying it does not run the agent again. The changed files
  are in `~/src/shop`, as after any step.
- Another DAG that names `dev` uses the same VM.

A sandbox for the whole DAG, with one step left out:

```yaml
sandbox: { name: dev, image: node:22 }
steps:
  - id: test
    run: npm test
  - id: push
    sandbox: false
    run: git push
```

## Design

### Overview

```text
 host                                             VM "dev"
 ───────────────────────────────────              ─────────────────────
 DAG-run A ─ step fix  ─┐                         init
 DAG-run A ─ step test ─┼─▶ sandbox process ─────▶ ├─ command of fix
 DAG-run B ─ step lint ─┘     │         vsock      ├─ command of lint
                              │                    └─ virtual network
                              ├─ files in and out
                              ├─ connections to the Internet
                              └─ model relay of each step
```

Dagu's runner stays on the host. Only the command of the step runs in the VM.
Scheduling, retries, approvals, child DAGs, logs, and outputs therefore work
as for any step.

The first step that needs a VM starts a **sandbox process** for it. The
process owns the VM, and later steps on that host connect to it. It ends with
the VM. Dagu has no new service to run. When a run's process dies, its
connection closes and the VM ends the commands of that run. When the sandbox
process dies, the VM ends with it.

### The key `sandbox`

`sandbox` is valid on a step and at the root of a DAG, as `container` is.

| Form | Meaning |
| --- | --- |
| An object | The sandbox to use, with the keys below |
| A name | The sandbox of that name, which another place in the same document describes with an object |
| `false` | On a step only: run on the host although the root has `sandbox` |

| Key | Required | Meaning |
| --- | --- | --- |
| `image` | Yes | An OCI image reference: the VM's file system |
| `name` | No | The VM to share |
| `exclude` | No | Paths of the working directory that are not copied. The default is `[node_modules, .venv]` |
| `network` | No | The only destinations that the VM can reach. Without it, the Internet |
| `cpus`, `memory`, `disk` | No | Size of the VM. The defaults are 2, `4GiB`, and `20GiB` |

The root key is the default of the steps that can run in a VM: commands,
scripts, `harness.run`, and `agent.run`, in lifecycle handlers too. Other
steps, such as `http.request` or `dag.run`, run on the host as before, and
`sandbox` on one of them is an error. So is `sandbox` with `container` on the
same step or root. Preconditions and command substitution run on the host. A
child DAG does not inherit the sandbox of its caller.

Every document that uses a name describes it, so a DAG still runs from its
YAML alone. One document cannot describe a name twice in different ways.

### Which VM a step gets

- **With a name**, the VM of that name on the host that runs the step. All
  DAGs of a namespace share its names.
- **Without a name**, a VM of the DAG-run. Its steps with the same settings
  share it, and it is deleted when the run ends.

Many steps, also of different runs and DAGs, can run in one VM at once. They
share its files, its processes, and its memory. An author who wants them apart
gives them different names.

A VM runs with one set of settings at a time. When a step asks for a name with
other settings, it starts after the steps in that VM have ended:

- **Another `network` or size.** The VM restarts with the same disk.
- **Another `image`.** The VM is rebuilt from that image, and the step's log
  says so. DAGs that use different images should use different names.

A tag that moves in the registry does not rebuild a VM. `dagu sandbox rm` does,
at the next use.

### Life of a named VM

| State | When | Uses |
| --- | --- | --- |
| Running | A step uses it, and a few minutes longer | Memory and disk |
| Stopped | It is idle | Disk |
| Deleted | It was not used for `keep_unused`, space is short, or a person deletes it | Nothing |

After an upgrade of Dagu, a running VM ends when its steps have, and starts
again with the new version.

A stop keeps the disk, not the processes. Starting it again takes under a
second in the [prototype](#prototype). When a step ends, Dagu ends its
processes as on the host. A process that detached itself lives until the VM
stops.

### Files

The working directory has the same path in the VM as on the host.

1. Before the step, Dagu copies in what changed on the host: new, changed, and
   deleted files.
2. After the step, whether it succeeded or not, Dagu copies back what changed
   in the VM.

Dagu remembers what both sides last agreed on, and copies only what differs
from it. So a second step on a large repository is fast, and a step that starts
does not undo the work of another that still runs in the same directory. When
no step runs and both sides differ, the host wins.

A file counts as unchanged when its size, its time, and its mode are the same.
Retries, artifacts, and later steps see the files on the host, as today.

- **Excluded paths** stay as they are on each side. The defaults hold programs
  built for one system, so a Mac and its Linux VM each keep their own, and the
  VM's `node_modules` is still there for the next run.
- **A file that changed on both sides** during the step is not overwritten.
  The host's file stays, the VM's version becomes an artifact, and the step
  fails and names it.
- **Links** are copied as links. One that points outside the working directory
  is not copied back, and the log names it. Devices and sockets are never
  copied.
- **Size.** A working directory over `max_copy` fails the step before it starts,
  and the message names the largest folders. This stops a step whose working
  directory is a home folder.

The host writes the files that come back without following a link, and never
mounts the VM's disk. The step's own folders, such as its artifact folder, and
its output file are copied in the same way.

Without `working_dir`, the step uses the working directory that Dagu gives it
today, and the same rules hold.

### Environment, secrets, and users

A step gets the image's environment, then the variables that the DAG gives it,
such as `env`, `secrets`, params, and Dagu's own `DAG_RUN_*`. It gets no
variable of the host, such as `PATH` or `HOME`.

A secret that the DAG gives to a sandboxed step is in the VM while the step
runs. Every process in the VM can read it, and a program can store it on the
VM's disk. That is the author's choice. `dagu validate` does not refuse it.

Commands run as the image's user. The entrypoint is ignored. `registry_auths`
gives the login for a private registry, and stays on the host.

### Agents

`harness.run` and `agent.run` run the agent's CLI in the VM.

- If the image has the CLI, the step uses that one.
- Otherwise Dagu downloads the Linux build that the vendor publishes, at the
  version that the adapter supports, and adds it to the VM read-only.
- A CLI with no such build must be in the image or installed in the VM. The
  step fails and says so.

An agent reaches its model in one of these ways:

- **A model connection** (Spec 093). The key stays on the host. The step's
  model relay is reachable in the VM, only with the secret of that attempt.
- **An API key** in the step's `secrets` or `env`.
- **The CLI's own sign-in**, for a `harness.run` step in a named VM. A person
  opens `dagu sandbox shell dev` and signs in once. The sign-in stays on the
  VM's disk, and every step in that VM can read it. Dagu never copies the
  host's sign-in into a VM.

MCP servers and the tools that Dagu serves to an agent use the same way as the
relay.

### Network

Without `network`, a VM reaches the Internet, so `npm install`, `pip`, and
`git clone` work. Private addresses, such as `10.0.0.0/8` or `192.168.0.0/16`,
are refused.

With `network`, the VM reaches only what the list names. The default port is
443, and another port must be written. A listed name can resolve to a private
address. The rules for exact and wildcard entries are those of Spec 105. An
empty list allows nothing.

```yaml
network:
  - registry.npmjs.org        # port 443
  - deb.debian.org:80
  - db.example.internal:5432
```

Loopback, link-local, and unspecified addresses, every address of the host,
and the metadata addresses of clouds are always refused. Dagu checks the
address that it dials, each time.

```text
VM                                         host
program ─▶ virtual interface ─▶ init ── vsock ──▶ sandbox process
           registry.npmjs.org:443                 allowed?
                                                  ├─ yes: resolve and connect
                                                  └─ no: refuse and log
```

Init makes a virtual interface in the VM, and answers DNS itself with an
address that stands for the name. When a program connects to it, init asks the
host for the name and the port. A program needs no proxy setting, and any
protocol over TCP works. There is no UDP and no ICMP, and the VM accepts no
connection from outside.

- The step's log names each refused host and port. When several steps share
  the VM, the line is in the log of each.
- With `network`, a refused name is not looked up. A wildcard entry lets the
  VM send data in the names below it.
- A list limits the names and ports, not what a program sends to them.

### The VM

| Host | VM | Needs |
| --- | --- | --- |
| Linux, x86-64 or ARM64 | Firecracker on KVM | Access to `/dev/kvm` |
| macOS on Apple silicon | Virtualization framework | Nothing to set up |

Each VM runs Linux of the host's CPU architecture. It has disks and vsock, and
no other device that Dagu can leave out.

A host that cannot start a VM fails the step before its command runs, and names
the reason and the fix. It never runs the step on the host or in a container
instead.

**Linux.** The Firecracker process is confined too: its own user, mount, PID,
IPC, and network namespaces, a root folder with only its files, no capability,
and its seccomp filter. Dagu sets this up without root. An administrator does
one or two things, once:

- The Dagu user can open `/dev/kvm`, usually as a member of the group `kvm`.
- Where AppArmor restricts unprivileged user namespaces, as on Ubuntu 24.04, a
  profile allows them for Dagu's launcher. A package that installs as root
  adds the profile. After any other install, `dagu sandbox check` prints it
  and the command that loads it.

A cloud VM works only if the provider offers nested virtualization.

**Dagu in a container.** Dagu's image can run VMs when it gets the device and
its group, with no privileged mode and no added capability:

```sh
docker run --device /dev/kvm \
  --user 1000:1000 --group-add "$(stat -c %g /dev/kvm)" \
  ghcr.io/dagucloud/dagu:latest
```

The entrypoint of the image drops `--group-add` when it starts as root, so
`--user` is needed. It turns off `PUID`, `PGID`, `/etc/custom-init.d`, and the
change of the data folder's owner. A host that needs those, and does not use
`docker.sock`, can set `DOCKER_GID` to the group of `/dev/kvm` instead. The
entrypoint does not change, because keeping the groups would give every
existing deployment rights that its steps do not have today.

Docker's default profiles refuse the namespaces above. There Firecracker runs
with only its seccomp filter, inside Dagu's container. The step still has a VM
with its own kernel. An attacker who also breaks Firecracker lands beside
Dagu, with its files. `dagu sandbox check` says so. Outside a container, Dagu
never starts Firecracker without its namespaces.

Docker Desktop for Mac has no `/dev/kvm`. On a Mac, Dagu must run outside
Docker.

### Image

The host pulls the image from its registry, without a container daemon, and
turns its layers into a read-only disk. It takes the Linux image of the host's
CPU architecture, and the step fails if the reference has none. VMs of one
digest share that disk, and each writes to a disk of its own.

An image is untrusted. The host checks each layer against its digest, resolves
every path and link of a layer inside the image only, and runs no program of
the image.

### Disk space

A host keeps images, and one disk for each named VM. A failed run leaves
nothing behind but its files on the host, so the number of runs does not
matter.

- A VM that no step used for `keep_unused` is deleted, and so is an image that
  no VM uses for that long.
- `max_disk` limits all of it together. Before Dagu adds an image or a VM that
  would pass it, it deletes unused images and then stopped VMs, those unused
  the longest first. If that is not enough, the step fails and names the limit.
- A VM that a step uses is never deleted.
- Dagu cleans up when a sandbox process starts or ends. There is no scan while
  sandboxes are not used.

A disk takes only the space that was written to it. A running VM can still grow
to its own `disk`, so `max_disk` can be passed until the next cleanup.

### Host limits

```yaml
# Dagu configuration. Every key is optional.
sandbox:
  max_running: 4        # VMs at once on this host
  max_memory: 8GiB      # for one VM
  max_disk: 60GiB       # images and VMs together
  max_copy: 2GiB        # one working directory
  keep_unused: 14d
  deny_network: ["*.internal"]
```

A step that asks for more memory than `max_memory` fails, with the key and the
limit. `deny_network` wins over the DAG's list, and applies to the name and to
each address that it resolves to. When `max_running` VMs run, a step that needs
another stops an idle one, or waits.

### Workers

A step in a sandbox runs on the worker that runs its DAG-run. The working
directory follows the rules that workers have today. Each host has its own VM
of a name. The first use on another worker starts fresh, which costs time and
loses no result. `worker_selector` keeps a DAG on one worker.

A worker reports whether it can start a VM, and the coordinator sends a DAG
that uses `sandbox` only to one that can. If no matching worker can, the run
waits and shows the reason.

### What Dagu ships

| Host | Files beside `dagu` |
| --- | --- |
| Linux | Firecracker, the launcher that confines it, the guest kernel, and init |
| macOS | A signed helper that starts VMs, the guest kernel, init, and an empty disk |

macOS lets only a program with the virtualization entitlement start a VM. The
helper has it, so `dagu` needs neither the entitlement nor cgo. macOS also has
no tool to format a Linux disk, so Dagu ships an empty one, which is small.

Every package of Dagu holds these files: the installer, Homebrew, the container
image, and Dagu Desktop. `dagu` uses only the versions of its own release,
checks their digests before it runs them, and never takes a Firecracker from
`PATH`. A `dagu` binary that was installed or upgraded alone lacks them. A
sandboxed step then fails, and `dagu sandbox check` says how to get them. Dagu
releases an update when Firecracker or the kernel fixes a flaw that a guest can
use.

### CLI and UI

```sh
dagu sandbox check          # what this host can run, and how to fix the rest
dagu sandbox ls             # VMs, their images, sizes, and last use
dagu sandbox shell dev      # a shell in the VM, to look around or sign in
dagu sandbox rm dev         # delete the VM; the next use rebuilds it
```

`shell` works on a VM that exists, and needs the rights of the Dagu user on
that host. The page of a step shows the name of its sandbox, the image digest,
the files that came back, and the refused destinations.

## What it does not protect

- **What the host does with the results.** An agent can write a script, a
  `Makefile`, or a git hook in the working directory. A host step that runs it
  runs it with the host's rights. Run such steps in the sandbox too.
- **Steps that share a VM.** One can read and change what another left there,
  a sign-in included. An agent that reads text from strangers should not share
  a name with work that must stay private.
- **Files in the working directory.** The agent can read them, `.env`
  included, and can send them to the Internet. Use `exclude` to keep a file
  out, or `network` to limit where it can go.
- **Flaws below the VM.** A bug in the hypervisor or the CPU can break the
  boundary.

## Failure behavior

| Event | Result |
| --- | --- |
| The host cannot start a VM | The step fails before its command runs, with the reason and the fix |
| The image cannot be pulled | The step fails. An image that the host already has needs no registry |
| The working directory is over `max_copy` | The step fails before its command runs, and names the largest folders |
| A file changed on both sides | The host's file stays, the VM's becomes an artifact, and the step fails |
| A destination is refused | The program's connection closes, and the step's log names it |
| The VM runs out of disk | The command fails as on a full disk, and the log names the limit |
| The VM dies | Every step in it fails and follows its own `retry_policy`. The next step starts the VM again |
| A VM's disk is damaged | Dagu deletes it and starts a new one, and the log says so |
| A stop or a timeout of a step | The processes of that step end after the usual grace period. The VM and its other steps go on |
| The Dagu host restarts | VMs are stopped. Their disks stay |

## Performance

- **DAGs without `sandbox`.** No cost.
- **Per step.** A check of the working directory on both sides, which grows
  with its number of files, and the copy of what changed.
- **Per VM.** One start after each idle time. The first use of an image also
  downloads and converts it, which can take minutes on a slow network.
- **Memory.** Up to `memory` for each running VM. `max_running` bounds the
  total. A stopped VM holds none.
- **Disk.** Bounded by `max_disk`, as [Disk space](#disk-space) states. It does
  not grow with the number of runs.
- **Stored per run.** The sandbox name and digest of each step, and the refused
  destinations, up to a fixed number.
- **When it stops.** The sandbox process and its timers end with the VM.
- **Upgrade.** No index change and no migration.

## Compatibility and rollout

`sandbox` is a new key. An older binary must refuse a DAG that has it, not run
the step on the host. The coordinator never sends such a run to a worker that
does not report sandbox support. No existing DAG changes.

Phases:

1. Commands, scripts, and `harness.run`, on Linux and on macOS, with names,
   file copies, the network, and the disk limits. An agent uses an API key or
   its own sign-in.
2. Model connections, `agent.run`, and MCP servers.
3. Workers.
4. Sandboxes in the UI.

No release accepts the key before phase 1 is complete.

### Prototype

A [prototype](https://github.com/dagucloud/dagu/tree/prototype-rfc039-sandbox/prototype/sandbox)
ran one command in a new VM, on Apple silicon and on x86-64 Ubuntu 22.04 and
24.04. It settled these points:

- Firecracker runs confined without root, and in Dagu's own image.
- Go code converts large images without root, at the first use of each digest.
- The CLIs of Claude Code, Codex, and Gemini start on Debian and on Alpine
  images.
- The virtual network carries programs that have no proxy support, and refuses
  what is not allowed.
- On macOS, Codex fixed a small project in the VM through a model gateway, with
  a local model and with the key only on the host.

- Copying only differences costs a step well under a second in a repository of
  70,000 files, on macOS and on Linux. The first copy takes seconds.
- Steps of several directories, and of the same one, run in one VM at once. What
  a step installs is there after the VM stopped or was killed.
- Codex and Claude Code can start their own sign-in in a VM, with a code that a
  person enters in a browser or pastes.

It did not test a completed sign-in, slow or network disks, or images whose
user is not root.

## Verification and acceptance criteria

- A sandboxed step cannot read a host file outside its working directory, a
  variable of the Dagu process, or the key of a model connection.
- A tool that one DAG installs in a named VM is there for another DAG, also
  after the VM stopped.
- Two steps of different DAGs run in one VM at the same time.
- A step changes, adds, and deletes files, and the next step on the host sees
  all three. A failed step's changes come back too.
- A file that a person edits on the host during the step is not lost.
- A VM that sends a path with `..`, or a link and then a file below it, changes
  nothing outside the working directory.
- On a Mac with macOS programs in `node_modules`, `npm ci` in the VM works and
  the host's folder is unchanged.
- Retrying a failed step does not run the steps before it.
- `npm install` works with no `network` key. The host, a private address, and
  `169.254.169.254` are refused, also through a name that resolves there.
- With `network`, an unlisted host and another port of a listed one are
  refused.
- Many failing runs do not grow the disk use of the host's sandboxes.
- A step that starts in the directory of a running one does not undo its work.
- With `max_disk` reached, a new image removes unused ones and no VM in use.
- After `kill -9` of the sandbox process, its VM is gone and the next step
  works.
- A host without `/dev/kvm`, or one that refuses unprivileged user namespaces
  outside a container, fails the step, and nothing of it ran on the host.
- The example of this RFC runs with the same YAML on Linux and macOS.

Conformance tests need runners with `/dev/kvm`, and Apple silicon runners for
macOS.

## Alternatives considered

- **The whole DAG-run in a VM.** The earlier draft of this RFC. It also
  protected host steps from the agent's files, but every push or approval
  needed a second DAG, each file and host had to be listed, and nothing stayed
  for the next run. It needed Dagu's runner in the VM and a protocol for status,
  child DAGs, and approvals. An author gets the same boundary by keeping the
  steps that run the agent's code in the sandbox.
- **A new VM for every step or run.** Clean, but it installs everything again
  each time. A sandbox without a name still does this per run.
- **Keeping the disk of each failed run for a retry.** The disks add up with
  the number of failures. The files on the host already make a retry work.
- **Containers.** `container` stays for authors who want one. It shares the
  host's kernel and needs Docker.
- **A shared folder instead of copies.** No copy time, but the two hosts differ:
  Firecracker has no shared folders. The macOS programs in a project would also
  reach the Linux VM.
- **No network by default.** Safer for the files in the working directory, but
  the first `npm install` fails, and most authors would open everything.
- **gVisor.** No KVM needed, but slow for file-heavy work, and Linux only.
- **libkrun.** One library for Linux and macOS. Its security model treats the
  guest and the VM process as one, so Dagu would have to confine that process
  itself.

## Consequences

- Dagu ships a guest kernel, Firecracker, and a macOS helper, and must release
  fixes for each. Its packages grow by their size.
- A shared VM keeps state between runs, so a run can depend on what an earlier
  one installed. `dagu sandbox rm` shows whether it does.
- Agents use the network and the working directory freely unless the author
  limits them.

## Open questions

1. How long the comparison of a working directory takes on a slow or a network
   disk.
2. Whether a sign-in in a VM keeps working over time, and whether vendors' terms
   allow it.
3. Whether agent CLIs that refuse to skip permissions as root need another user
   in images whose user is root.
4. Whether `exclude` needs more defaults, such as `target` or `vendor`.
5. How the guest kernel is configured and how often it is rebuilt. The kernel of
   Kata Containers has what both hosts need. The one that Firecracker tests
   with lacks the virtual interface.
