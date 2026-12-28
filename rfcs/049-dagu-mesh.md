# RFC 049: Dagu Mesh

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 012](012-node-inventory.md) (nodes and labels),
  [RFC 013](013-node-targeting.md) (node targeting),
  [RFC 023](023-a2a-agents.md) (published DAGs),
  [RFC 029](029-built-in-peer-tls.md) (peer TLS and invites),
  [RFC 036](036-service-accounts.md) (a key never has more access than its
  owner), [RFC 040](040-agent-conversations.md) (chat steps),
  [RFC 043](043-workload-identity.md) (the server's signing key), and
  [RFC 046](046-run-control.md) (commands to a run's owner)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5: what depends on
  Dagu Cloud) and [Spec 108](../specs/108-peer-transport.md) (a coordinator
  behind NAT)
- **Affected areas:** a new `mesh` package (control plane, member list,
  policy, call tokens), a new `mesh/transport`, `connection/identity` (the
  server's key), `cloudrelay`, `tunnel`, `runtime` (remote child runs),
  `runtime/builtin/dag`, `intake` (admission of requests from peers), `auth`,
  `service/coordinator`, `service/worker`, `service/frontend` (API, UI),
  `service/mcp`, `cmd` (`dagu mesh`, `dagu relay`), `proto`, `api/v1`, `ui`,
  `specs`, `conformance`, `docs`, and Dagu Cloud (control plane, relay routes,
  run tree index)

## Summary

Let any Dagu start, follow, and steer runs on any other Dagu it is allowed to,
wherever the two machines are. A machine joins a mesh once. After that it can
reach every other member: directly on the same LAN, and through a relay on
port 443 across NATs and firewalls. Traffic is encrypted between the two
machines. Nobody installs a VPN, opens a port, or exchanges keys for a pair.

The work that crosses machines is always a run. The run lives on the machine
that runs it. The caller holds a link to it, follows it, talks to it, and gets
its outputs. Every request names the person it acts for and every agent and
machine in between, and the target admits only what the policy allows all of
them.

A mesh has one control plane: a Dagu Cloud workspace, or one self-hosted
Dagu. It holds the members, their keys and labels, and the policy. It is not
on the run path. Runs, events, logs, and artifacts go from member to member,
and they go on while the control plane is down. A machine can be in several
meshes, and they stay apart.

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
6. **Authority only narrows.** A request names the person and every agent and
   machine between them. The target admits only what the policy allows all of
   them, so no hop can widen it.
7. **Policy by label.** Admins write rules over groups and labels. A new
   machine with matching labels is covered at once.
8. **The person stays in control.** Approvals reach the person a request acts
   for. Removing a person or a machine takes effect within seconds. Stopping a
   run stops its tree on every machine.
9. **Local-first.** A mesh works without Dagu Cloud. With Dagu Cloud, losing it
   stops only relay paths and, when it is the control plane, changes to the
   mesh.
10. **Same tools.** MCP, REST, the CLI, the UI, and YAML gain a node to act on
    and keep their shape.
11. **Runs do not need the control plane.** Runs, calls, and approvals go on
    while it is down. Only joins, removals, and policy changes wait.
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
              control plane: Dagu Cloud workspace or one Dagu
              members, keys, labels, groups, policy
                 ^                               ^
                 | join; watch for changes       |    not on the run path
                 |                               |
              member A <=====================> member B
                        runs, events, commands,
                        artifacts
                        LAN | direct | tailnet | relay:443
```

| Term | Meaning |
| --- | --- |
| Mesh | A set of Dagu installations that one control plane admits |
| Control plane | The Dagu Cloud workspace, or the one self-hosted Dagu, that holds a mesh's members, groups, and policy |
| Member | One Dagu installation in a mesh. A server, a desktop, or a laptop |
| Member record | What the control plane holds about a member: key, name, labels, facts, paths, published DAGs |
| Call token | The short-lived token a request carries: the calling member, the person, and the agents between them |
| Remote run | A run on one member that a step or a caller on another member started |

## Join a mesh

```sh
# On the Dagu that becomes the control plane.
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
  registers its own key.
- **The invite names the control plane** by its key and paths. A machine can
  join a self-hosted control plane behind NAT through the relay.
- **Approval.** An invite with `--approve` leaves the machine pending until an
  admin approves it on the control plane.
- **Dagu Cloud as control plane.** `dagu mesh join --cloud` shows a code. The
  person confirms it in Dagu Console, and the workspace's mesh takes the
  machine.
- **Leaving.** `dagu mesh leave` on the machine, or **Remove** on the control
  plane.

### Identity

- **Key.** A member's key is the server's signing key of
  [RFC 043](043-workload-identity.md). Joining registers its public key with
  the control plane. When RFC 043 rotates the key, the new public key goes to
  the control plane, and peers accept every key the list holds for the member.
- **Name and ID.** The control plane gives each member an ID and a unique
  name, such as `win-build`. Members dial IDs, not addresses.
- **No certificates.** A peer is a member when the control plane's list holds
  its key. Nothing expires or needs renewal. Removing a member from the list
  is its revocation.

## Reach a member

Each member record lists the member's paths. The dialer tries them in
parallel, keeps the best that works, and moves when a better one appears.

| Path | When |
| --- | --- |
| LAN | Both members are on one network. Addresses come from the member record |
| Direct | The target has a public address |
| Tailnet | Both members run the Tailscale tunnel that Dagu already has (`internal/tunnel`) on one tailnet |
| Relay | Always. TCP 443, so it works where UDP is blocked |

- **A relay joins two outbound connections.** Each member keeps one
  connection to its home relay. The relay pairs two connections by member ID
  and copies bytes. A relay serves the meshes registered with it and checks
  each connection against the mesh's member list, so only members use it.
- **Two relays to choose from.** The Dagu Cloud relay, which connected servers
  already reach for RFC 002, and `dagu relay`, which runs on any host with a
  public address and keeps no state.
- **Encryption.** Mutual TLS 1.3 between the two members, inside the relayed
  stream. Each side checks the other's key against the member list.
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
local Dagu forwards the call over the mesh with a call token that names the
person, the agent's session, and itself. The Mac's agent of the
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
the mesh stream, with the call token in a header. The mesh adds three
operations:

- **Submit** with an idempotency key and a parent link.
- **Events** of a run from a cursor, the `version` of
  [Spec 113](../specs/113-mcp-watch-tool.md).
- **Artifact** by content hash.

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
the call token.

### Mesh policy

Admins write it on the control plane. Members receive it with the member list.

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
  someone else started), `run_spec`, `invite`, and `work` (serve as a worker of
  a coordinator). Whoever started a run may message and stop it.
- **The owner of a machine can narrow it.** A local policy on the member applies
  on top: the effective rule is the mesh's rule and the member's.
- **Rules match admin labels only.** A member reports its own facts, so a
  fact never decides access.

### Call token

A call token is a JWT that the calling member signs with its key, for one
target member, valid for 15 minutes.

- **`sub`** is the person. **`act`** holds the agents and members between the
  person and the call, as the actor claim of OAuth token exchange
  ([RFC 8693](https://www.rfc-editor.org/rfc/rfc8693)). **`scope`** is what
  the call may do.
- **The person** is known from where they signed in: SSO through the control
  plane, or a member's own login. With SSO, the token carries the control
  plane's sign-in token for the person, so no member can make one up. Policy
  can require SSO for an action.
- **Each hop narrows.** A member that forwards a call signs a new token for
  the same person, with one more actor and a scope no wider than it received.
- **The target admits what the policy allows the person and every member in
  `act`.** A compromised member can do no more than the policy allows it.
- **Lifetime.** A token is checked when a request arrives. A remote run that
  lasts days needs no token after its admission. Each later command carries a
  new one.

A run records the person, actors, and scope that admitted it. Its history
then says which person, through which agents and machines, started it.

### Approvals

A rule with `approval` admits the run and makes it wait before its first step,
or before the step that the rule names. The request goes to the person the
call token names and to the approvers the rule names, in the UI of each of
their members and through Dagu Cloud when a member is connected.

### Revocation

An admin removes a member or a person, or changes the policy, on the control
plane. Members receive the change within seconds and refuse what it removes
from then on. A member cut off from the control plane goes on with its last
copy, and call tokens still expire after 15 minutes.

### Agents that grow the mesh

`invite` is an action under policy, so an agent can make invites within its
token's scope, for example for `role=ephemeral` with `--uses 10`. A machine
joins only when the join runs on that machine: through provisioning, MDM, or
a person. No agent can take over a machine that never ran it.

## Control plane

The control plane holds, for each mesh:

- **Members.** Key, ID, name, the labels admins set, and the person who added
  it.
- **What each member reports.** Facts, paths, and published DAGs and agents.
- **Groups and policy.**
- **Invites** and members waiting for approval.

Facts are detected by the member: `os`, `arch`, `cpus`, `memory`, `gpus`,
`agent` (agent CLIs that are signed in), `sandbox`
([Spec 117](../specs/117-sandbox.md)), and the Dagu version. These keys are
reserved; admin labels cannot use them. Presence is not stored: the relay
knows which members are connected, and a member that dials another learns it.

- **Who runs it.** A Dagu Cloud workspace, or one self-hosted Dagu after
  `dagu mesh init`. A self-hosted control plane keeps its state as files in its
  data directory, as Dagu keeps all its state, and members reach it through
  the relay like any member.
- **How members stay current.** Each member keeps a copy of the member list
  and the policy. It watches the control plane over one long-lived request,
  as `dagu_watch` does, and gets each change when it happens. A member sends
  its own facts, paths, and published DAGs when they change.
- **Off the run path.** No run, event, log, or artifact passes through it.
- **When it is down.** Members go on with their copies. Runs, calls, and
  approvals continue. Joins, removals, and policy changes wait. A lost
  self-hosted control plane is restored from a backup of its data directory.

The control plane is the one writer of the mesh's state, so no consensus is
needed. Membership changes are rare and off the run path. Tailscale and
Kubernetes split their control plane from their data plane the same way.

## Several meshes

A Dagu can be a member of several meshes, such as its company's, a
supplier's, and its owner's own. Each membership stands alone.

```sh
dagu mesh join dgm1_4Kq... --namespace build
dagu mesh join dgm1_9Xz... --namespace supplier-x
dagu mesh list
# MESH        NAME        NAMESPACES   CONTROL PLANE
# acme        win-build   build        acme-ctl (self-hosted)
# supplier-x  acme-osaka  supplier-x   Dagu Cloud
```

- **One key, several control planes.** A Dagu registers its key with each
  control plane it joins. Each control plane decides on its own who is a
  member, so removal from one mesh leaves the others alone.
- **A mesh reaches only its namespaces.** A membership is attached to the
  namespaces named at join ([Spec 102](../specs/102-namespaces.md)). Requests
  that come through it see and run only the DAGs there. A machine in its
  owner's mesh alone can attach every namespace with `--namespace '*'`.
- **Policy per mesh.** The mesh's policy and the member's local policy for that
  mesh apply. Nothing granted in one mesh counts in another.
- **No passing through.** A call token names its mesh. A member signs tokens
  for a mesh only for runs in the namespaces attached to that mesh. A run
  admitted through mesh A lives in a namespace of mesh A, so it cannot call
  into mesh B. A namespace attached to both links the two meshes, and only an
  admin of the machine can attach it.
- **Choosing the mesh.** The object form of `node` names it:
  `node: {mesh: acme, labels: "os=windows"}`. A Dagu in one mesh leaves it out.
  One in several sets a default mesh in its config. MCP calls take `mesh`
  beside `node`.

## Dagu Cloud

Dagu Cloud can be a control plane, a relay, an index of the run tree, and a
way to reach people for approvals. It never keeps runs, logs, outputs, or
artifacts. Those pass through its relay only encrypted.

This amends goal 5 of RFC 002. A step that calls another member needs Dagu
Cloud only when the path is its relay. With Dagu Cloud as the control plane,
joins, removals, and policy changes need it, and runs do not. A LAN, direct,
or tailnet path and a self-hosted control plane need nothing from Dagu Cloud.

## Workers and coordinators

A worker that is a member dials its coordinator by member ID, so the
coordinator can be behind NAT. This amends the scope of Spec 108. The
coordinator accepts any member whose key is in the list and whom the policy
allows to `work` for it. RFC 029 invites keep working for coordinators
outside a mesh.

## Decisions

| Question | Proposal | Reason |
| --- | --- | --- |
| **1.** Trust between pairs, or one place? | One control plane per mesh | Pairs cost N² and make removal touch every peer |
| **2.** Where does the control plane run? | A Dagu Cloud workspace, or one self-hosted Dagu | Local-first needs one without Dagu Cloud |
| **3.** Consensus, or state spread over members? | Neither. The control plane is the one writer, and members keep copies | Membership changes are rare and off the run path. A control plane that is down stops only changes |
| **4.** Who keeps a remote run? | The target | One owner (RFC 046). The target's people see and control what runs on their machine |
| **5.** What do members speak? | Dagu's own API | A2A has no commands, logs, or conversations. MCP is for models. Both stay at the edge |
| **6.** How is a member identified? | By the server's key of RFC 043, in the control plane's list | Every server has the key, with rotation. A list needs no certificates, expiry, or renewal |
| **7.** Call token format? | A JWT with the `act` claim of RFC 8693, for 15 minutes | A standard for delegation, and RFC 043 already signs JWTs |
| **8.** Which paths first? | LAN, direct, tailnet, relay | The relay alone reaches every member. Hole punching only lowers its cost |
| **9.** Run the caller's YAML on another member? | Only with `run_spec`, off by default | It is remote code execution |
| **10.** What may policy match? | Admin labels only | Facts are claims of the member itself |
| **11.** YAML key for one member? | `node`, beside `nodes` | `nodes` runs on every match; `worker_selector` stays for worker pools |
| **12.** One key for all of a machine's meshes? | Yes, the server's key | Each control plane decides membership on its own, so a removal stays in its mesh. Two control planes can tell that a machine is in both |
| **13.** May a run pass from one mesh into another? | Only through a namespace attached to both | Attaching is a choice of the machine's admin |

## Rollout

Each step ships for the CLI, REST, MCP, and the UI together.

| Step | Result |
| --- | --- |
| 1. Control plane and joining | `dagu mesh init`, `invite`, `join`, `leave`, `list`; member records with labels, facts, and paths; several meshes per Dagu, each with its namespaces; members on the Nodes page |
| 2. Transport | Dial by member ID over LAN, direct, tailnet, and relay; `dagu relay`; workers that dial a coordinator behind NAT |
| 3. Remote runs | Calling published DAGs; `node`; call tokens and policy; `node` in MCP; the run tree |
| 4. Talk and control | Messages, approvals, stop, and retry across members; approvals that reach the person a request acts for |
| 5. The caller's YAML | `run_spec` and `with.send`, with sandboxes; artifacts by hash |
| 6. Later | Hole punching, federation between meshes |

A mesh is off until `dagu mesh init` or `dagu mesh join`. Servers that never
join behave as today.

## Performance

- **Idle member.** One relay connection with a keepalive every 30 seconds, and
  one idle watch on the control plane. No disk scan, and no extra work for
  runs that stay local.
- **Remote run.** One submit, then one event stream while the parent step
  waits. Events come only on change, as in Spec 113, about 1 KB each. The
  stream closes when the child ends.
- **Storage.** About 1 KB per run that crosses machines, for its parent link,
  person, and actors. About 2 KB per member record: 10,000 members take about
  20 MB on the control plane and in each member's copy, updated by changes
  only.
- **Control plane load.** 10,000 members hold 10,000 idle watches. A change
  is one write to each. No run passes through it.
- **Several meshes.** Each mesh that a Dagu joins adds one relay connection
  and one watch.
- **Relay traffic.** Only between members with no better path. Logs count;
  artifacts move only when opened.
- **Upgrade.** None until a member joins a mesh. Then its record is written on
  the control plane.

## Alternatives

- **One coordinator for everything.** A single point of failure, the NAT
  problem of Spec 108, and a poor fit for laptops that sleep.
- **A VPN (Tailscale, WireGuard) as the integration.** It gives reachability
  only: no runs, no delegation, no policy over Dagu actions, and a second
  identity to keep in step. A tailnet stays one of the paths.
- **Keys between pairs.** N² setup, and removal touches every peer.
- **A control plane spread over the members,** through signed statements or
  consensus among a few servers. More parts than the problem needs: changes
  are rare, and no run touches the control plane.
- **Certificates from a mesh CA.** Expiry, renewal, and revocation lists for
  what a list of keys already gives.
- **Biscuit tokens.** Offline narrowing that a mesh does not need: the target
  checks the policy for every member in `act` anyway.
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
- **The control plane is down.** Changes wait; runs go on. A self-hosted
  control plane is restored from a backup of its data directory.
- **The control plane is compromised.** It decides who is a member, so it is
  the most sensitive part of a mesh. It is protected as an identity provider
  is: admins only, SSO, and an audit record of every change.
- **A member's key leaks.** The admin removes the member, or RFC 043 rotates
  its key. Peers refuse the old key as soon as they get the change.
- **`run_spec` is remote code execution.** Off by default, sandboxes
  recommended, and approval possible through policy.
- **Clock skew.** Members allow 5 minutes of skew when they check call
  tokens.
- **Different versions.** Members state the operations they support, and an
  older member refuses an unknown kind with a clear error.

## Open questions

- Should `dagu mesh join` offer to publish an `assistant` agent on the new
  machine? Proposal: offered, off by default.
- Should `worker_selector` also match members, so that existing DAGs move
  to the mesh unchanged?
- How does one mesh trust the members of another, such as a supplier's, for a
  narrow set of DAGs, without each machine joining both?
