# RFC 049: Dagu Mesh

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 012](012-node-inventory.md) (nodes and labels),
  [RFC 013](013-node-targeting.md) (node targeting),
  [RFC 023](023-a2a-agents.md) (published DAGs),
  [RFC 029](029-built-in-peer-tls.md) (peer TLS and invites),
  [RFC 036](036-service-accounts.md) (a key never has more access than its
  owner), [RFC 040](040-agent-conversations.md) (chat steps),
  [RFC 043](043-workload-identity.md) (signing keys on servers), and
  [RFC 046](046-run-control.md) (commands to a run's owner)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5: what depends on
  Dagu Cloud) and [Spec 108](../specs/108-peer-transport.md) (a coordinator
  behind NAT)
- **Affected areas:** a new `mesh` package (identity, directory, policy,
  tokens), a new `mesh/transport`, `cloudrelay`, `tunnel`, `runtime` (remote
  child runs), `runtime/builtin/dag`, `intake` (admission of requests from
  peers), `auth`, `service/coordinator`, `service/worker`,
  `service/frontend` (API, UI), `service/mcp`, `cmd` (`dagu mesh`,
  `dagu relay`), `proto`, `api/v1`, `ui`, `specs`, `conformance`, `docs`, and
  Dagu Cloud (signer, directory copy, relay routes, run tree index)

## Summary

Let any Dagu start, follow, and steer runs on any other Dagu it is allowed to,
wherever the two machines are. A machine joins a mesh once. After that it can
reach every other member: directly on the same LAN, and through a relay on
port 443 across NATs and firewalls. Traffic is encrypted between the two
machines. Nobody installs a VPN, opens a port, or exchanges keys for a pair.

The work that crosses machines is always a run. The run lives on the machine
that runs it. The caller holds a link to it, follows it, talks to it, and gets
its outputs. Every request carries a signed chain of authority back to a
person, and each agent in the chain can only narrow what it was given.

A mesh has no central server. Its state is a set of signed statements, and
every member keeps a copy, so losing any machine loses nothing. A machine can
be in several meshes, and they stay apart.

A person works on a Mac. A Windows machine at another site builds the
installer:

```text
You, on the Mac: "Build the installer on the Windows box and sign it."

Mac: agent and Dagu                    win-build: Dagu (other site, NAT)
  list nodes                             |
    win-build: os=windows, vs2022,       |
    agent=claude, online                 |
  start "assistant" on win-build ------->| run of the published "assistant":
                    (relay, port 443)    | its agent writes build.yaml, runs it
  <------------------ "Which branch?" ---| chat step waits
  "release/3.0" ------------------------>|
  <------------------ approval request --| step "sign" waits
  you approve -------------------------->| signs, succeeds
  <------------------ path, sha256 ------| outputs
```

The Mac's agent needs only the Mac's own Dagu MCP. The Windows machine needs
only `dagu mesh join`.

## Problem statement

Dagu reaches other machines in four ways today. None fits the case above.

| Way | What it gives | What is missing |
| --- | --- | --- |
| Coordinator and workers ([Spec 108](../specs/108-peer-transport.md)) | A worker on another host runs runs of the coordinator's server | Every worker must reach the coordinator; a coordinator behind NAT is out of scope. A worker has no runs, policy, or agents of its own |
| SSH nodes ([RFC 012](012-node-inventory.md)) | Commands on hosts the server can reach | An address and a login for each host |
| A2A ([Spec 099](../specs/099-a2a.md), [Spec 111](../specs/111-a2a-agents.md)) | One Dagu calls another's published DAG | An HTTPS URL the caller can reach, one API key per target, polling, one message per task |
| Dagu Cloud relay ([RFC 002](002-dagu-cloud-connector.md)) | Calls from Dagu Cloud to a server without inbound ports | Nothing between two servers |

So a person who wants work done on a Windows machine at another site installs
a VPN on both, exposes a port or a URL, keeps a key per target, and starts an
agent on the Windows machine by hand. With N machines the setup grows with the
pairs. No record says which person, through which agents, asked for what.

AI agents make this sharper. An agent on one machine should hand a task to an
agent on another and talk to it, while a person still decides what may run
where.

## Goals

1. **Join once.** A machine joins with one command. N machines take N joins,
   never N² pairings. Removing a machine is one action.
2. **Reach anywhere.** Any two members connect: same LAN, different NATs,
   networks that block UDP. No member listens on a public port.
3. **A blind relay.** Traffic is encrypted between the two members. A relay
   sees who talks to whom and how much, never what.
4. **Runs, not packets.** Work that crosses machines is a run, with its
   retries, approvals, logs, history, and stop.
5. **A run lives where it runs.** The target keeps the run. A partition never
   leaves two copies to reconcile.
6. **Authority only narrows.** A request carries the chain from a person
   through each agent and machine. No hop can widen it. Any member checks the
   chain offline.
7. **Policy by label.** Admins write rules over groups and labels. A new
   machine with matching labels is covered at once.
8. **The person stays in control.** Approvals reach the person at the root of
   the chain. Revoking a grant ends everything derived from it. Stopping a run
   stops its tree on every machine.
9. **Local-first.** A mesh works without Dagu Cloud. With Dagu Cloud, losing it
   stops only relay paths, and joins and renewals when it is the only signer.
10. **Same tools.** MCP, REST, the CLI, the UI, and YAML gain a node to act on
    and keep their shape.
11. **No server to lose.** The mesh's state stays correct while any copy of
    it is left. No machine is special, and nothing waits for a majority.
12. **Several meshes.** One machine can be in several meshes. What one mesh
    grants never reaches into another.

## Non-goals

- **A VPN.** The mesh carries Dagu's traffic only. It gives no IP access to
  other ports of a member.
- **Trust between whole meshes.** A machine can be in several meshes; see
  [Several meshes](#several-meshes). One mesh trusting the members of another
  (federation) comes later.
- **Moving a running run** from one machine to another.
- **Hole punching in the first version.** Relay first; see
  [Rollout](#rollout).
- **Replacing worker pools.** A coordinator with workers stays the way to
  spread one server's queue over many hosts.
- **Replacing A2A.** It stays the way for agents that are not Dagu.

## Overview

```text
 People (sign-in)     AI agents (MCP)      Other agents (A2A)
        \                   |                   /
         +-- node API: runs, events, commands, artifacts --+
                            |
     authority: mesh policy + token chain that only narrows
                            |
     identity: node key + certificate from a signer
                            |
     transport: dial(node ID) -> LAN | direct | tailnet | relay:443
```

| Term | Meaning |
| --- | --- |
| Mesh | A set of Dagu installations that trust one mesh key |
| Member | One Dagu installation in a mesh. A server, a desktop, or a laptop |
| Signer | A member, or a Dagu Cloud workspace, whose key the mesh key signed. It issues certificates, revocations, and policy versions |
| Node record | What a member publishes about itself: labels, facts, paths, published DAGs |
| Directory | The signed statements of a mesh. Every member keeps a copy |
| Token chain | The signed blocks that carry authority from a person to the request |
| Remote run | A run on one member that a step or a caller on another member started |

## Join a mesh

```sh
# On the first machine. It makes the mesh key and becomes the first signer.
dagu mesh init --name acme

# Make an invite.
dagu mesh invite --labels site=osaka,role=build --uses 1 --expires 24h
# Run this on the new machine:
#   dagu mesh join dgm1_4Kq...

# On the Windows machine.
dagu mesh join dgm1_4Kq...
# Joined acme as win-build (site=osaka, role=build).
```

- **One invite per machine, or one for many.** An invite with `--uses 500` and
  fixed labels lets MDM, Ansible, or an image join a fleet. Each machine still
  gets its own key and certificate.
- **Approval.** An invite with `--approve` leaves the machine pending until an
  admin approves it on a signer.
- **Dagu Cloud as signer.** `dagu mesh join --cloud` shows a code. The person
  confirms it in Dagu Console, and the workspace's mesh takes the machine.
- **Leaving.** `dagu mesh leave` on the machine, or **Remove** on any signer.

### Identity

- **Node key.** Made on the machine and never sent anywhere. It is kept in the
  OS key store when there is one, and otherwise in the data directory, as the
  coordinator CA of [RFC 029](029-built-in-peer-tls.md) is.
- **Node ID.** A hash of the public key. Members dial node IDs, not addresses.
  The name, such as `win-build`, is unique in the mesh and is for people.
- **Certificate.** A signer signs the key with the node ID, the name, the
  admin's labels, the person who joined it, and the mesh. It lasts 30 days,
  and the member renews it every 7 days with any signer it reaches.

A worker certificate of RFC 029 never expires, because its coordinator is the
one place that checks removals. In a mesh, any member checks any other.
Revocations spread through the directory within minutes; see
[Revocation](#revocation). Expiry is the backstop for a member that is cut
off.

## Reach a member

Each node record lists the member's paths. The dialer tries them in parallel,
keeps the best that works, and moves when a better one appears.

| Path | When |
| --- | --- |
| LAN | Both members are on one network. Addresses come from the node record |
| Direct | The target has a public address |
| Tailnet | Both members run the Tailscale tunnel that Dagu already has (`internal/tunnel`) on one tailnet |
| Relay | Always. TCP 443, so it works where UDP is blocked |

- **A relay joins two outbound connections.** Each member keeps one
  connection to its home relay. The relay pairs two connections by node ID and
  copies bytes. Members authenticate to the relay with their certificate, so
  only members of a mesh use its relay.
- **Two relays to choose from.** The Dagu Cloud relay, which connected servers
  already reach for RFC 002, and `dagu relay`, which runs on any host with a
  public address and keeps no state.
- **Encryption.** Mutual TLS 1.3 between the two members, inside the relayed
  stream, with node certificates checked against the mesh key.
- **Later: hole punching.** A direct QUIC path through NATs cuts relay
  traffic. It goes behind the same dial and changes nothing above it.

## Ask a member for work

A request is one of three kinds. They differ in who governs what runs.

| Kind | The caller sends | What runs is governed by | Grant |
| --- | --- | --- | --- |
| Call a published DAG | DAG name, params | The target: its DAG and its steps | `call` |
| Give a task to a published agent | A task, then messages | The target: its agent's grants ([RFC 041](041-governed-agent-steps.md)) | `call` |
| Run the caller's YAML, or write DAGs there | DAG YAML | The caller | `run_spec` |

`run_spec` is remote code execution. A caller who may write DAGs can run any
command ([RFC 048](048-git-sync-every-file.md#decisions)). It has its own grant
so that it is never given by accident.

**Publishing.** A member publishes a DAG or an agent with the publishing file
of [RFC 023](023-a2a-agents.md). One file serves both A2A clients and members.
API keys decide which A2A clients may call. The mesh policy decides which
members and people may call.

### In YAML

```yaml
steps:
  - id: build
    action: dag.run
    with:
      dag: build-installer        # published on the target
      params:
        ref: ${GIT_REF}
    node: os=windows,vs2022       # one member that matches and admits it

  - id: report
    run: echo "${steps.build.outputs.installer_sha256}"
```

- **`node`** picks one member. Its value is a label filter of
  [Spec 087](../specs/087-label-filters.md).
- **`nodes`** of [Spec 089](../specs/089-node-targeting.md) still runs on every
  match, and members join the nodes it selects from.
- **`with.send: true`** sends this DAG's own definition instead of calling a
  published one. It needs `run_spec`.

### Over MCP

`dagu_read`, `dagu_execute`, `dagu_change`, and `dagu_watch` take `node`. The
local Dagu forwards the call over the mesh, after adding one block to the
token chain that names itself and the agent's session. The Mac's agent of the
[Summary](#summary) makes these calls:

```json
{"tool": "dagu_read",    "target": "nodes", "labels": "os=windows"}
{"tool": "dagu_execute", "node": "win-build", "action": "start",
 "dag": "assistant", "params": {"task": "Build and sign the installer"}}
{"tool": "dagu_watch",   "node": "win-build", "run": "assistant/0193...",
 "since": "9f86d081884c7d65"}
{"tool": "dagu_execute", "node": "win-build", "action": "send_message",
 "run": "assistant/0193...", "message": "release/3.0"}
```

A published agent's run has a chat step ([Spec 114](../specs/114-agent-conversations.md)).
A message reaches it as RFC 046's `deliver`. The mesh uses Dagu's own API, so
a conversation can take many messages. A2A's limit of one message per task does
not apply.

### On the wire

The node API is the REST API of `api/v1` with its event streams, carried over
the mesh stream, with the token chain in a header. The mesh adds four
operations:

- **Submit** with an idempotency key and a parent link.
- **Events** of a run from a cursor, the `version` of
  [Spec 113](../specs/113-mcp-watch-tool.md).
- **Artifact** by content hash.
- **Directory** changes since a cursor.

MCP and A2A stay adapters at the edge. Neither carries what members say to
each other.

## Remote runs

A step that starts a remote run:

1. Submits with the key (root run, step, attempt, target). A repeated submit
   never starts a second run.
2. Waits as a step with a local child run does, but holds no process.
3. Follows the child's events from its last cursor, and resumes from it after
   a disconnect.
4. Ends with the child's status and outputs ([Spec 106](../specs/106-dag-outputs.md)).

The child records its parent link: node, run, and root run. Commands across
machines follow RFC 046: a command goes to the run's owner and is applied
there. The mesh adds only the path.

| Event | What happens |
| --- | --- |
| Target offline at submit | The step waits for it until the step's timeout, or another match admits the run |
| Target refuses (load, policy) | The next match is asked. With none left, the step fails with the target's reason |
| Link lost while the child runs | The child goes on. The parent resumes from its cursor when the link returns |
| Parent stopped | A stop goes to the child, and waits until the child's member is reachable |
| Parent step retried | A new attempt, a new key, and a new child |
| Child's step rerun on the target | The parent sees it while its step still waits. After the step has ended, it does not |

**The run tree.** Any member that may read the runs can draw the tree across
machines by following parent links. Dagu Cloud can index the links for a
fleet view. Neither keeps a copy of the runs.

**Artifacts** stay on the member that made them. Outputs name them by content
hash, and a member fetches one only when it is opened or a step needs it.

## Authority

The target checks two things before it admits a request: the mesh policy and
the token chain.

### Mesh policy

Admins write it on a signer, which signs each version. It spreads with the
directory.

```yaml
groups:
  dev: [alice@acme.com, bob@acme.com]
  release: [carol@acme.com]
rules:
  - who: group:dev
    may: [call, read]
    on: role=build
  - who: group:dev
    may: [run_spec]
    on: role=build,sandbox
    approval: group:release
  - who: node:role=ci
    may: [call]
    on: role=build
```

- **Actions:** `read`, `call`, `command` (stop, retry, or message a run that
  another chain started), `run_spec`, `invite`, and `work` (serve as a worker
  of a coordinator). A chain that started a run may message and stop it.
- **The owner of a machine can narrow it.** A local policy on the member applies
  on top: the effective rule is the mesh's rule and the member's.
- **Rules match admin labels only.** A member reports its own facts, so a
  fact never decides access.

### Token chain

A token chain is a [Biscuit](https://www.biscuitsec.org/) token.

- **The first block** is made where the person signed in, on a member or in
  Dagu Cloud, and signed by that member's or signer's key. It names the person and what they
  grant, such as "start runs on `role=build`, not `run_spec`, for 4 hours".
- **Each hop adds a block.** An agent on the Mac narrows it to one DAG and one
  repository. The Windows agent narrows it again before it calls a third
  member. A block can add limits and never remove one.
- **Checked offline.** The target checks each block's signature against the
  certificates of the members that signed it, and those against the mesh
  key. No call goes to a signer or to Dagu Cloud.
- **Lifetime.** No block outlives the one before it. A grant for 4 hours ends
  every delegation from it after 4 hours.

A run records its chain. Its history then says which person, through which
agents and machines, started it.

### Approvals

A rule with `approval` admits the run and makes it wait before its first step,
or before the step that the rule names. The request goes to the person at the
root of the chain and to the approvers the rule names, in the UI of each of
their members and through Dagu Cloud when a member is connected.

### Revocation

Removing a member, disabling a person, or revoking a grant adds an entry to
the revocation list in the directory. Members reach it within one directory
sync and refuse what it names from then on. A certificate expires within 30
days anyway.

### Agents that grow the mesh

`invite` is an action under policy, so an agent can make invites within its
chain, for example for `role=ephemeral` with `--uses 10`. A machine joins only
when the join runs on that machine: through provisioning, MDM, or a person.
No agent can take over a machine that never ran it.

## Directory

A node record holds:

- **Labels.** Set by an admin, signed in the certificate.
- **Facts.** Detected by the member: `os`, `arch`, `cpus`, `memory`, `gpus`,
  `agent` (agent CLIs that are signed in), `sandbox`
  ([Spec 117](../specs/117-sandbox.md)), and the Dagu version. These keys are
  reserved; admin labels cannot use them.
- **Paths.** LAN, direct, tailnet, relay.
- **Published DAGs and agents,** with their params and outputs.

Presence is not in the record. The relay knows which members are connected,
and a member that dials another learns it.

The directory holds four kinds of signed statements. Every member keeps a
copy of all of them.

| Statement | Signed by | When two copies differ |
| --- | --- | --- |
| Certificate: node key, name, labels, the person who joined it | A signer | Keep both. The newer one for a node key counts |
| Revocation: of a member, a signer, a person, or a grant | A signer | Keep both. A revocation is never removed |
| Policy version | A signer, for an admin | The higher version counts. The others stay in history |
| Node record | The member itself | The higher version counts |

Each statement proves who wrote it, so every copy is as good as any other. A
member takes statements from any peer, from Dagu Cloud, or from a server that
stays on, and checks each one. A machine that is lost takes nothing with it
that another copy has.

No statement has two writers that must agree. So the mesh needs no
consensus, no leader, and no quorum, and nothing stops when part of it is cut
off. Git works without a server for the same reason.

- **Sync.** Two members compare the hash of their copies (a Merkle tree) and
  send only what the other lacks. Signers push new statements to members that
  stay on. Every member syncs at least once a minute, with those members first
  and with any peer otherwise.
- **Names.** A signer refuses a name that its copy already has. Two signers
  cut off from each other can still give one name to two machines. The
  earlier certificate keeps the name, and the other machine shows by node ID
  with a warning until an admin renames it.
- **Policy.** A signer signs only a version above the one it has. If two
  admins save at once on two signers that are cut off, one version wins. The
  other stays in history, and the page says so.
- **A stale copy** only costs a refused request: the target's admission
  decides.

### Keys and signers

```text
mesh key (kept offline once there are signers)
  └─ signs the keys of signers: acme-srv-1, acme-srv-2, Dagu Cloud
       └─ sign certificates, revocations, and policy versions
            └─ certificates bind node keys: win-build, mac-alice, ...
node keys sign their own node records
```

- **The mesh key** signs the keys of signers and nothing else. `dagu mesh
  init` makes it and a first signer on one machine. It is needed only to add
  or remove a signer.
- **Signers** are members, or a Dagu Cloud workspace, that hold a key the
  mesh key signed. Any signer can admit, renew, and revoke. Signers do not
  coordinate with each other. `dagu mesh signer add` and `remove` change
  them.
- **Admins** act through a signer, which signs what they approve.

### What else the directory may hold

A new kind of data needs a statement, a signer, and a rule for two copies
that differ. Data that needs one winner among several writers, such as which
member runs a schedule, does not belong here. It needs consensus, and the
high availability of the scheduler ([Spec 085](../specs/085-scheduler-ha.md))
gives that where it is needed. Runs, logs, and queues never go here: every
member would keep everyone's.

## Several meshes

A Dagu can be a member of several meshes, such as its company's, a
supplier's, and its owner's own. Each membership stands alone.

```sh
dagu mesh join dgm1_4Kq... --namespace build
dagu mesh join dgm1_9Xz... --namespace supplier-x
dagu mesh list
# MESH        NAME        NAMESPACES   SIGNERS
# acme        win-build   build        2 servers
# supplier-x  acme-osaka  supplier-x   Dagu Cloud
```

- **A key per mesh.** Each membership has its own node key, node ID, name,
  and certificate. Two meshes cannot tell that their members are one machine.
  A revocation or a leaked key in one mesh leaves the others alone.
- **A mesh reaches only its namespaces.** A membership is attached to the
  namespaces named at join ([Spec 102](../specs/102-namespaces.md)). Requests
  that come through it see and run only the DAGs there. A machine in its
  owner's mesh alone can attach every namespace with `--namespace '*'`.
- **Policy per mesh.** The mesh's policy and the member's local policy for that
  mesh apply. Nothing granted in one mesh counts in another.
- **No passing through.** A run admitted through mesh A carries a chain rooted
  in mesh A, and no chain of mesh B exists for it, so it cannot call into mesh
  B. To link two meshes, the machine's admin publishes a DAG in mesh A that
  acts in mesh B as the machine itself, under mesh B's policy. The link is one
  DAG that a person chose, never a path that an agent finds.
- **Choosing the mesh.** The object form of `node` names it:
  `node: {mesh: acme, labels: "os=windows"}`. A Dagu in one mesh leaves it out.
  One in several sets a default mesh in its config. MCP calls take `mesh`
  beside `node`.

## Dagu Cloud

Dagu Cloud can be a signer, a copy of the directory that is always on, a
relay, an index of the run tree, and a way to reach people for approvals. It
never keeps runs, logs, outputs, or artifacts. Those pass through its relay
only encrypted.

This amends goal 5 of RFC 002. A step that calls another member needs Dagu
Cloud only when the path is its relay. Joins and renewals need some signer.
When Dagu Cloud is the only signer, they wait while it is out of reach, which
stops nothing for 23 days after a renewal. A LAN, direct, or tailnet path and
a signer of the mesh's own need nothing from Dagu Cloud.

## Workers and coordinators

A worker that is a member dials its coordinator by node ID, so the
coordinator can be behind NAT. This amends the scope of Spec 108. The
coordinator accepts the certificate of any member that the policy allows to
`work` for it. RFC 029 invites keep working for coordinators outside a mesh.

## Decisions

| Question | Proposal | Reason |
| --- | --- | --- |
| **1.** Trust between pairs, or one key? | One mesh key per mesh | Pairs cost N² and make removal touch every peer |
| **2.** Who issues certificates? | Signers: members, or a Dagu Cloud workspace, that the mesh key signed | No signer is special, so none is a single point of failure. Local-first needs signers without Dagu Cloud |
| **3.** Certificate lifetime? | 30 days, renewed every 7 | Revocations spread through the directory, so expiry is only a backstop. Signers can be out of reach for 23 days without effect |
| **4.** Who keeps a remote run? | The target | One owner (RFC 046). The target's people see and control what runs on their machine |
| **5.** What do members speak? | Dagu's own API | A2A has no commands, logs, or conversations. MCP is for models. Both stay at the edge |
| **6.** Token format? | Biscuit | Public-key signed, narrowed offline at each hop, checked without a server. Macaroons need the issuer's secret to check |
| **7.** Which paths first? | LAN, direct, tailnet, relay | The relay alone reaches every member. Hole punching only lowers its cost |
| **8.** Run the caller's YAML on another member? | Only with `run_spec`, off by default | It is remote code execution |
| **9.** What may policy match? | Admin labels only | Facts are claims of the member itself |
| **10.** YAML key for one member? | `node`, beside `nodes` | `nodes` runs on every match; `worker_selector` stays for worker pools |
| **11.** Consensus for the mesh's state? | None. Each statement has one writer, or copies merge by keeping both | Consensus is needed only when writers conflict and one must win. Without conflicts there is no leader, no quorum, and no stall when part of the mesh is cut off |
| **12.** One key for all of a machine's meshes? | A key per mesh | Meshes cannot link the machine, and a revocation or a leak stays in its mesh |
| **13.** May a run pass from one mesh into another? | Only through a DAG that an admin publishes for it | Otherwise an agent of one mesh acts in the other with the machine's authority |

## Rollout

Each step ships for the CLI, REST, MCP, and the UI together.

| Step | Result |
| --- | --- |
| 1. Identity | `dagu mesh init`, `invite`, `join`, `leave`, `list`; certificates; several meshes per Dagu, each with its namespaces; the directory with labels, facts, and presence; members on the Nodes page |
| 2. Transport | Dial by node ID over LAN, direct, tailnet, and relay; `dagu relay`; workers that dial a coordinator behind NAT |
| 3. Remote runs | Calling published DAGs; `node`; the token chain and policy; `node` in MCP; the run tree |
| 4. Talk and control | Messages, approvals, stop, and retry across members; approvals that reach the person at the root of the chain |
| 5. Several signers | `dagu mesh signer add` and `remove`; the mesh key kept offline |
| 6. The caller's YAML | `run_spec` and `with.send`, with sandboxes; artifacts by hash |
| 7. Later | Hole punching, federation between meshes |

A mesh is off until `dagu mesh init` or `dagu mesh join`. Servers that never
join behave as today.

## Performance

- **Idle member.** One relay connection with a keepalive every 30 seconds. One
  directory sync per minute, one hash when nothing changed. One certificate
  renewal per week. No disk scan, and no extra work for runs that
  stay local.
- **Remote run.** One submit, then one event stream while the parent step
  waits. Events come only on change, as in Spec 113, about 1 KB each. The
  stream closes when the child ends.
- **Storage.** About 2 KB per run that crosses machines, for its parent link
  and chain. About 2 KB per member in the directory: 10,000 members take about
  20 MB on each member, updated by changes only.
- **Signer load.** Joins and renewals only. 10,000 members renewing once a
  week is about one renewal a minute, spread over the signers. No run passes
  through a signer.
- **Spread.** A new statement reaches the members that stay on at once, and
  every other online member within a minute or two.
- **Several meshes.** Each mesh that a Dagu joins adds one relay connection,
  one directory sync per minute, and one renewal per week.
- **Relay traffic.** Only between members with no better path. Logs count;
  artifacts move only when opened.
- **Upgrade.** None until a member joins a mesh. Then one key and one
  certificate are written.

## Alternatives

- **One coordinator for everything.** A single point of failure, the NAT
  problem of Spec 108, and a poor fit for laptops that sleep.
- **A VPN (Tailscale, WireGuard) as the integration.** It gives reachability
  only: no runs, no chain, no policy over Dagu actions, and a second identity
  to keep in step. A tailnet stays one of the paths.
- **Keys between pairs.** N² setup, and removal touches every peer.
- **Runs kept in Dagu Cloud.** Breaks local-first and puts every run behind
  one service.
- **A2A between members.** One message per task, no commands, no logs.
- **libp2p.** It brings peer IDs and hole punching, but it is large, and its
  relays are made for little data. The hard parts here are identity,
  authority, and runs, which Dagu has to build in any case.
- **Peer-to-peer only.** Fails where UDP is blocked.

## Risks

- **Relay cost and latency until hole punching ships.** LAN, direct, and
  tailnet paths carry what they can. Relays can cap the bytes of a mesh.
- **No signer in reach.** Joins and renewals wait. Members keep working until
  their certificates expire, at least 23 days after their last renewal. One
  signer of several is enough.
- **A revoked member that is not yet known as revoked.** It can act toward
  members that have not synced the revocation. Online members sync every
  minute, so the window is minutes. Expiry closes it for a member that is
  cut off.
- **The mesh key leaks.** Anyone holding it can make signers, and through them
  members. A leak is a full compromise of the mesh, so the key is kept offline
  once there are signers.
- **A signer's key leaks.** It is revoked like a member, and the certificates
  it signed stop counting. Their members renew with another signer at once.
- **`run_spec` is remote code execution.** Off by default, sandboxes
  recommended, and approval possible through policy.
- **The Go library for Biscuit is young.** If it falls short, signed JWT blocks
  with the same rules replace it. The chain's rules do not change.
- **Clock skew.** Members allow 5 minutes of skew when they check
  certificates and blocks.
- **Different versions.** Members state the operations they support, and an
  older member refuses an unknown kind with a clear error.

## Open questions

- Should `dagu mesh join` offer to publish an `assistant` agent on the new
  machine? Proposal: offered, off by default.
- Should `worker_selector` also match members, so that existing DAGs move
  to the mesh unchanged?
- How does one mesh trust the members of another, such as a supplier's, for a
  narrow set of DAGs, without each machine joining both?
