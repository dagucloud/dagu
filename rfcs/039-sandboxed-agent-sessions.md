# RFC 039: Sandboxed Agent Sessions

- **Status:** Proposed
- **Date:** 2026-12-19
- **Replaces:** [RFC 005](005-on-demand-workers.md) (on-demand workers), if
  accepted
- **Builds on:** [RFC 040](040-agent-sessions.md) (agent sessions), Spec 094
  (model gateway), Spec 095 (MCP servers on a worker), and Spec 105 (egress
  proxy)
- **Affected areas:** `spec` (step `sandbox:`), `ir` (sandbox fields of
  session records), `runtime` (sandbox dispatch), `service/worker` (sandbox
  supervisor), `service/coordinator` (class routing), `sandbox` (new: VMM
  drivers, guest init, guest protocol), `proto`, `api/v1`, `ui`, `desktop`
  (VZ helper), `specs`, `conformance`, and `docs`

## Summary

Let a root DAG-run on a local Dagu server hand work to an AI agent that runs
on a remote worker inside a virtual machine.

A step marked `sandbox:` runs in a VM on a worker that serves the named
class. When the step also names a session of
[RFC 040](040-agent-sessions.md), the VM belongs to that session: the
session's turns share it, and it is paused between them, with no way to
reach anything. Since RFC 040 keeps every turn's checkpoint on the server, a
VM is only a cache. A lost VM is rebuilt from the head checkpoint on any
worker that serves the class.

The VM has no network device. It reaches the model, MCP servers, listed
hosts, and the coordinator only through channels that the worker opens for
that VM, so what a sandbox can do is the list of those channels. The
worker's operator decides that list, not the DAG.

Linux workers use KVM with Firecracker. macOS workers use Apple's
Virtualization framework, which also runs macOS guests for Xcode and the iOS
Simulator.

## Problem statement

Dagu already runs a child DAG-run on a worker with `worker_selector`, and
keeps model keys in the coordinator (Spec 094). It does not separate an
agent from the worker it runs on:

- A step runs as the worker's user, in the worker's file system. It can read
  the worker's client certificate and act as the worker. RFC 005 states this
  under Peer credentials.
- Runs on one worker can read and signal each other's files and processes.
- Network limits are left to the deployment. Spec 105 says "Dagu does not
  check this section".

An agent cannot be trusted. A prompt, a repository file, a web page, or a
tool result can take control of it (Spec 094, Trust). A user who delegates
work to agents wants the agent to work on a remote machine without being
able to reach another run or the host.

## Goals

1. An agent and every process it starts run inside a hardware-virtualized
   guest. A compromised guest does not reach the worker host, its
   credentials, or another sandbox.
2. One VM per RFC 040 session, or per step for a step without a session.
3. A VM is a cache. Any turn can start in a new VM from the head checkpoint.
4. What a sandbox can reach is a short list set by the worker's operator,
   and each run records the list it ran under.
5. Dagu never runs a sandboxed step with weaker isolation than its class
   asks for.
6. On Linux, a new VM boots in about a second, and later turns of a session
   start without a boot.

## Non-goals

- Session semantics: conversations, turns, messages, questions, checkpoints,
  and retry. RFC 040 defines them.
- Running a root DAG-run itself in a sandbox. The root stays on the server.
- Protecting a sandbox from a compromised coordinator or server. They hold
  the keys (Spec 094).
- Keeping secrets that a class lets into a guest away from the agent.
- Isolation on hosts without hardware virtualization. The `isolation` field
  leaves room for a gVisor tier later.
- Windows workers.
- Autoscaling machines.

## Guarantees

- **G1.** The guest holds no worker certificate, claim token, model key, or
  MCP credential.
- **G2.** A Linux guest has no network device. Every byte that leaves it
  goes through a channel the supervisor opened for that VM.
- **G3.** The supervisor identifies a request by the channel it arrived on,
  never by what the request says.
- **G4.** Between turns the VM does not run and its channels are closed.
- **G5.** Data leaves a guest only as checkpoints of its own session and as
  the outputs and artifacts that the DAG declares.
- **G6.** A run records the isolation tier and the image, kernel, and class
  digests of every VM it used.
- **G7.** A class that asks for `vm` never runs a turn anywhere else.

## Threat model

### Parties

| Party | Trust |
| --- | --- |
| The server and the coordinator | Trusted. They hold the keys and the state |
| The worker supervisor | Trusted for the turns dispatched to it |
| The VMM process | Trusted to enforce the boundary, and confined in case it fails |
| Everything in the guest, Dagu's runner included | Not trusted from the agent's first command |
| A person with permission to run the DAG | Trusted |

### Threats and controls

| Threat | Control | What remains |
| --- | --- | --- |
| The agent escapes to the worker host | Hardware virtualization, a VMM with few devices, and the VMM confined by the jailer or the OS | A bug in KVM, the VMM, or the CPU |
| The agent acts as the worker | No worker credential in the guest (G1) | None |
| The agent reads another sandbox | One VM per session or step, with no shared writable disk or cache | CPU side channels on shared cores |
| The agent sends data to a host | No network device. Egress goes only to listed hosts | Data sent to listed hosts and to the model provider |
| The agent reaches an internal service | Egress refuses loopback, private, and link-local addresses unless an entry names one | None |
| The agent keeps acting while nobody watches | The VM is paused and its channels are closed between turns (G4) | None |
| The agent reports status for another run | The supervisor drops reports outside the VM's binding (G3), and the coordinator checks the lease | False results for its own run |
| The agent starts other runs | The supervisor refuses dispatch, poll, enrollment, and similar RPCs from a guest. Child runs stay in the guest | None |
| A crafted guest disk attacks the host's file system code | The supervisor never mounts a guest disk | None |

## Design

### Overview

```text
Local Dagu server (state of record, RFC 040 sessions and checkpoints)
        │  sandboxed step or turn (class, session, checkpoint)
        ▼
Coordinator ── model gateway, MCP gateway, secrets, leases
        │  existing worker RPCs
        ▼
Worker supervisor (holds the worker credential, runs no agent code)
  ├─ one vsock socket per VM: the identity of the caller
  ├─ forwards a fixed set of RPCs with the VM's binding
  ├─ egress filter
  └─ VMM (Firecracker under the jailer, or the Virtualization framework)
 ══════════════════ hardware virtualization ══════════════════
Guest VM
  init (PID 1) · dagu runner · agent CLI · step processes
  session workspace on the session disk
  no network device · no DNS · no worker credentials
```

### Terms

- **Class.** A named set of guest settings in the worker's configuration.
- **Supervisor.** The part of `dagu worker` that runs VMs.
- **Guest.** The VM and everything in it.
- **Session, turn, checkpoint, head.** As RFC 040 defines them.

### Isolation

A sandbox is as strong as the code an attacker must break to leave it.

- A shared kernel, as in containers or namespaces with seccomp and Landlock,
  exposes the host's system calls. Kernel bugs that let a process leave a
  container appear several times a year (CVE-2022-0185, CVE-2022-0847,
  CVE-2024-1086). One such bug gives the host.
- gVisor answers system calls in a user-space kernel and exposes few host
  calls. Its own code is large, and it is slow on the file-heavy work that
  coding agents do: git, compilers, package installs, and tests.
- A virtual machine gives the guest its own kernel. To reach the host, an
  attacker must break the CPU's virtualization, KVM, or the VMM's devices.

Dagu uses virtual machines:

| Worker host | VMM | Confinement of the VMM |
| --- | --- | --- |
| Linux with `/dev/kvm` | Firecracker | The jailer: its own user, chroot, PID and network namespaces, seccomp per thread, and a cgroup |
| macOS | Virtualization framework, through `dagu-vmm` | The framework's own sandboxed VM process |

Firecracker emulates few devices: network, block, vsock, balloon, entropy,
serial, and a minimal keyboard controller for reset. Dagu attaches block
devices and vsock only.

A class states `isolation: vm`. A worker that cannot provide it does not
serve the class and logs why at startup. `dagu sandbox check` reports the
same reason. A step for that class then waits, as a step whose
`worker_selector` matches no worker does today. Dagu never falls back to a
weaker tier.

### Supervisor and guest

The whole sandboxed step runs in the guest: the Dagu runner, every executor,
and every process. The alternative is to run the runner in the supervisor
and only the processes in the guest. That would put Dagu's in-process
executors, such as `http`, `sql`, `s3`, and `mail`, on the trusted host with
inputs that the agent can shape. An `http` step that reads an agent's output
would become a request from the worker's network.

The guest's runner speaks the worker's coordinator protocol over vsock. The
supervisor forwards these RPCs and refuses all others:

| Forwarded | Condition |
| --- | --- |
| `ReportStatus`, `StreamLogs`, `StreamArtifacts` | The DAG-run is the VM's current run, or a child that the guest runs in its own process |
| `RelayModelRequest` | As on a worker today (Spec 094) |
| `ListMCPTools`, `CallMCPTool` | As on a worker today (Spec 095) |
| `FetchSkillFiles`, `GetState`, `PutState`, `ListState`, `DeleteState` | Scoped to the VM's current run, as on a worker today |
| `ResolveSecretReference`, `ResolveConnectionToken` | Only references that the class lists under `secrets` |
| RFC 040 checkpoint RPCs | The VM's session |

The supervisor replaces the identity fields of each forwarded call with the
VM's binding: root run, session, turn, attempt, lease, and claim token. The
guest never sees the claim token.

`Poll`, `Dispatch`, `Enroll`, `RenewCertificate`, the invite and removal
RPCs, and every RPC not listed are refused. A `dag.run` step inside a
sandboxed run runs its child in the guest, as a worker runs a child in its
own process today. A child that sets `worker_selector` or `sandbox:` fails,
so a guest cannot start work outside its VM.

### Channels

A Linux guest has a loopback interface and no other network device. The
init process in the guest listens on loopback ports and joins each one to a
vsock port:

| Channel | In the guest | On the host |
| --- | --- | --- |
| coordinator | The Dagu runner's coordinator client | The supervisor's RPC filter |
| model | The relay on `127.0.0.1` (Spec 094) | The RPC filter, through `RelayModelRequest` |
| egress | `HTTPS_PROXY=http://127.0.0.1:<port>` | The supervisor's egress filter |
| control | init | The supervisor: start, flush, checkpoint, cancel |

The guest has no DNS server. A client behind `HTTPS_PROXY` passes the host
name in `CONNECT`. Raw sockets, UDP, and ICMP have no route out.

The egress filter accepts only `CONNECT host:port` whose target matches an
entry of the class's `egress` list. It resolves the name on the host and
refuses loopback, private, and link-local addresses unless the entry names
an address. It then connects directly, or through `egress.upstream`, a
Spec 105 proxy. Each decision is logged with the session and the turn.
Plain HTTP requests are refused.

Channels open when a turn starts and close when it ends.

### Classes

The worker's operator defines classes. A DAG names one and cannot change
it, since an agent may write DAGs.

```yaml
# worker configuration
sandbox:
  state_dir: /var/lib/dagu/sandbox
  slots: 8                      # VMs alive at once
  egress:
    upstream: ""                # optional Spec 105 proxy
  classes:
    coder:
      isolation: vm
      guest: linux
      image: sha256:9f2c…       # from `dagu sandbox image build`
      kernel: sha256:51d0…
      vcpus: 2
      memory: 4GiB
      disk: 20GiB
      egress: [github.com:443, registry.npmjs.org:443]
      secrets: []               # references the guest may resolve
      reset: session            # or turn
      idle_ttl: 15m
      max_turn: 30m
```

The worker reports the classes it serves and a digest of each. The
coordinator sends a sandboxed step only to a worker that serves its class.
A step's `worker_selector`, when set, must match as well.

The digest covers every field that changes what a guest can run or reach.
The session record of RFC 040 records the digest that each VM ran under.

### DAG syntax

```yaml
steps:
  - id: implement
    action: agent.run
    session: main
    sandbox: { class: coder }
    with:
      provider: claude
      prompt: "Fix issue ${params.ISSUE} and run the tests"

  - id: review
    action: human.task
    with:
      prompt: Review the change

  - id: revise
    action: agent.run
    session: main
    sandbox: { class: coder }
    with:
      provider: claude
      prompt: Address the review comments

  - id: push
    run: git apply ${steps.revise.outputs.patch} && git push
```

- `sandbox.class` is required.
- A step with `sandbox:` runs as a one-step child DAG-run in a VM of the
  class. With `session:`, the VM is the session's. Without it, the step gets
  a VM of its own, which ends with the step.
- A sandbox class is a placement of RFC 040. Every step that names the
  session must set the same class.
- A `dag.run` step with `sandbox:` must name a session, which RFC 040 does
  not allow on other `dag.run` steps. Its child DAG runs in the session's VM,
  and the child's session steps name the same session.
- Steps that only control the run, such as `human.task` and `wait`, reject
  `sandbox:`.

### VM lifecycle

The VM of a session follows the session's turns:

```text
(none) ──first turn──▶ starting ──▶ paused ⇄ running
                                       │
                          idle_ttl     ▼
                                    parked (no VM, checkpoints only)
                                       │ next turn
                                       ▼
                                    starting (restore, on any worker)
any state ── root DAG-run ends ──▶ ended
```

- **Starting.** The supervisor boots a VM from the class's image and kernel.
  It attaches the session disk and a read-only disk with the Dagu binary of
  the worker's version. The guest restores the head checkpoint, if there is
  one.
- **Running.** One turn runs, and the channels are open. A sandboxed
  `dag.run` step keeps the VM running for its whole child DAG-run.
- **Paused.** At the end of a turn, the guest flushes its disks and writes
  the RFC 040 checkpoint. The supervisor then closes the channels and pauses
  the VM. A paused VM uses no CPU and resumes in milliseconds.
- **Parked.** After `idle_ttl` without a turn, the VM is destroyed. A VM
  whose step waits for an answer from a person is parked after `idle_ttl`
  too, since RFC 040 turns never wait inside the VM.
- **Ended.** When the root DAG-run reaches a final status, the owning worker
  destroys the VM through the existing agent session cleanup jobs. A worker
  that misses the job destroys the VM at `idle_ttl`.

A worker that restarts destroys every VM it finds in `state_dir`. RFC 040
retries their turns from checkpoints.

The VM's disks:

| Device | Content | Mode |
| --- | --- | --- |
| root | The class's image | Read-only, shared by all VMs |
| tools | The `dagu` binary and init of the worker's version | Read-only |
| session | An overlay on `/`, the session workspace, and the home directory | Read-write, a sparse file of `disk` size |

#### Reset modes

- `reset: session` keeps the VM between turns, paused.
- `reset: turn` destroys the VM after each turn and restores the next turn
  from the checkpoint. Nothing outside a checkpoint survives a turn, and
  builds start with empty caches every turn.

Both modes give the RFC 040 contract. `session` only adds caches.

### Checkpoints in a guest

The guest writes the RFC 040 checkpoint, since only it can read its disks.
The supervisor checks each block against its digest and the RFC 040 limits,
then forwards the blocks the server does not have. It never mounts a guest
disk on the host, which would expose the host's file system code to a
crafted disk. To restore, the supervisor sends the head checkpoint's blocks
to the new guest over the control channel.

A checkpoint's content reaches only later VMs of the same session and RFC
040's `outputs.patch`.

### Retry in a guest

RFC 040 retries a turn from the checkpoint at its start. On a file system
with reflink copies (XFS, Btrfs, APFS), the supervisor copies the session
disk before each turn starts, while the VM is paused. A retry on the same
worker boots from that copy and keeps the caches of that moment. Otherwise,
or on another worker, the retry restores the checkpoint.

### Images

`dagu sandbox image build --from <OCI reference>` converts an image into a
read-only ext4 root file system and prints its digest. Dagu publishes a base
image with git, common language runtimes, and the agent CLIs, and a guest
kernel for each release and architecture. The Dagu binary is not part of an
image. The tools disk carries the worker's own build, so images do not
change with Dagu releases.

### macOS workers

A signed helper, `dagu-vmm`, holds the `com.apple.security.virtualization`
entitlement and runs VMs for the supervisor over a Unix socket. It creates,
starts, pauses, resumes, saves, restores, and stops the VMs that the
supervisor describes, and joins their vsock ports to Unix sockets. It ships
with Dagu Desktop and with the macOS release, together with the Linux Dagu
binary for the tools disk. `dagu` itself needs no entitlement and no cgo.

#### Linux guests

Linux guests work as they do on Linux workers, with the same images.

#### macOS guests

`guest: macos` runs Xcode, `xcodebuild`, and the iOS Simulator. The
Simulator runs as macOS processes in the guest and needs no nested
virtualization.

A process sandbox cannot contain this work. `CoreSimulatorService`, launchd,
and other daemons act for the caller over XPC, outside its process tree.
Only a VM gives each session its own daemons and keychain.

Constraints that shape the design:

- macOS guests need Apple silicon.
- The macOS license allows at most two macOS guests at once on a host, and
  the framework enforces that limit. A worker keeps at most two macOS VMs
  alive. Others park.
- A cold start takes tens of seconds. Parking saves the VM's state to the
  worker's disk, and restoring it takes seconds. Saved state stays on the
  worker and is a cache.
- The session disk is an APFS clone of a prepared image with Xcode and
  Simulator runtimes. It is created at once and grows by what the session
  writes.
- The guest's macOS version is not newer than the host's.
- The graphics device is attached only when the class sets `gpu: true`,
  since it adds attack surface. The Simulator needs it.
- Apple frameworks follow the system's network configuration rather than
  `HTTPS_PROXY`, and treat a system without a network interface as offline.
  A macOS guest therefore gets one network device whose other end is a file
  handle. On the host, a network stack in its own process holds the handle.
  It answers DNS only for names on the `egress` list, with addresses it
  assigns, and passes connections to those addresses to the egress filter by
  name. It reaches nothing else.
- Signing identities, provisioning profiles, App Store Connect keys, and
  Apple accounts do not belong in a guest. Simulator builds use ad hoc
  signing. Device builds, archives, notarization, and uploads run in local
  steps that read `outputs.patch`.

### API and CLI

The session API of RFC 040 covers conversations, messages, patches, and
restarts. This RFC adds:

| Endpoint | Purpose |
| --- | --- |
| `GET …/sessions/{session}/sandbox` | Read the class, digests, isolation tier, worker, VM state, and egress log |
| `POST …/sessions/{session}/sandbox/reset` | Destroy the VM. The next turn restores the head checkpoint |

```sh
dagu sandbox check                     # tier, VMM, KVM or framework, classes served
dagu sandbox image build --from <ref>  # build a root image
```

### UI

A sandboxed step shows its class, isolation tier, worker, VM state, and
counts of allowed and refused egress. The RFC 040 session panel gains the
guest's settings and digests and the egress log. A refusal shows the rule
that caused it.

## Failure behavior

| Event | Result |
| --- | --- |
| No worker serves the class | The step waits, as a step whose `worker_selector` matches no worker does. The step shows the reason |
| Egress refused | The client in the guest gets `403`. The step log and session panel show `denied <host>:<port>: not in class <name>` |
| Guest out of memory | The turn fails with `sandbox out of memory (<memory>)` |
| Session disk full | The turn fails with `sandbox disk quota (<disk>) reached` |
| A turn exceeds `max_turn` | The turn is cancelled and fails, naming the limit |
| Worker lost during a turn | The lease ends, and RFC 040 retries the turn from its starting checkpoint on a worker that serves the class |
| VM fails to boot | The turn fails with the VMM's error. The session stays parked |
| A guest reports status for another run | The report is dropped and logged with the session |

## Observability

The RFC 040 session record gains, for each VM:

- the isolation tier, the VMM and its version;
- the image, kernel, and class digests;
- the channels that each turn opened;
- the worker that ran it;
- when it started and ended, and why it ended.

Model requests keep their Spec 094 audit lines. Egress decisions are logged
with the session and the turn. MCP calls keep their audit lines.

## Performance

- **Per turn.** RFC 040's checkpoint, plus resuming and pausing a VM. Cost
  grows with turns, not with DAGs, stored runs, or open tabs.
- **When it stops.** A paused VM uses no CPU. VMs are destroyed after
  `idle_ttl` and when the root run ends.
- **Start.** Firecracker reaches the guest's user space in about 125 ms, with
  under 5 MiB of VMM memory. Later turns resume a paused VM in milliseconds.
- **Memory.** Each live VM holds its `memory` until it is parked. `slots`
  bounds the total.
- **Disk.** Images are shared and read-only. A session disk holds only what
  the session wrote.
- **Idle cost.** One timer per live VM, for `idle_ttl`. No scan, ticker, or
  file watcher. A worker reads `state_dir` once at startup.
- **Request and SSE paths.** Sandbox fields are read with the session record
  of RFC 040, when a page asks for it.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `sandbox:` is a new step field. An older binary rejects a step with an
  unknown field, so it never runs a sandboxed step without a sandbox.
- A worker of an older release reports no classes and receives no sandboxed
  steps.
- Sandbox fields are new fields of RFC 040's session record. Older binaries
  ignore them.
- RFC 005 is replaced, and its launcher is not built.

Phases:

1. Linux workers with Firecracker. A VM per step, no network device, the
   coordinator and model channels, and the egress filter. This phase needs
   no RFC 040 session.
2. Session VMs, after RFC 040's first phase: paused between turns, parked
   after `idle_ttl`, restored on any worker, both `reset` modes, and copies
   for retry.
3. macOS workers with Linux guests.
4. macOS guests for Xcode and the iOS Simulator.

## Security

- **Subscription sign-in.** Spec 093 does not relay subscription tokens. A
  `claude` or `codex` CLI signed in with a subscription must hold its token
  in the guest, where the agent can read it. The `egress` list limits where
  the token can go. Every VM of a class that lets such a token in shows that
  it does. Model connections with API keys keep the keys out of the guest.
- **Secrets that a class lets in.** The agent can read them.
- **Tools that the provider runs**, such as web fetch, reach hosts outside
  the `egress` list, as Spec 094 notes.
- **Side channels.** VMs on shared cores can leak data through CPU side
  channels. Hosts that run VMs of different trust should disable SMT or use
  core scheduling, and keep microcode and kernels current.
- **Closed VMM on macOS.** The Virtualization framework cannot be audited.
  Its vendor is already the vendor of the host OS.
- **Coordinator.** A compromised coordinator controls every VM. This is out
  of scope, as in Spec 094.

## Verification and acceptance criteria

- A sandboxed step cannot read the worker's certificate, claim token, or
  data directory. Connecting to any address other than the loopback channels
  fails.
- A DNS lookup in a Linux guest fails. `CONNECT` to a listed host succeeds.
  `CONNECT` to an unlisted host or to a private address behind a listed
  name, and any plain HTTP request, get `403` and a log entry.
- Two root runs that both name `main` get different VMs.
- Two steps of one root run that name `main` run in the same VM when the
  first one's VM is still alive.
- A process started by a turn makes no progress while the session waits for
  its next turn.
- With `reset: turn`, a file that one turn writes outside the checkpoint's
  paths is absent in the next turn.
- Killing the owning worker during a turn resumes the turn on another worker
  from its starting checkpoint.
- A worker without `/dev/kvm` does not serve a class with `isolation: vm`,
  and `dagu sandbox check` says why.
- A report from a guest that names another DAG-run is dropped. `Dispatch`
  and `Poll` from a guest are refused.
- After the root run ends, the session's VMM processes and session disk are
  gone.
- No model key appears in the guest's environment, files, or memory during
  a relayed request.
- On macOS, the same tests pass for Linux guests. A macOS guest builds an
  app and runs a Simulator UI test, with egress limited to its list.

Conformance tests need runners with `/dev/kvm`. The macOS tests need Apple
silicon runners.

## Alternatives considered

- **A container per task (RFC 005).** Every sandbox shares one kernel, and
  the launcher holds a container daemon's socket.
- **gVisor as the main boundary.** Fewer host calls, but a large kernel of
  its own and slow file-heavy work. It remains a possible tier for hosts
  without hardware virtualization.
- **Kata Containers.** VMs behind a container runtime. It brings containerd,
  a shim, and an agent of its own for features that Dagu does not use.
- **A network device with host firewall rules.** Filters must be written and
  kept correct, and DNS stays open. With no device there is nothing to
  filter.
- **The runner in the supervisor.** In-process executors would run on the
  host with inputs from the agent.
- **A new VM for every turn by default.** Whatever took control of the agent
  stays in its conversation, so a fresh VM removes little within a session,
  and every cache is lost. It is offered as `reset: turn`.
- **Whole session disks as checkpoints.** Gigabytes of caches would go to
  the server every turn.
- **Mounting the guest disk on the host to read checkpoints.** It exposes the
  host's file system code to a crafted disk.
- **Seatbelt or separate users on macOS.** System daemons act outside the
  process tree over XPC.

## Consequences

- Dagu ships and updates a guest kernel, a base image, and a signed macOS
  helper.
- The worker gains a privileged part: access to `/dev/kvm` and the jailer on
  Linux, and the helper on macOS.

## Open questions

1. How often the guest kernel and base image are rebuilt for security fixes,
   and which upstream kernel configuration they follow.
2. Whether vsock works in macOS guests, or their channels must also pass
   through the network stack.
3. Whether VM state saved by the Virtualization framework restores after a
   host reboot or an OS update.
4. An interactive shell into a VM for people: its transport, and how to keep
   a guest from attacking the person's terminal.
5. Repositories that an agent clones inside the guest make the first
   checkpoint large. Whether to bring them in through the workspace bundle
   instead.
6. Copies at the start of each turn on file systems without reflink.
