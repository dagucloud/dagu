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
4. **Dagu performs the privileged effects.** They are DAGs, so they have
   typed params, approvals, logs, and retries.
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
  handlers included, runs in a VM with its own kernel, used by no other run.
- **G2.** The guest holds no secret that Dagu manages: no step secret, model
  key, MCP credential, or worker certificate.
- **G3.** The guest has no network device. Every byte that leaves it passes
  the supervisor on the host.
- **G4.** The guest sees no host file except copies of those that the DAG
  lists.
- **G5.** The supervisor knows which run is calling from the channel, not
  from what the guest says.
- **G6.** The host reads a file from the guest only as a copy that the guest
  can no longer change, and never executes it.
- **G7.** A run records its isolation, its image digest, and what it was
  granted.

## Example

```yaml
name: fix-and-pr
params:
  - ISSUE: "123"
secrets:
  - name: GH_TOKEN
    ref: github-token

steps:
  - id: clone
    secrets: [GH_TOKEN]
    run: gh repo clone acme/shop repo

  - id: fix
    action: dag.run
    with:
      dag: fix-in-box
      params: ISSUE=${ISSUE}

  - id: approve
    action: human.task
    with:
      prompt: Review the patch.
      artifacts: [sandbox/fix/fix.patch]

  - id: pr
    secrets: [GH_TOKEN]
    env:
      - PATCH: ${steps.fix.outputs.files}/fix.patch
    run: |
      cd repo
      git switch -c "fix-${ISSUE}"
      git apply --index "$PATCH"
      git commit -m "Fix #${ISSUE}"
      git -c credential.helper='!gh auth git-credential' push origin HEAD
      gh pr create --fill
---
name: fix-in-box
params:
  - ISSUE: ""
sandbox:
  image: node:22
  copy_in: [repo]
  copy_out: [fix.patch]
  network: [registry.npmjs.org]

steps:
  - id: edit
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-5-5
      prompt: Fix issue ${ISSUE} in the folder repo.
      tools:
        builtin: { read: true, search: true, edit: true, write: true, shell: true }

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
- The patch can still be wrong or hostile. The person at `approve` decides.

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
   ├─ model and MCP gateway  ◀── vsock ──────  loopback only
   ├─ network allowlist      ◀── vsock ──────  no network device
   ├─ granted DAG calls      ◀── vsock ──────  no DNS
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
`params[].eval`, and lifecycle handlers. Dagu's runner is in the guest too.
If the runner stayed on the host, an `http` or `sql` step would make requests
from the host with inputs that the agent can shape.

The host does what must happen before a guest exists or must hold against
it: it loads and validates the DAG, admits and queues the run, enforces its
timeout and stop, stores what the guest reports, and sends notifications.

A sandboxed DAG that needs the host fails validation:

- `secrets`, `identity`, and a reference to a secret in any field
- `container`, Docker and Kubernetes steps, `computer` steps, and a node
  target
- `state.*` steps, because state outlives the run and would carry the
  agent's data into a later one
- a connection used for anything other than a model or `mcp_servers`
- a queue or a worker selector that needs `params[].eval`

Fields of the base config that only Dagu reads, such as `smtp` and
`registry_auths`, stay on the host. So does the host's environment.

An `agent.run` step keeps its rules (Spec 091). The sandbox limits what a
granted tool can reach.

### Calls between DAGs

A `dag.run` step in an unsandboxed DAG that names a sandboxed one starts a
sandboxed child run. The child gets the params and nothing else of its
caller. `pass_env` is an error on that step, and the child does not see the
environment of its parent, as an in-process child does today (Spec 006).

Inside the guest, a `dag.run` step or a DAG tool of an agent has two cases:

- **The DAG is in `sandbox.dags`.** It runs outside the guest, under its own
  definition, as a child of the sandboxed run. It can have secrets, an
  approval, or a sandbox of its own.
- **Any other DAG** runs in the same guest, with the same limits. If its
  definition has `secrets` or `sandbox`, the call is an error that names
  `sandbox.dags`.

So a call never adds authority unless the author granted it by name.

A granted call carries params only. The host checks them against the params
that the called DAG declares, and returns its status and outputs to the
guest. The called DAG must treat the params as the agent's words.

```yaml
sandbox:
  image: node:22
  dags: [request-deploy]   # this DAG asks a person, then deploys
```

This is how an agent gets a privileged effect without a privilege. The
effect is a DAG run, with its own approval, log, and record.

### Files

**In.** `copy_in` lists paths relative to the working directory of the
calling step, or of the DAG for a run with no caller. Each keeps its relative
path in the guest's working directory. A path that leaves the working
directory is an error. A symbolic link is copied as a link and never
followed. Nothing is copied by default, so a script, a prompt file, or a
`.env` file next to the DAG reaches the guest only when it is listed.

**Out.** When the last step or handler ends, the guest sends the files of
`copy_out`, relative to its working directory. The host then stops the VM and
keeps the copies. The guest can send any bytes, so the host:

- accepts regular files and folders only, and refuses links, devices, and
  paths that leave the target folder
- drops execute permissions
- limits the count and the total size
- never mounts the guest's disk, since a crafted disk can attack the host's
  file system code

The files become artifacts of the root DAG-run, in `sandbox/<step id>/`, or
in `sandbox/` for a run with no caller. A `parallel` call adds a folder for
each child, named by its run ID. The calling step publishes the folder as the
output `files`. A `human.task` step can show them, as in the example.

A listed path that does not exist fails a run that otherwise succeeded. After
a failed run, the host keeps the files that exist. Files that steps write to
their artifact directory leave the guest as artifacts, under the same checks.

### Values from the guest

Status, logs, outputs, and file contents come from the guest, so an agent can
choose them. The host stores them under the calling run only, applies the
usual size limits, and never evaluates them.

A step output that is written into a script becomes part of the script
(Spec 007). A trusted step passes a value of a sandboxed run through `env` and
quotes the variable, as `pr` does with `PATCH`. The docs state this rule, and
Dagu does not restrict it. The author decides.

### Approvals

`human.task`, `approval`, and chat steps work in a sandboxed run. They let a
person guide the work. They protect nothing outside the guest, because the
guest's runner acts on the answer. An approval that guards an effect belongs
in the DAG that performs the effect, outside the guest.

While a run waits, no VM runs. The guest flushes its disk, the host stops the
VM, and the disk stays in the run's directory. The run resumes in a new VM on
that disk. Processes do not survive a wait, as they do not today.

A conversation ([RFC 040](040-agent-conversations.md)) of a sandboxed run
belongs to that run. Steps outside the guest cannot continue it, and it
cannot continue theirs.

### Network

A guest has a loopback interface only. Dagu's init listens on loopback and
carries each connection to the supervisor over vsock.

`network` lists hosts, each with an optional port. The default port is 443.
The supervisor accepts `CONNECT` requests, resolves the name on the host, and
connects. The rules for exact and wildcard entries are those of Spec 105. In
addition, loopback and link-local addresses of the host are always refused,
which covers Dagu's own API and cloud metadata.

- Steps get `HTTPS_PROXY`. A program that ignores it cannot connect.
- There is no DNS, UDP, or plain HTTP.
- Each allowed and refused destination is logged on the run.

Model and MCP calls do not need `network`. They go to the gateways of
Specs 094 and 095, which hold the keys and check the connections that the
DAG names. A step in a sandbox needs a model connection. A CLI's own sign-in
would put its token in the guest, and is not supported.

### The channel

The guest speaks Dagu's coordinator protocol to the supervisor. The
supervisor sets the run, the attempt, and the lease of each call from the
VM's channel. It serves:

- status, logs, artifacts, and conversation turns of this run
- model and MCP requests of the connections that the DAG names
- skill files that the DAG names
- granted DAG calls, their status, and their cancellation

It refuses every other call. On a worker, the supervisor passes these calls
to the coordinator with the worker's credentials, which the guest never sees.

### Isolation

A container shares the host's kernel, so one kernel bug gives the host. A VM
has its own kernel. To leave it, an attacker must break the hypervisor.

| Host | VM | Needs |
| --- | --- | --- |
| Linux, x86-64 or ARM64 | Firecracker on KVM | Access to `/dev/kvm` |
| macOS on Apple silicon | Virtualization framework | Dagu's signed helper, shipped with Dagu |

Each guest runs Linux of the host's CPU architecture, so one DAG works on
both. The VM has disks and vsock, and no other device that Dagu can leave
out.

On Linux, the Firecracker process is confined too: its own user, mount, PID,
and network namespaces, and its seccomp filter. This needs no root where the
host allows unprivileged user namespaces. A cloud VM works only if the
provider offers nested virtualization.

**`isolation: container`** is for hosts that cannot run VMs. The author must
write it. The run uses Docker or Podman, with no network, no capabilities, no
host mount, and a non-root user, and reaches the supervisor over the
container's stdin and stdout. All other rules of this RFC hold, but a kernel
bug can give the host. The UI and the run record say `container`.

A host that cannot provide the isolation of a DAG fails the run before its
first step, and names the reason and the fix. It never uses a weaker one.

### Image

The host pulls the image from its registry, without a container daemon, and
turns its layers into a read-only disk. It is kept by digest and shared by
the runs that use it. Each run writes to a disk of its own.

Steps get the image's environment, such as `PATH`, and run as the image's
user. The entrypoint is ignored. `registry_auths` gives the login for a
private registry, and stays on the host.

Dagu adds a second read-only disk with its init, its runner, and, for an
`agent.run` step, the agent's CLI:

- If the image has the CLI, the step uses that one.
- Otherwise the host downloads the Linux build that the CLI's vendor
  publishes, at the version that the adapter supports, and keeps it.
- A CLI with no such build must be in the image. The run fails before its
  first step and says so.

Dagu ships the guest kernel with each release, and no base image.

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

A DAG that asks for more fails, with the key and the limit. Dagu does not
lower a value silently. A run past `max_running` waits for a slot.

An agent that could edit DAGs could remove `sandbox` from one. A guest cannot
write a DAG, so this needs a granted DAG or an MCP server that can.

### Workers

A sandboxed DAG is routed like any other, by `worker_selector` and the
execution mode. The worker's supervisor runs the VM. A worker reports whether
it can run each isolation, and the coordinator sends a sandboxed run only to
one that can. If no matching worker can, the run waits and shows the reason.

`copy_in` travels as a workspace bundle, and `copy_out` returns as artifacts,
both of which exist today. A run that waited resumes on the worker that holds
its disk. If that worker is gone, the run fails and says so.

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
| A param or a field of the definition holds a secret value of the parent run | The run fails before the VM starts. The error names the field (Spec 103) |
| A path of `copy_in` does not exist or leaves the working directory | The run fails before the VM starts |
| A destination is not in `network` | The program gets status 403. The step log names the destination |
| The guest runs out of memory or disk | The run fails and names the limit |
| The VM or its runner dies | The run fails. Lifecycle handlers do not run, because they run in the guest |
| A stop or a timeout | The guest gets the usual grace period. Then the host ends the VM |
| The supervisor's process dies | The VM ends with it. The run is recovered as any lost run is |
| The guest reports status for another run | The supervisor drops it and logs it |

## Performance

- **DAGs without `sandbox`.** No cost.
- **Per run.** One VM start, about a second on Linux as a target, and the
  copies of files. The first use of an image also downloads and converts it.
- **Memory.** Up to `memory` for each running sandbox. `max_running` bounds
  the total. A waiting run holds none.
- **Disk.** One copy of each image, and what each run writes until it ends.
- **Stored per run.** The sandbox record, a few hundred bytes, and one log
  line for each network destination. Copied files are artifacts and follow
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

1. Linux with KVM: one VM per run, files in and out, model access, and the
   network allowlist, on the server's host.
2. macOS on Apple silicon.
3. Workers, which also gives Windows servers a sandbox.
4. Granted DAG calls and MCP servers.
5. Runs that wait: `human.task`, `approval`, and chat steps. Until then they
   fail validation in a sandboxed DAG.
6. `isolation: container`.

Phase 1 starts with a prototype that settles the first three open questions.

## Verification and acceptance criteria

- A process in the guest cannot read the Dagu data directory, a file next to
  the DAG that is not in `copy_in`, or a variable of the parent run.
- With `network` empty, no connection leaves the guest, and DNS fails. A
  listed host works. An unlisted host, a host loopback address, and
  `169.254.169.254` get 403.
- No model key is in the guest's environment, files, or memory while an
  agent step runs.
- A guest that sends a symbolic link, a device, or a path with `..` in
  `copy_out` changes no host file outside the target folder, and the run
  fails.
- A `dag.run` step to a DAG that is not in `dags` runs in the guest. A
  granted one runs on the host, with its own secrets, which the guest never
  receives.
- A guest that calls the supervisor for another run, for a secret, or for a
  DAG that is not granted is refused.
- After the run ends, its VM process and its disk are gone, also after the
  Dagu process is killed.
- A host without `/dev/kvm` fails the run before its first step, and
  `dagu sandbox check` says why.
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
- **A shared folder.** Faster for large repositories, but the guest could
  change files while the host reads them.
- **Secrets in the guest, replaced by the network proxy.** Useful for private
  package registries. It needs TLS interception with a certificate in each
  guest. It can come later as a grant bound to one host.

## Consequences

- Dagu ships a guest kernel and a macOS helper, and must release fixes for
  both and for Firecracker.
- A workflow with an agent and a privileged effect is two DAG documents. They
  can live in one file.
- `agent.run` outside a sandbox keeps the limits that Spec 103 states.
- The operator classes, session VMs, macOS guests, and `outputs.patch` of the
  first draft are gone.

## Open questions

1. Whether Firecracker can be confined without root on common Linux
   distributions. Some restrict unprivileged user namespaces. The other
   choice is Firecracker's jailer, started by a small root helper.
2. Whether converting an image in Go, without root, is fast enough for large
   images on Linux and macOS.
3. Which agent CLIs run on images with musl, such as Alpine.
4. Whether a granted DAG call can carry files from the guest.
5. How the guest kernel is configured and how often it is rebuilt.
6. How a CLI's own sign-in ([RFC 041](041-governed-agent-steps.md)) could
   work without its token in the guest, and whether vendors' terms allow it.
