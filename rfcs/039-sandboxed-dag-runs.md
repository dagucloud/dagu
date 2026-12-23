# RFC 039: Sandboxed DAG Runs

- **Status:** Proposed
- **Date:** 2026-12-23
- **Builds on:** Spec 019 (sub-DAG working directory), Spec 091
  (`agent.run`), Spec 094 (model gateway), Spec 095 (MCP servers), Spec 103
  (step secrets), and Spec 105 (egress proxy)
- **Affected areas:** `spec` and `ir` (the root key `sandbox`), `runtime`
  (sandboxed runs), `sandbox` (new: supervisor, VM drivers, guest init,
  images), `service/worker` and `service/coordinator` (routing), `cmn/config`
  (host limits), `cmd` (`dagu sandbox`), `api/v1`, `ui`, `desktop` (macOS
  helper), `specs`, `conformance`, and `docs`

## Summary

Let a DAG run inside a virtual machine that exists only for that run.

A DAG with the root key `sandbox` runs whole in one VM: the agent, the tests
of what the agent wrote, and every other step. The VM gets its params and
the files that the DAG lists. It has no secret, no host folder, and no
network device. It gives back its status, its outputs, and the files that
the DAG lists.

Work that needs authority, such as a push or a deployment, stays in a DAG
outside the VM. Dagu runs it there with its own secrets, approvals, and
records.

The YAML is all that an author writes. It needs no setup on a server.

## Problem statement

An agent cannot be trusted. A prompt, a repository file, a web page, or a
tool result can take control of it (Spec 094, Trust). Today its process runs
as the Dagu user and can read what that user can read (Spec 103, Limits).

Isolating the agent's process alone does not fix this. Consider three steps:

1. An agent changes a repository.
2. `npm test` checks the change.
3. A step pushes the change with a token.

Step 2 runs code that the agent wrote. If only step 1 is isolated, that code
runs with the full rights of the Dagu user one step later. Dagu had such a
sandbox before its release and removed it for this reason.

The same holds for every handoff. A trusted program that runs, or obeys, what
the agent wrote gives the agent its authority.

## Principles

1. **The boundary is a run, not a step.** Everything that runs the agent's
   code belongs on the agent's side.
2. **A sandbox holds no authority of its own.** It has what the DAG grants
   by name, and nothing else.
3. **Copy, never share.** Files cross the boundary as copies, at the start
   and at the end.
4. **Dagu performs the privileged effects**, outside the guest, from
   definitions that the guest cannot change.
5. **Fail closed.** Dagu never runs a sandboxed DAG with less isolation than
   the DAG asks for.

## Goals

1. An agent, and all code it writes, runs without reaching the host, a
   secret, or another run.
2. A sandboxed DAG runs from its YAML alone, on a laptop or on a worker.
3. An author can use an ordinary OCI image, without Docker on the host.
4. An agent can ask for a privileged effect, and Dagu decides whether it
   happens.

## Non-goals

- Stopping every leak. See [What it does not protect](#what-it-does-not-protect).
- Judging whether an agent's result is correct.
- Features for git. Files that cross the boundary are plain files.
- macOS or Windows guests, GPUs, and nested sandboxes in one VM.
- Windows hosts. A Windows server can send a sandboxed DAG to a worker.
- Containers per task for trusted work with its own secrets, which
  [RFC 005](005-on-demand-workers.md) covers.

## Guarantees

For `isolation: vm`:

- **G1.** All code that the run executes, Dagu's runner and lifecycle
  handlers included, runs in a VM with its own kernel. Only the run and the
  child runs that it runs in the same guest use that VM.
- **G2.** Dagu gives the guest no secret that it manages: no step or profile
  secret, model key, MCP credential, or worker certificate.
- **G3.** The guest has no network device. Every byte that leaves it goes
  through the supervisor, which limits what the host stores and buffers.
- **G4.** The guest sees no host file except copies of those that the DAG
  lists.
- **G5.** The supervisor knows which sandbox is calling from the channel, and
  what it may do from the trusted definition. Neither comes from what the
  guest says.
- **G6.** The host reads a file from the guest only as a copy that the guest
  can no longer change, and never executes it.
- **G7.** A run records its isolation, its image digest, and what it was
  granted.

## Example

```yaml
# fix-and-pr.yaml
type: chain
worker_selector: local        # the folder repo must survive the approval
params:
  - ISSUE: "123"
secrets:
  - name: GH_TOKEN
    ref: github-token

steps:
  - id: fetch
    secrets: [GH_TOKEN]
    run: |
      gh repo clone acme/shop repo
      gh issue view "$ISSUE" --repo acme/shop --json title,body > issue.json

  - id: fix
    action: dag.run
    with:
      dag: fix-in-box
      params: ISSUE=${ISSUE}

  - id: approve
    action: human.task
    with:
      prompt: Review the patch.
      artifacts: ["${steps.fix.outputs.files}/fix.patch"]

  - id: pr
    secrets: [GH_TOKEN]
    env:
      - PATCH: ${DAG_RUN_ARTIFACTS_DIR}/${steps.fix.outputs.files}/fix.patch
    run: |
      cd repo
      git switch -c "fix-${ISSUE}"
      git apply --index "$PATCH"
      git commit -m "Fix #${ISSUE}"
      git -c credential.helper='!gh auth git-credential' push origin HEAD
      gh pr create --fill
---
name: fix-in-box
type: chain
params:
  - ISSUE: ""
sandbox:
  image: node:22
  copy_in: [repo, issue.json]
  copy_out: [fix.patch]
  network: [registry.npmjs.org]

steps:
  - id: edit
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-5-5
      prompt: Fix the issue in issue.json in the folder repo.
      tools:
        builtin: { read: true, search: true, edit: true, write: true }

  - id: test
    run: cd repo && npm ci && npm test

  - id: save
    run: |
      cd repo
      git add -A
      git diff --cached --binary > ../fix.patch
```

- `fix-in-box` holds no token, so neither the agent nor the code that
  `npm test` runs can push or read one.
- `pr` runs on the host with the token. It applies the patch to its own
  clone and runs none of the patched code.
- The patch can still be wrong or hostile. The person at `approve` decides,
  and `pr` reads the same file that the person saw. Retrying `fix` alone makes
  a new patch and keeps the old approval, as for any DAG. Retry it with
  `--downstream`, which opens `approve` again.

A DAG with no privileged work needs no second document. It sets `sandbox` on
itself.

## Design

### Overview

```text
 host                                          guest VM, one per run
 ─────────────────────────────                 ──────────────────────────
 parent DAG-run                                init
   │ params, copy_in ─────────────────────────▶ dagu runner
   │                                             ├─ agent CLI
 supervisor                                      └─ step processes
   ├─ status, logs, outputs  ◀── vsock ──────
   ├─ model and MCP gateway  ◀── vsock ──────  virtual network, made by init
   ├─ network allowlist      ◀── vsock ──────  no network device
   ├─ granted DAG calls      ◀── vsock ──────  no outside DNS
   │
   ◀──────────────────────────────── copy_out
   │
 next step, on the host
```

The **supervisor** is the part of Dagu that starts the VM and answers it. It
belongs to the process that would run the DAG-run without a sandbox, on a
server or on a worker. There is no new service. If that process ends, the VM
ends.

### The key `sandbox`

| Key | Required | Meaning |
| --- | --- | --- |
| `image` | Yes | An OCI image reference: the guest's file system. |
| `isolation` | No | `vm` (default) or `container`. |
| `copy_in` | No | Files and folders to copy into the guest. |
| `copy_out` | No | Files and folders to copy back when the run ends. |
| `network` | No | Destinations that the guest can reach. |
| `dags` | No | DAGs that the guest can start on the host. |
| `cpus`, `memory`, `disk` | No | Size of the guest. The defaults are 2, `4GiB`, and `20GiB`. |

The key is valid at the root of a DAG document, and not in a base config or
on a step. An empty `sandbox` is an error, because `image` is required.

### What runs in the guest

Everything that the DAG runs, runs in the guest: steps, preconditions,
`params[].eval`, command substitution, `dotenv` files, and lifecycle
handlers. Dagu's runner is in the guest too. If the runner stayed on the
host, an `http` or `sql` step would make requests from the host with inputs
that the agent can shape.

The host does what must happen before a guest exists or must hold against
it: it loads and validates the DAG, admits and queues the run, enforces its
timeout and stop, stores what the guest reports, and sends notifications.
On every path that starts or retries a sandboxed run, the host evaluates
nothing that runs a command or reads the host's environment. A field that
the host needs, such as `queue`, `worker_selector`, the working directory, or
`copy_in`, must resolve without that, or validation fails.

The guest receives only this:

- the definitions of the DAG and of the DAGs that it runs in the same guest,
  without the fields that only Dagu reads, such as `smtp` and
  `registry_auths`
- the params, and the item of a `parallel` call only as a param
- the files of `copy_in`, and the skills that the DAG names
- run metadata, such as the run's ID and its attempt
- when the run resumes, what people entered: form values, decisions, and chat
  messages

The host checks all of it, except the contents of files, for the secret
values of the run and of its parents, before the guest starts. A worker asks
the coordinator for the check, since it may not hold those values. This
replaces the check that Spec 103 makes at an agent step, which the guest
cannot make without the values. The contents of copied files are not checked.
The values that the host masks, the secrets of runtime profiles, and its
environment never enter the guest. It masks what comes back.

A sandboxed DAG that needs the host fails validation:

- `secrets`, `identity`, and a reference to a secret in any field
- `container`, Docker and Kubernetes steps, `computer` steps, and a node
  target
- `state.*` steps, because state outlives the run and would carry the
  agent's data into a later one
- `dag.enqueue`, because the queued run outlives the guest
- a connection used for anything other than a model or `mcp_servers`
- an entry of `mcp_servers` with a `url`, because the host would then call an
  address that the guest chose. An entry names a connection.

An `agent.run` step keeps its rules (Spec 091). The sandbox limits what a
granted tool can reach.

### Calls between DAGs

A `dag.run` step in an unsandboxed DAG that names a sandboxed one starts a
sandboxed child run. The child gets the params and nothing else of its
caller. `pass_env` is an error on that step, and the child does not see the
environment of its parent, as an in-process child does today (Spec 006).

Inside the guest, a `dag.run` step has two cases:

- **The DAG is in `sandbox.dags`.** It runs outside the guest, as a child of
  the sandboxed run, and can have secrets. The host resolves its definition.
- **Any other DAG** runs in the same guest, with the same limits. The host
  sends its definition before the guest starts, so its name must be in the
  DAG as plain text. If it has `secrets` or `sandbox`, or its name is known
  only at run time, the run fails before the guest starts. It cannot add a
  grant.

So a call never adds authority unless the author granted it by name.

```yaml
sandbox:
  image: node:22
  dags: [lookup-order]   # holds a database password that the agent never sees
```

A granted call carries params only. The host checks them against the params
that the called DAG declares. The guest gets the outcome and the results that
the root key `outputs` of the called DAG declares (Spec 106). A DAG without
that key returns the outcome only. The guest can read and cancel the runs that
it started, and no others.

A granted DAG ends within the call. It cannot wait for a person, and neither
it nor a DAG that it calls can be sandboxed, since the caller would hold its
slot while it waits for another. An agent can also have a granted DAG as a
tool, under the rules that Spec 091 has for tool DAGs.

An effect that needs a person's approval goes after the sandboxed run, as in
the example: the run ends with a request as its output, a person approves it,
and a step of the trusted DAG performs it.

**A grant belongs to the whole guest.** Every process in the guest can use
every model, MCP tool, and DAG that the run was granted, at any time, because
the agent can take over the guest's runner. The supervisor therefore reads
the grants from the trusted definition and enforces them itself: the allowed
tools, the inputs that the author fixed, the pinned tool definitions, and the
limits on calls. It never asks the guest which step is running. A sandboxed
DAG that lists a tool for one step has given it to all of its steps.

- An input that the author fixed must have its value before the guest starts.
  It cannot come from a step of the sandboxed run.
- The limits on calls count over the whole run. A retry inside the guest does
  not reset them.
- The gateways accept a request while the sandboxed run's lease is live and
  the run was granted the connection. Specs 094 and 095 check the running
  step instead, and get this rule for sandboxed runs.

### Files

**In.** `copy_in` lists paths relative to the working directory of the
calling step, or of the DAG for a run with no caller. Each keeps its relative
path in the guest's working directory. A path that leaves the working
directory is an error. A symbolic link is copied as a link and never
followed. Nothing is copied by default, so a script, a prompt file, or a
`.env` file next to the DAG reaches the guest only when it is listed.

Each listed folder is copied whole, hidden folders such as `.git` included.
This differs from a workspace bundle, which leaves out `.git` and refuses
links.

**Out.** When the last step or handler ends, the guest sends the files of
`copy_out`, relative to its working directory. The host then stops the VM and
keeps the copies. The guest can send any bytes, so the host:

- accepts regular files and folders only, and refuses links, devices, and
  paths that leave the target folder
- drops execute permissions
- limits the count and the total size
- never mounts the guest's disk, since a crafted disk can attack the host's
  file system code

The files become artifacts of the calling run, or of the run itself if it has
no caller, in a new folder for each attempt that nothing else writes to. A
DAG that calls one with `copy_out` stores artifacts, as if it had an
`artifact.*` step.

The calling step publishes the folder as the output `files`, relative to the
artifact directory. So `human.task` can show a file, and a command can read
the same one below `DAG_RUN_ARTIFACTS_DIR`. The files are there for every
later attempt of the calling run, on a worker too. Each child of a `parallel`
call has its own `files` in its outputs. A sandboxed DAG cannot declare an
output named `files`.

A listed path that does not exist fails a run that otherwise succeeded. After
a failed run, the host keeps the files that exist. Files that steps write to
their artifact directory become artifacts of the sandboxed run, under the same
checks.

### Values from the guest

Status, logs, outputs, and file contents come from the guest, so an agent can
choose them. The host accepts only what a guest can own: the state, times,
and errors of steps, their outputs, log text, and, for a step that waits, the
text to show and the names of the files to show with it. It sets everything else
itself, such as paths, run IDs, parents, grants, who answered a waiting step,
and the audit record. A
notification can therefore not attach a host file that the guest names.

A step output that is written into a script becomes part of the script
(Spec 007). A trusted step passes a value of a sandboxed run through `env` and
quotes the variable, as `pr` does with `PATCH`. The docs state this rule, and
Dagu does not restrict it. The author decides.

### Approvals

`human.task`, `approval`, `chat`, and `ask_user` work in a sandboxed run, with
their own rules for child runs. Today `human.task` works only in a root run.
They let a person guide the work. They protect nothing outside the guest,
because the guest's runner acts on the answer. An approval that guards an
effect belongs in the trusted DAG that performs the effect.

While a run waits, no VM runs. The guest flushes its disk, the host stops the
VM, and the disk and the image stay on that host. The run resumes in a new VM
on that disk, so it resumes on the same host, whatever Specs 031 and 114 say
of other runs. It keeps the definition, the grants, and the image that it
started with, also when it is a child run, so an edit of the DAG cannot widen
a sandbox that an agent already used. Processes do not survive a wait, as they
do not today.

A sandbox is a boundary for conversations too
([RFC 040](040-agent-conversations.md)). A conversation named `main` in a
sandboxed run is not the `main` of its root run or of another sandbox, even
though child runs share names otherwise.

### Network

The VM has no network device, but programs in it use the network as usual:

```text
guest                                      host
program ─▶ virtual interface ─▶ init ── vsock ──▶ supervisor
           db.example.com:5432                    in `network`?
                                                  ├─ yes: resolve and connect
                                                  └─ no: refuse and log
```

Dagu's init makes a virtual interface inside the guest, and answers DNS
itself with an address that stands for the name. When a program connects to
that address, init asks the supervisor for the name and the port. A program
needs no proxy setting, and any protocol over TCP works. The supervisor
decides on the host, so a guest that changes its init or its interface gains
nothing.

`network` lists hosts, each with an optional port. The default port is 443,
and another port must be written.

```yaml
network:
  - registry.npmjs.org        # port 443
  - deb.debian.org:80
  - db.example.com:5432
```

The supervisor compares the name, or the address if the program used one, and
the port with the list. It then resolves the name on the host and connects.
The rules for exact and wildcard entries are those of Spec 105.

Some addresses are refused whatever the list says: loopback, link-local, and
unspecified addresses, every address of the host itself, and the metadata
addresses of clouds. The supervisor checks the address that it dials, each
time. This keeps the guest from a Dagu server on the same host. A server on
another host is an address like any other, so a DAG should not list it, and an
operator can deny it.

- A refused connection fails in the program as a closed connection, and the
  run's log names the host and the port.
- A DNS query of the guest never leaves it, and a refused name is not looked
  up. The host looks up a name that the list allows, so a wildcard entry lets
  the guest send data in the names below it.
- There is no UDP and no ICMP. A program that tries HTTP/3 must fall back to
  TCP.
- The guest accepts no connection from outside.

The list limits the name and port that the guest asks for, not what it sends.
Through a connection, a guest can reach another site that the same servers
host.

Model and MCP calls do not need `network`. They go to the gateways of
Specs 094 and 095, which hold the keys. A step that uses a model needs a model
connection. A CLI's own sign-in would put its token in the guest, and is not
supported.

### The channel

The guest speaks Dagu's coordinator protocol to the supervisor. The
supervisor sets the run, the attempt, and the lease of each call from the
VM's channel. It serves:

- status, logs, artifacts, and conversation turns of this run
- model and MCP requests of the connections that the DAG names
- skill files that the DAG names
- TCP connections to destinations that `network` allows
- granted DAG calls, and the outcome and cancellation of the runs they started

It refuses every other call. It limits the open connections and the data that
it buffers for a guest, and closes every connection when the VM stops. On a
worker, the supervisor passes these calls
to the coordinator with the worker's credentials, which the guest never sees.

### Isolation

A container shares the host's kernel, so one kernel bug gives the host. A VM
has its own kernel. To leave it, an attacker must break the hypervisor.

| Host | VM | Needs |
| --- | --- | --- |
| Linux, x86-64 or ARM64 | Firecracker on KVM | Access to `/dev/kvm` |
| macOS on Apple silicon | Virtualization framework | Nothing to set up |

Each guest runs Linux of the host's CPU architecture, so one DAG works on
both. The VM has disks and vsock, and no other device that Dagu can leave
out. Output on a device that the guest can still reach, such as Firecracker's
serial console, is discarded.

The supervisor reads what the guest sends, so it is part of the boundary, as
the VM process is. On Linux, the Firecracker process is confined too: its own
user, mount, PID, IPC, and network namespaces, a root folder with only its
files, no capability, and its seccomp filter. Dagu sets this up without root.
A cloud VM works only if the provider offers nested virtualization.

A Linux host needs one or two things from an administrator, once:

- The Dagu user can open `/dev/kvm`, usually as a member of the group `kvm`.
- Where AppArmor restricts unprivileged user namespaces, as on Ubuntu 24.04, a
  profile allows them for Dagu's launcher. A package that installs as root
  adds the profile. After any other install, `dagu sandbox check` prints it
  and the command that loads it.

**Dagu in a container.** Dagu's image can run VMs when it gets the device and
its group, with no privileged mode and no added capability:

```sh
docker run --device /dev/kvm --group-add "$(stat -c %g /dev/kvm)" ...
```

Docker's default profiles refuse the namespaces above. In a container that
refuses them, Firecracker therefore runs with only its seccomp filter, inside
Dagu's container. The guest is still a VM with its own kernel, but an attacker
who breaks out of it lands beside Dagu, with its files. `dagu sandbox check`
and the run record say so. Outside a container, Dagu never starts Firecracker
without its namespaces. Docker Desktop for Mac has no `/dev/kvm`, so on a Mac
Dagu must run outside Docker.

**`isolation: container`** is for hosts that cannot run VMs. The author must
write it. The run uses Docker or Podman, with no network, no capabilities, no
host mount, and a non-root user, and reaches the supervisor over the
container's stdin and stdout, with the container runtime's own logging off. A
virtual interface needs a capability, so init runs a proxy on loopback instead.
Dagu sets the proxy variables of the steps, and the container inherits none
from the host or the image. A program that ignores them cannot connect. All
other rules of this RFC hold, but a kernel bug can give the host. The UI and
the run record say `container`.

A host that cannot provide the isolation of a DAG fails the run before its
first step, and names the reason and the fix. It never uses a weaker one.

### Image

The host pulls the image from its registry, without a container daemon, and
turns its layers into a read-only disk. It takes the Linux image of the
host's CPU architecture, and the run fails if the reference has none. The
run keeps that digest until it ends, also across a wait, even if the tag
moves. Runs of one digest share its disk, and each writes to a disk of its
own.

An image is untrusted too. The host checks each layer against its digest,
resolves every path and link of a layer inside the image only, and runs no
program of the image.

Steps get the image's environment, such as `PATH`, and run as the image's
user. With `isolation: container`, an image whose user is root runs as a
non-root user instead. The entrypoint is ignored. `registry_auths` gives the
login for a private registry, and stays on the host.

Dagu adds a second read-only disk with its init, its runner, and, for an
`agent.run` step, the agent's CLI:

- If the image has the CLI, the step uses that one.
- Otherwise the host downloads the Linux build that the CLI's vendor
  publishes, at the version that the adapter supports, and keeps it.
- A CLI with no such build must be in the image. The run fails before its
  first step and says so.

### What Dagu ships

Each VM needs programs beside `dagu`:

| Host | Files |
| --- | --- |
| Linux | Firecracker, and the guest kernel |
| macOS | A signed helper that starts VMs, the guest kernel, and the Linux build of `dagu` for the guest |

macOS lets only a program with the virtualization entitlement start a VM. The
helper has it, so `dagu` needs neither the entitlement nor cgo.

Every package of Dagu holds these files: the installer, Homebrew, the
container image, and Dagu Desktop. `dagu` uses only the versions of its own
release, and checks their digests before it runs them. It never takes a
Firecracker from `PATH`. A `dagu` binary that was installed alone lacks the
files. A sandboxed run then fails before its first step, and `dagu sandbox
check` says how to get them. Dagu ships no base image.

An upgrade or a rollback replaces `dagu` and these files together. An older
`dagu upgrade` replaces only the binary, so the first upgrade to a release with
sandboxes can leave the files missing, with the same message.

### Host limits

The DAG asks, and the host can refuse. An operator can set:

```yaml
# Dagu configuration. Every key is optional.
sandbox:
  allow_container: false        # refuse isolation: container
  max_running: 8                # sandboxes at once on this host
  max_memory: 8GiB              # for one sandbox
  max_disk: 50GiB
  deny_network: ["*.internal"]
```

A DAG that asks for more fails, with the key and the limit. Dagu does not lower
a value silently. `deny_network` wins over the DAG's list. It applies to the
name and to each address that the name resolves to, and an entry without a port
denies every port. A run past `max_running` waits for a slot.

An agent that could edit DAGs could remove `sandbox` from one. A guest cannot
write a DAG, so this needs a granted DAG or an MCP server that can.

### Workers

A sandboxed DAG is routed like any other, by `worker_selector` and the
execution mode. The worker's supervisor runs the VM. A worker reports whether
it can run each isolation, and the coordinator sends a sandboxed run only to
one that can. If no matching worker can, the run waits and shows the reason.

`copy_in` travels over the transport that workspace bundles use, and `copy_out`
returns as artifacts. A run that waited resumes on the worker that holds its
disk. If that worker is gone, the run fails and says so.

### Retry

The disk is deleted when the run ends. A retry of a finished sandboxed run
copies the files again and runs every step in a new guest. Selecting a step
to retry is an error, because the files of the earlier steps are gone. A
step's own `retry_policy` runs inside the same guest.

### CLI and UI

```sh
dagu sandbox check    # what this host can run, and how to fix what it cannot
dagu sandbox prune    # delete images that no run uses
```

`dagu validate` checks the key `sandbox`. The run page shows the isolation,
the image digest, the files that crossed, the destinations allowed and
refused, and the granted DAG calls as child runs.

## What it does not protect

- **Leaks through what is allowed.** An agent can send what it reads to a
  host in `network`, to the model provider, or into an output. A provider's
  own tools, such as web fetch, reach other hosts (Spec 094).
- **Bad results.** A patch can hold hostile code. Review it before a host
  step, a CI job, or a person runs it.
- **Secrets in copied files.** Dagu does not scan `copy_in`. A token in
  `.git/config` or `.env` reaches the agent if its folder is listed.
- **Flaws below the VM.** A bug in the hypervisor or the CPU can break the
  boundary. Runs on shared cores can leak through CPU side channels.
- **Work that needs a real secret beside the agent's code**, such as an
  integration test with a database password. Such a test is not safe with any
  sandbox. Use a throwaway database in the guest.

## Failure behavior

| Event | Result |
| --- | --- |
| The host cannot provide the isolation | The run fails before its first step, with the reason and the fix |
| A value for the guest holds a secret value of the run or of its parents | The run fails before the VM starts. The error names the field (Spec 103) |
| A path of `copy_in` does not exist or leaves the working directory | The run fails before the VM starts |
| A destination is not in `network` | The program's connection closes. The run's log names the host and the port |
| The guest runs out of memory or disk | The run fails and names the limit |
| The VM or its runner dies | The run fails. Lifecycle handlers do not run, because they run in the guest |
| A stop or a timeout | The guest gets the usual grace period. Then the host ends the VM |
| The supervisor's process dies | The VM ends with it. The run is recovered as any lost run is |
| The guest asks for something that it was not granted | The supervisor refuses it and logs it |
| Logs, outputs, or files from the guest pass their size limit | The run fails and names the limit |

## Performance

- **DAGs without `sandbox`.** No cost.
- **Per run.** One VM start, about a second on Linux as a target, and the
  copies of files. The first use of an image also downloads and converts it.
- **Memory.** Up to `memory` for each running sandbox. `max_running` bounds
  the total. A waiting run holds none.
- **Disk.** One copy of each image, and what each run writes until it ends.
- **Stored per run.** The sandbox record, a few hundred bytes, and one log
  line for each network destination, up to a fixed number. Logs of a sandboxed
  run have a size limit. Copied files are artifacts and follow
  their retention.
- **When it stops.** Every process, channel, and log line ends with the run.
  There is no ticker, watcher, or scan. The leftover disk of a lost run is
  removed when that run is recovered.
- **Upgrade.** No index change and no migration.

## Compatibility and rollout

- `sandbox` is a new root key. An older binary must refuse a DAG that has it,
  not run it unprotected. The coordinator never sends such a run to a worker
  that does not report sandbox support.
- No existing DAG changes.

Phases:

1. Linux with KVM, in Dagu's container image too: one VM per run, files in and
   out, model access, and the network allowlist, on the server's host. The
   entrypoint of the image must keep the groups of `--group-add`, which it
   drops today when it changes to the `dagu` user.
2. macOS on Apple silicon.
3. Workers, which also gives Windows servers a sandbox.
4. Granted DAG calls and MCP servers.
5. Runs that wait: `human.task`, `approval`, `chat`, and `ask_user`. Until
   then they fail validation in a sandboxed DAG.
6. `isolation: container`.

A [prototype](https://github.com/dagucloud/dagu/tree/prototype-rfc039-sandbox/prototype/sandbox)
ran on Apple silicon and on x86-64 Ubuntu 22.04 and 24.04. It settled these
points:

- Firecracker runs confined without root, as [Isolation](#isolation) states.
- Go code converts large images without root, fast enough to do it at the
  first use of each digest.
- The CLIs of Claude Code, Codex, and Gemini start on Debian and on Alpine
  images.
- The virtual network carries programs that have no proxy support, and refuses
  every destination that is not listed.
- On macOS, Codex fixed a small project in the guest through a model gateway,
  with a local model and with the key only on the host.

It did not test Dagu's own gateway, a hosted model, a run that waits,
Kubernetes, other Linux distributions, or Linux on ARM64.

## Verification and acceptance criteria

- A process in the guest cannot read the Dagu data directory, a file next to
  the DAG that is not in `copy_in`, or a variable of the parent run.
- With `network` empty, nothing in the guest reaches an outside address, and
  no DNS query leaves the host for a name that the guest looks up, while a
  granted model call works.
- In a VM, a program with no proxy support reaches a listed host and port, over
  TLS and over plain TCP. The same host on another port is refused.
- An unlisted host, an address of the host, and `169.254.169.254` are
  refused, also through a listed name that resolves there.
- No model key is in the guest's environment, files, or memory while an
  agent step runs.
- A guest that sends a symbolic link, a device, or a path with `..` in
  `copy_out` changes no host file outside the target folder, and the run
  fails.
- A `dag.run` step to a DAG that is not in `dags` runs in the guest. A
  granted one runs on the host, with its own secrets, which the guest never
  receives.
- A guest that calls the supervisor for another run, for a secret, or for a
  DAG or tool that is not granted is refused.
- A guest that reports a host path as a log file does not make Dagu read it.
- Starting, queueing, and retrying a sandboxed DAG runs no `params[].eval`
  command on the host.
- A default profile secret, and a secret of the parent run, are not in the
  guest's memory.
- `fix.patch` of an earlier attempt does not change when the call is
  retried.
- After the run ends, its VM process and its disk are gone, also after the
  Dagu process is killed.
- A Linux host without `/dev/kvm` fails a run with `isolation: vm` before its
  first step, and `dagu sandbox check` says why.
- A Linux host that refuses unprivileged user namespaces, outside a container,
  fails the run the same way.
- Dagu's image with `/dev/kvm` and its group runs a sandboxed DAG with Docker's
  default profiles, and the run record names the weaker confinement.
- The example of this RFC runs with the same YAML on Linux and macOS.

Conformance tests need runners with `/dev/kvm`, and Apple silicon runners for
macOS.

## Alternatives considered

- **Sandbox a step.** Shorter to write, but the next step runs the agent's
  code outside. This is the design that Dagu removed.
- **Decide per step from its secrets.** One DAG could run steps without
  secrets in the guest and the others on the host. The boundary would then
  run through a shared working directory, and adding a secret to a step
  would move it silently. A child DAG already has typed inputs and outputs.
- **Classes that an operator defines on each worker.** The first draft of
  this RFC. A DAG would no longer run from its YAML alone. Host limits give
  the operator the same veto.
- **A VM per agent session, shared by the steps that name it.** Also the first
  draft. A sandboxed run gives its steps one VM without a second lifecycle.
- **Containers as the default.** They run on more hosts, but share the host's
  kernel. A silent fallback to them would make the word sandbox mean
  different things on different hosts.
- **gVisor.** It exposes less of the host's kernel than a container and needs
  no KVM. It is slow for file-heavy work and runs on Linux only. It could
  become a third value of `isolation`.
- **libkrun.** One library for Linux and macOS. Its security model treats the
  guest and the VM process as one, so Dagu would have to confine that process
  itself. It is the fallback if two VM drivers cost too much.
- **A network device with firewall rules.** The rules must be kept correct,
  and DNS stays open. Without a device there is nothing to filter.
- **Proxy variables only.** Simpler, but Java, the default `fetch` of Node.js,
  and database clients ignore them, so a listed host would still fail.
- **A shared folder.** Faster for large repositories, but the guest could
  change files while the host reads them.
- **Secrets in the guest, replaced by the network proxy.** Useful for private
  package registries. It needs TLS interception with a certificate in each
  guest. It can come later as a grant bound to one host.

## Consequences

- Dagu ships a guest kernel, Firecracker, and a macOS helper, and must release
  fixes for each. Its packages grow by their size.
- A workflow with an agent and a privileged effect is two DAG documents. They
  can live in one file.
- `agent.run` outside a sandbox keeps the limits that Spec 103 states.
- The operator classes, session VMs, macOS guests, and `outputs.patch` of the
  first draft are gone.

## Open questions

1. Whether a granted DAG call can carry files from the guest, and whether a
   granted DAG can wait for a person, with the guest stopped meanwhile.
2. How the guest kernel is configured and how often it is rebuilt. The kernel
   of Kata Containers has what both hosts need. The one that Firecracker tests
   with lacks the virtual interface.
3. How a CLI's own sign-in ([RFC 041](041-governed-agent-steps.md)) could
   work without its token in the guest, and whether vendors' terms allow it.
4. Whether Landlock can confine Firecracker's file access in a container that
   refuses namespaces.
