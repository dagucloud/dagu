# RFC 039: Sandboxed Agent Sessions

- **Status:** Proposed
- **Date:** 2026-12-19
- **Replaces:** [RFC 005](005-on-demand-workers.md) (on-demand workers), if
  accepted
- **Builds on:** Spec 067 (harness session continuation), Spec 094 (model
  gateway), Spec 095 (MCP servers on a worker), Spec 105 (egress proxy), and
  [RFC 027](027-retry-child-steps-while-root-runs.md) (requests to a running
  root)
- **Affected areas:** `spec` (step `sandbox:`), `ir` (session records),
  `runtime` (turn dispatch, retry), `service/worker` (sandbox supervisor),
  `service/coordinator` (class routing, checkpoints), `sandbox` (new: VMM
  drivers, guest init, guest protocol), `agentcli` (provider state paths),
  `proto`, `api/v1`, `ui`, `desktop` (VZ helper), `specs`, `conformance`,
  and `docs`

## Summary

Let a root DAG-run on a local Dagu server hand work to an AI agent that runs
on a remote worker inside a virtual machine, while every piece of state that
matters stays on the server.

A step marked `sandbox:` runs in a session: one VM with one agent
conversation and one workspace, shared by the steps of the same root run
that name it. Between turns the VM is paused and can reach nothing. After
every turn the worker sends a checkpoint of the conversation and the changed
files to the server. A lost VM is rebuilt from the last checkpoint on any
worker that serves the session's class.

The VM has no network device. It reaches the model, MCP servers, listed
hosts, and the coordinator only through channels that the worker opens for
that VM, so what a session can do is the list of those channels. The
worker's operator decides that list, not the DAG.

Linux workers use KVM with Firecracker. macOS workers use Apple's
Virtualization framework, which also runs macOS guests for Xcode and the iOS
Simulator.

## Problem statement

Dagu already runs a child DAG-run on a worker with `worker_selector`, keeps
model keys in the coordinator (Spec 094), and resumes an ACP session by ID
(Spec 067). It does not separate an agent from the worker it runs on:

- A step runs as the worker's user, in the worker's file system. It can read
  the worker's client certificate and act as the worker. RFC 005 states this
  under Peer credentials.
- Runs on one worker can read and signal each other's files and processes.
- Network limits are left to the deployment. Spec 105 says "Dagu does not
  check this section".
- An agent session lives on the worker that started it. When that worker or
  container goes away, the session is gone. RFC 005 lists resuming it as a
  non-goal.

An agent cannot be trusted. A prompt, a repository file, a web page, or a
tool result can take control of it (Spec 094, Trust). A user who delegates
work to agents wants three things that the current design cannot give
together: the agent works on a remote machine, the workflow and its state
stay on the user's server, and one run cannot reach another run or the
host.

## Goals

1. An agent and every process it starts run inside a hardware-virtualized
   guest. A compromised guest does not reach the worker host, its
   credentials, or another session.
2. One session per root DAG-run and session name. Steps that name the same
   session share its VM, conversation, and workspace. Nothing is shared
   across root runs.
3. The server holds the state needed to continue a session. A VM is a cache
   and can be lost at any turn boundary without losing work.
4. A person can send a message to a session while the workflow runs, and
   answer the agent's questions.
5. A retry starts a turn again from the state the turn started with.
6. What a session can reach is a short list set by the worker's operator,
   and each run records the list it ran under.
7. Dagu never runs a sandboxed step with weaker isolation than its class
   asks for.
8. On Linux, the VM of a new session boots in about a second, and later
   turns start without a boot.

## Non-goals

- Running a root DAG-run itself in a sandbox. The root stays on the server.
- Protecting a session from a compromised coordinator or server. They hold
  the keys (Spec 094).
- Keeping secrets that a class lets into a guest away from the agent.
- Sessions that outlive their root DAG-run. See
  [Open questions](#open-questions).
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
- **G5.** Data leaves a session only as checkpoints, which return to the
  same session, and as the outputs and artifacts that the DAG declares.
- **G6.** A turn starts from a checkpoint that the server holds, or from a
  warm VM whose state descends from that checkpoint.
- **G7.** A run records the isolation tier and the image, kernel, and class
  digests of every session it used.
- **G8.** A class that asks for `vm` never runs a turn anywhere else.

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
| The agent reads another session | One VM per session, with no shared writable disk or cache | CPU side channels on shared cores |
| The agent sends data to a host | No network device. Egress goes only to listed hosts | Data sent to listed hosts and to the model provider |
| The agent reaches an internal service | Egress refuses loopback, private, and link-local addresses unless an entry names one | None |
| The agent keeps acting while nobody watches | The VM is paused and its channels are closed between turns (G4) | None |
| The agent reports status for another run | The supervisor drops reports outside the VM's binding (G3), and the coordinator checks the lease | False results for its own run |
| The agent starts other runs | The supervisor refuses dispatch, poll, enrollment, and similar RPCs from a guest. Child runs stay in the guest | None |
| A crafted guest disk attacks the host's file system code | The supervisor never mounts a guest disk | None |
| A checkpoint carries an injection into a later turn | Checkpoints return only to the same session (G5) | The session stays under the agent's influence |

## Design

### Overview

```text
Local Dagu server (state of record)
  root DAG-run ── session records ── checkpoints
        │  turn = child DAG-run (class, session, checkpoint)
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
  /workspace on the session disk
  no network device · no DNS · no worker credentials
```

### Terms

- **Class.** A named set of guest settings in the worker's configuration.
- **Session.** One VM, one agent conversation per provider, and one
  workspace, keyed by root DAG-run and session name.
- **Turn.** One unit of work in a session: a step with `sandbox:`, or a
  message from a person.
- **Checkpoint.** The files of a session that survive a turn, stored on the
  server.
- **Supervisor.** The part of `dagu worker` that runs VMs.
- **Guest.** The VM and everything in it.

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
same reason. A turn for that class then waits, as a turn whose
`worker_selector` matches no worker does today. Dagu never falls back to a
weaker tier.

### Supervisor and guest

The whole turn runs in the guest: the Dagu runner, every executor, and every
process. The alternative is to run the runner in the supervisor and only the
processes in the guest. That would put Dagu's in-process executors, such as
`http`, `sql`, `s3`, and `mail`, on the trusted host with inputs that the
agent can shape. An `http` step that reads an agent's output would become a
request from the worker's network.

The guest's runner speaks the worker's coordinator protocol over vsock. The
supervisor forwards these RPCs and refuses all others:

| Forwarded | Condition |
| --- | --- |
| `ReportStatus`, `StreamLogs`, `StreamArtifacts` | The DAG-run is the turn's run, or a child that the guest runs in its own process |
| `RelayModelRequest` | As on a worker today (Spec 094) |
| `ListMCPTools`, `CallMCPTool` | As on a worker today (Spec 095) |
| `FetchSkillFiles`, `GetState`, `PutState`, `ListState`, `DeleteState` | Scoped to the turn's run, as on a worker today |
| `ResolveSecretReference`, `ResolveConnectionToken` | Only references that the class lists under `secrets` |
| Checkpoint RPCs | The turn's session |

The supervisor replaces the identity fields of each forwarded call with the
VM's binding: root run, session, turn, attempt, lease, and claim token. The
guest never sees the claim token.

`Poll`, `Dispatch`, `Enroll`, `RenewCertificate`, the invite and removal
RPCs, and every RPC not listed are refused. A `dag.run` step inside a
sandboxed run runs its child in the guest, as a worker runs a child in its
own process today. A child that sets `worker_selector` or `sandbox:` fails,
so a guest cannot start work outside its VM.

The supervisor never mounts a guest disk on the host. Files leave the guest
only as bytes that the guest sends, checked against their digests and size
limits.

### Channels

A Linux guest has a loopback interface and no other network device. The
init process in the guest listens on loopback ports and joins each one to a
vsock port:

| Channel | In the guest | On the host |
| --- | --- | --- |
| coordinator | The Dagu runner's coordinator client | The supervisor's RPC filter |
| model | The relay on `127.0.0.1` (Spec 094) | The RPC filter, through `RelayModelRequest` |
| egress | `HTTPS_PROXY=http://127.0.0.1:<port>` | The supervisor's egress filter |
| control | init | The supervisor: start a turn, flush, checkpoint, cancel |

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
  slots: 8                      # sessions with a live VM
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
      checkpoint_max: 256MiB
```

The worker reports the classes it serves and a digest of each. The
coordinator sends a turn only to a worker that serves its class. A step's
`worker_selector`, when set, must match as well.

The digest covers every field that changes what a guest can run or reach.
Each session records the digest it ran under.

### DAG syntax

```yaml
steps:
  - id: implement
    action: agent.run
    sandbox: { class: coder, session: main }
    with:
      provider: claude
      prompt: "Fix issue ${params.ISSUE} and run the tests"

  - id: review
    action: human.task
    with:
      prompt: Review the change

  - id: revise
    action: agent.run
    sandbox: { class: coder, session: main }
    with:
      provider: claude
      prompt: Address the review comments

  - id: push
    run: git apply ${steps.revise.outputs.patch} && git push
```

- `sandbox.class` is required. `sandbox.session` is optional.
- A step with `sandbox:` runs as a one-step child DAG-run in the session. A
  `dag.run` step with `sandbox:` runs its child DAG in the session.
- A step without `session` gets a session of its own, which ends with the
  step.
- A session name is scoped to the root DAG-run. A child DAG that names
  `main` uses the root's `main`.
- Each step with `sandbox:` publishes `outputs.patch`: a path on the server
  to the diff between the session's base and the checkpoint that the turn
  produced.
- In a session, Dagu sets the provider session of each agent turn. A step
  that also sets `with.session` is a validation error.
- Steps that only control the run, such as `human.task` and `wait`, reject
  `sandbox:`.

### Sessions

#### Key and record

A session is keyed by its root DAG-run and its name. Its record is stored
with the root DAG-run and updated by compare-and-swap, as manual status
changes are today. The record is the only place that holds session state:
the class and its digest, the isolation tier, the owning worker, the VM
state, the provider session ID of each provider, the turns with their
branches, the queue of pending turns, and the head checkpoint. Node status
refers to turns by ID.

#### Lifecycle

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
  the worker's version, then restores the head checkpoint, if there is one.
- **Running.** One turn runs, and the channels are open.
- **Paused.** At the end of a turn, the guest flushes its disks, the
  supervisor takes the checkpoint, closes the channels, and pauses the VM. A
  paused VM uses no CPU and resumes in milliseconds.
- **Parked.** After `idle_ttl` without a turn, the VM is destroyed. A VM
  paused while the agent waits for an answer is parked after `idle_ttl` too.
- **Ended.** When the root DAG-run reaches a final status, the owning worker
  destroys the VM through the existing agent session cleanup jobs. A worker
  that misses the job destroys the VM at `idle_ttl`.

A worker that restarts destroys every VM it finds in `state_dir`. Their
turns are retried from checkpoints.

The VM's disks:

| Device | Content | Mode |
| --- | --- | --- |
| root | The class's image | Read-only, shared by all VMs |
| tools | The `dagu` binary and init of the worker's version | Read-only |
| session | An overlay on `/`, plus `/workspace` and the home directory | Read-write, a sparse file of `disk` size |

`/workspace` starts as the workspace bundle of the session's first turn.
Later turns use the session's workspace. Their bundles supply only the DAG
definition.

#### Reset modes

- `reset: session` keeps the VM between turns, paused.
- `reset: turn` destroys the VM after each turn and restores the next turn
  from the checkpoint. Nothing outside a checkpoint survives a turn, and
  builds start with empty caches every turn.

Both modes promise the same thing. `session` only adds caches. See
[Contract](#contract).

### Checkpoints

#### Content

A checkpoint is a manifest of paths, with their modes and content digests,
plus the content that those digests name. It covers:

- `/workspace`, without the paths that a `.gitignore` of a repository under
  it ignores;
- the paths where each provider keeps its sessions, as the provider declares
  them in `agentcli`. For example, `~/.claude/projects` for `claude` and
  `~/.codex/sessions` for `codex`.

The conversation and the files are saved together. A conversation restored
without its files would describe changes that are not there.

Caches, installed packages, and running processes are not part of a
checkpoint.

#### When and where

The guest writes a checkpoint at the end of every turn, after a
cancellation, and before the VM is parked. The supervisor checks the
digests and `checkpoint_max`, then uploads the checkpoint through the
coordinator, which stores the manifest and content with the root DAG-run.
Content is addressed by digest, so a file unchanged since an earlier
checkpoint is neither sent nor stored again. Checkpoints are deleted with
the DAG-run.

A turn whose checkpoint exceeds `checkpoint_max` fails and names the size
and the largest paths.

#### Contract

Only a checkpoint is promised to survive a turn. Anything else in a VM is a
cache that may be gone at any turn boundary. A warm VM is an optimization
that does not change this. An agent must work in a fresh VM with the
checkpoint restored, just as a build must work on a fresh CI runner.

#### Data flow

The content of a checkpoint goes only to later VMs of the same session and
to `outputs.patch`. The server does not interpret it, except to render the
patch.

### Turns

#### Sources

| Source | Created by | Recorded as |
| --- | --- | --- |
| A step with `sandbox:` | The runner of the step's DAG-run | A child DAG-run of that step |
| A message from a person | `POST …/sandbox-sessions/{session}/turns` | A child DAG-run of the root |

A message turn runs the provider, model, and connection of the session's
latest agent turn. A session with no agent turn refuses messages. A message
turn does not change the root run's status.

#### One at a time

A session runs one turn at a time. A new turn is appended to the queue in
the session record. It starts when a compare-and-swap moves it from the
queue to `active`. The coordinator, which records the end of each turn,
dispatches the next queued turn. Parallel branches that name one session
therefore run one after another.

A message with `interrupt: true` cancels the active turn and runs next. The
cancelled turn ends with a checkpoint of its state.

#### Dispatch

The turn's task carries the class, the session key, and the checkpoint to
restore. When the session's owning worker has a fresh heartbeat, the task
goes to that worker with `target_worker_id`, so its paused VM is reused.
Otherwise any worker that serves the class takes the task and restores the
checkpoint.

#### Questions from the agent

The agent's questions and permission requests use the existing interaction
path. The turn waits, with its VM paused and the agent's process kept in
memory. The answer is stored through `agent-interactions/{id}/respond`, and
the run resumes on the owning worker. If the VM was parked meanwhile, the
turn starts again from its starting checkpoint, and the agent may ask again.

### Retry

A retry repeats a turn from the state the turn started with. It does not
carry over anything that the failed attempt did.

```text
c0 ─t1─▶ c1 ─t2─▶ c2 ─t3─▶ ✗          (attempt 1, kept as a branch)
                       └─t3─▶ c3      (attempt 2)
```

| Retry | Starts from |
| --- | --- |
| `retry_policy` of a step with `sandbox:` | The checkpoint at the start of the turn |
| A worker lost during a turn | The checkpoint at the start of the turn |
| A manual retry of a step, with or without downstream steps | The checkpoint before the earliest turn that the retry runs again. Later turns move to the old branch |
| A retry of a DAG-run that has ended | As for a manual retry. The session is restored from checkpoints |

- Each attempt is kept on its branch with its conversation, logs, and patch.
  The UI asks for confirmation when a retry moves turns that a person sent.
- On a file system with reflink copies (XFS, Btrfs, APFS), the supervisor
  copies the session disk before each turn starts, while the VM is paused. A
  retry on the same worker boots from that copy and keeps the caches of that
  moment. Otherwise, or on another worker, the retry restores the
  checkpoint.
- Steps inside a sandboxed `dag.run` child retry as they do today, inside
  the turn.
- A retry does not undo what reached the outside: requests to listed hosts
  and the cost of model calls. Side effects outside the session belong in
  local steps that read `outputs.patch`.
- `agent-session/restart` keeps its meaning: a new conversation in the same
  workspace.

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
  the framework enforces that limit. A worker keeps at most two macOS
  sessions with a live VM. Others park.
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

| Endpoint | Purpose |
| --- | --- |
| `GET /dag-runs/{name}/{dagRunId}/sandbox-sessions` | List the sessions of a root run |
| `GET …/sandbox-sessions/{session}` | Read the record: state, worker, class digest, isolation, turns, and queue |
| `POST …/sandbox-sessions/{session}/turns` | Send a message, optionally with `interrupt`. Returns `409` when the session has ended |
| `GET …/sandbox-sessions/{session}/checkpoints/{id}/patch` | Read the patch of a checkpoint |
| `POST …/sandbox-sessions/{session}/reset` | Destroy the VM. The next turn restores the checkpoint |

Sending a message needs permission to run the DAG and writes an audit entry.

```sh
dagu sandbox check                     # tier, VMM, KVM or framework, classes served
dagu sandbox image build --from <ref>  # build a root image
dagu sandbox session send <root-run> <session> "<message>"
dagu sandbox session diff <root-run> <session>
dagu sandbox session show <root-run> <session>
```

### UI

A step with `sandbox:` shows its class, isolation tier, worker, session, VM
state, and counts of allowed and refused egress. A session panel shows:

- the conversation across turns, from steps and from people;
- the patch of the head checkpoint;
- the guest's settings and digests;
- the egress log;
- a field to send a message.

A refusal shows the rule that caused it.

## Failure behavior

| Event | Result |
| --- | --- |
| No worker serves the class | The turn waits, as a turn whose `worker_selector` matches no worker does. The step shows the reason |
| Egress refused | The client in the guest gets `403`. The step log and session panel show `denied <host>:<port>: not in class <name>` |
| Guest out of memory | The turn fails with `sandbox out of memory (<memory>)` |
| Session disk full | The turn fails with `sandbox disk quota (<disk>) reached` |
| A turn exceeds `max_turn` | The turn is cancelled and fails, naming the limit |
| Checkpoint over `checkpoint_max` | The turn fails, naming the size and the largest paths |
| Worker lost during a turn | The lease ends. The turn is retried from its starting checkpoint on a worker that serves the class. The run records the interruption |
| VM fails to boot | The turn fails with the VMM's error. The session stays parked |
| A guest reports status for another run | The report is dropped and logged with the session |
| Session ended | Messages get `409`. Retries restore from checkpoints |

## Observability

Each session record holds:

- the isolation tier, the VMM and its version;
- the image, kernel, and class digests;
- the channels that each turn opened;
- the worker of each turn;
- the start and end of each VM, and why each VM ended.

Model requests keep their Spec 094 audit lines. Egress decisions are logged
with the session and the turn. MCP calls keep their audit lines.

## Performance

- **Per turn.** One child DAG-run, one checkpoint upload through the
  coordinator, and a few writes of the session record. The cost grows with
  the number of turns, not with the number of DAGs, stored runs, or open
  tabs.
- **When it stops.** A paused VM uses no CPU. VMs are destroyed after
  `idle_ttl` and when the root run ends.
- **Start.** Firecracker reaches the guest's user space in about 125 ms, with
  under 5 MiB of VMM memory. Later turns resume a paused VM in milliseconds.
- **Memory.** Each live VM holds its `memory` until it is parked. `slots`
  bounds the total.
- **Disk.** Images are shared and read-only. A session disk holds only what
  the session wrote.
- **Bytes sent and stored.** Per turn, the content that changed since the
  previous checkpoint, capped by `checkpoint_max`. Content seen before is
  neither sent nor stored. Storage per run is the distinct content of its
  sessions.
- **Idle cost.** One timer per live session, for `idle_ttl`. No scan, ticker,
  or file watcher. A worker reads `state_dir` once at startup.
- **Request and SSE paths.** Session records are read when a page asks for
  them. A change to a session sends one invalidation on its run's topic.
- **Upgrade.** No index change or migration.

## Compatibility and rollout

- `sandbox:` is a new step field. An older binary rejects a step with an
  unknown field, so it never runs a sandboxed step without a sandbox.
- A worker of an older release reports no classes and receives no turns.
- Session records and checkpoints are new files kept with the root DAG-run.
  Older binaries ignore them. After a downgrade, such runs stay readable,
  and a retry of one fails validation.
- RFC 005 is replaced, and its launcher is not built.

Phases:

1. Linux workers with Firecracker. Sessions scoped to the root run, paused
   between turns, with no network device, the coordinator and model
   channels, the egress filter, and both `reset` modes.
2. Checkpoints, restore on any worker, parking after `idle_ttl`, retry from
   checkpoints, and `outputs.patch`.
3. Message turns, interruption, the session API, the CLI, and the UI panel.
4. macOS workers with Linux guests.
5. macOS guests for Xcode and the iOS Simulator.

## Security

- **Subscription sign-in.** Spec 093 does not relay subscription tokens. A
  `claude` or `codex` CLI signed in with a subscription must hold its token
  in the guest, where the agent can read it. The `egress` list limits where
  the token can go. Every session of a class that lets such a token in shows
  that it does. Model connections with API keys keep the keys out of the
  guest.
- **Secrets that a class lets in.** The agent can read them.
- **Tools that the provider runs**, such as web fetch, reach hosts outside
  the `egress` list, as Spec 094 notes.
- **Side channels.** VMs on shared cores can leak data through CPU side
  channels. Hosts that run sessions of different trust should disable SMT or
  use core scheduling, and keep microcode and kernels current.
- **Closed VMM on macOS.** The Virtualization framework cannot be audited.
  Its vendor is already the vendor of the host OS.
- **Coordinator.** A compromised coordinator controls every session. This is
  out of scope, as in Spec 094.

## Verification and acceptance criteria

- A sandboxed step cannot read the worker's certificate, claim token, or
  data directory. Connecting to any address other than the loopback channels
  fails.
- A DNS lookup in a Linux guest fails. `CONNECT` to a listed host succeeds.
  `CONNECT` to an unlisted host or to a private address behind a listed
  name, and any plain HTTP request, get `403` and a log entry.
- Two root runs that both name `main` get different VMs. A file written in
  one is absent in the other.
- Two steps of one root run that name `main` see each other's files, and
  the second agent turn continues the first one's conversation.
- A process started by a turn makes no progress while the session waits for
  its next turn.
- With `reset: turn`, a file that one turn writes outside the checkpoint
  paths is absent in the next turn.
- Killing the owning worker during a turn resumes the turn on another worker
  from its starting checkpoint, and the run records the interruption.
- A second attempt under `retry_policy` does not see a file written by the
  failed first attempt.
- A manual retry of an earlier step moves later turns to a branch, and they
  stay readable.
- A worker without `/dev/kvm` does not serve a class with `isolation: vm`,
  and `dagu sandbox check` says why.
- A report from a guest that names another DAG-run is dropped. `Dispatch`
  and `Poll` from a guest are refused.
- After the root run ends, the session's VMM processes and session disk are
  gone.
- No model key appears in the guest's environment, files, or memory during
  a relayed request.
- A message sent while a turn runs waits for that turn to end. With
  `interrupt`, it cancels the turn.
- On macOS, the same tests pass for Linux guests. A macOS guest builds an
  app and runs a Simulator UI test, with egress limited to its list.

Conformance tests need runners with `/dev/kvm`. The macOS tests need Apple
silicon runners.

## Alternatives considered

- **A container per task (RFC 005).** Every session shares one kernel, and
  the launcher holds a container daemon's socket. Sessions stay bound to one
  container.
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
- **Keeping only the latest checkpoint.** A retry needs the state at the
  start of each turn.
- **Whole session disks as checkpoints.** Gigabytes of caches would go to
  the server every turn.
- **Mounting the guest disk on the host to read checkpoints.** It exposes the
  host's file system code to a crafted disk.
- **Letting the agent push or deploy.** Retries would repeat side effects,
  and credentials would enter the guest. Local steps act once on
  `outputs.patch`.
- **Seatbelt or separate users on macOS.** System daemons act outside the
  process tree over XPC.

## Consequences

- Dagu ships and updates a guest kernel, a base image, and a signed macOS
  helper.
- The worker gains a privileged part: access to `/dev/kvm` and the jailer on
  Linux, and the helper on macOS.
- The coordinator carries checkpoint uploads as well as model streams.
- Agent work survives the loss of a worker, and a turn can be retried after
  its run has ended.

## Open questions

1. How often the guest kernel and base image are rebuilt for security fixes,
   and which upstream kernel configuration they follow.
2. Whether vsock works in macOS guests, or their channels must also pass
   through the network stack.
3. Whether VM state saved by the Virtualization framework restores after a
   host reboot or an OS update.
4. Sessions that span root runs, for long-lived agents: what carries over,
   and who may start one.
5. An interactive shell into a session for people: its transport, and how
   to keep a guest from attacking the person's terminal.
6. Repositories that an agent clones inside the guest make the first
   checkpoint large. Whether to bring them in through the workspace bundle
   instead.
7. Copies at the start of each turn on file systems without reflink.
8. Limits on checkpoint traffic through the coordinator with many concurrent
   sessions.
