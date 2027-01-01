# RFC 049: Network

- **Status:** Proposed
- **Date:** 2026-12-28
- **Builds on:** [RFC 012](012-node-inventory.md) and
  [RFC 013](013-node-targeting.md) (nodes, labels, targeting),
  [RFC 023](023-a2a-agents.md) (publishing files),
  [RFC 029](029-built-in-peer-tls.md) (peer TLS),
  [RFC 040](040-agent-conversations.md) (chat steps),
  [RFC 043](043-workload-identity.md) (the server's signing key), and
  [RFC 046](046-run-control.md) (commands to a run's owner)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5) and
  [Spec 108](../specs/108-peer-transport.md) (a coordinator behind NAT)
- **Affected areas:** a new `network` package (control plane, member list,
  grants, call tokens), a new `network/transport`, `connection/identity`,
  `cloudrelay`, `tunnel`, `runtime` (remote child runs),
  `runtime/builtin/dag`, `intake`, `auth`, `service/coordinator`,
  `service/worker`, `service/frontend`, `service/mcp`, `cmd` (`dagu network`,
  `dagu relay`), `proto`, `api/v1`, `ui`, `specs`, `conformance`, `docs`, and
  Dagu Cloud (control plane, relay routes, run tree index)

## Summary

A network lets one Dagu run work on another, wherever the two machines are.
A machine joins once. From then on, any member can start a run on any other
member it is allowed to, follow it, talk to it, and get its outputs. It works
across NATs and firewalls, with no VPN and no open port.

Three rules carry the design:

1. **One control plane, direct data.** A Dagu Cloud workspace or one
   self-hosted Dagu holds the members, the people, their keys, and the
   grants. Runs, logs, and artifacts go from member to member, and keep going
   while the control plane is down.
2. **Work crosses machines as runs.** A remote run lives on the machine that
   runs it, with its retries, approvals, logs, and stop.
3. **Dagu's roles, decided on both sides.** The network gives a person or a
   machine a role, such as `operator`, on the members it picks. Each machine
   caps the role that one network may use on it. A call gets the lower of the
   two.

A person on a Mac asks their agent for a signed Windows installer. The build
machine is at another site, behind NAT, and the two talk through the relay:

```text
Mac: agent and Dagu               win-build: Dagu, behind NAT
  start "assistant" ------------> run starts; its agent writes
                                  and runs build.yaml
  <------------- "Which branch?"  chat step waits
  "release/3.0" ---------------->
  <------------- approve "sign"?  step waits for a person
  you approve ------------------> signs the installer
  <---------------- path, sha256  run succeeds
```

The Mac's agent uses only the Mac's own Dagu MCP. The Windows machine ran one
command: `dagu network join`.

## Problem

Dagu reaches other machines four ways today. Each covers part of this job.

| Way | What it lacks for this job |
| --- | --- |
| Workers ([Spec 108](../specs/108-peer-transport.md)) | The coordinator must be reachable from every worker. A worker has no runs, policy, or agents of its own |
| SSH nodes ([RFC 012](012-node-inventory.md)) | An address and a login for each host |
| A2A ([Spec 099](../specs/099-a2a.md), [Spec 111](../specs/111-a2a-agents.md)) | A reachable HTTPS URL and an API key per target, polling, and one message per task |
| Dagu Cloud relay ([RFC 002](002-dagu-cloud-connector.md)) | It carries calls from Dagu Cloud to a server, not between servers |

Today the person installs a VPN on both machines, exposes a port, keeps a key
per target, and starts an agent on the Windows machine by hand. The setup
grows with every pair of machines, and no record says which person, through
which agents, asked for what.

## Goals

1. **Join once.** One command per machine and none per pair. Removing a
   machine is one action.
2. **Reach any member.** On one LAN, behind different NATs, or where UDP is
   blocked. No member listens on a public port, and a relay never sees
   content.
3. **The target owns the run.** A partition never leaves two copies to
   reconcile.
4. **Authority only narrows.** No hop can pass on more than it received.
5. **People stay in control.** Approvals reach the person a call acts for. A
   removal takes effect within seconds. Stopping a run stops its tree on
   every machine.
6. **Local-first.** A network needs no Dagu Cloud, no run needs the control
   plane, and a network moves between hosts without any machine joining
   again.
7. **Several networks per machine,** kept apart.

**Non-goals:** a VPN (a network carries Dagu's traffic only), trust between
whole networks, moving a running run, hole punching in the first release,
and replacing worker pools or A2A.

## Design

```text
      control plane: Dagu Cloud workspace or one Dagu
      members, people, keys, labels, groups, grants
         ^                            ^
         | join, watch for changes    |    never on the run path
         |                            |
      member A <==================> member B
                runs, events, commands, artifacts
                LAN | direct | tailnet | relay:443
```

| Term | Meaning |
| --- | --- |
| Network | The members and people that one control plane admits |
| Member | One Dagu in a network: a server, a desktop, or a laptop |
| Person | Someone signed in to the network, with a key on each member they use |
| Control plane | The Dagu Cloud workspace, or the one self-hosted Dagu, that holds the network's members, people, groups, and grants |
| Grant | A role that a person, a group, or a member gets on the members a label filter picks |
| Cap | The namespaces of a member that one network may use, and the highest role there, set on the member |
| Link | The connection between two members, over one path |
| Call token | The 15-minute token a call carries: whom it acts for, and the agents between |
| Remote run | A run on one member that a step or a caller on another member started |

## Join a network

```sh
# On the server that becomes the control plane
dagu network init --name acme

# Make an invite for one machine
dagu network invite --labels site=osaka,role=build \
  --namespace build --role developer --uses 1 --expires 24h

# On the new machine
dagu network join dgn1_4Kq...
# acme asks to use namespace build, up to developer. Allow? [y/N] y
# Joined acme as win-build (site=osaka, role=build).
```

- **Cap.** The join shows what the invite asks for and waits for a yes.
  `--yes` accepts it, for fleets, and `--namespace build:operator` accepts
  less. Only an admin of the machine changes the cap later, on the machine.
- **Fleets.** An invite with `--uses 500` and fixed labels lets MDM, Ansible,
  or an image join many machines. Each machine registers its own key.
- **Approval.** With `--approve`, a machine waits until an admin approves it on
  the control plane.
- **Dagu Cloud.** `dagu network join --cloud` shows a code to confirm in Dagu
  Console.
- **Leaving.** Run `dagu network leave`, or select **Remove** on the control
  plane.

**The network's key.** `dagu network init` makes a key for the network,
apart from any server's key. The invite carries it with the control plane's
paths, so a machine can join a control plane behind NAT through the relay.
The control plane signs each version of the list and the grants with this
key, and a member accepts only what it signs, over any path.

**Identity.** A member is its server's signing key from RFC 043, listed by the
control plane with an ID and a unique name such as `win-build`. A peer is a
member when the list holds its key. There are no certificates to issue, renew,
or revoke: removing a member from the list revokes it. When RFC 043 rotates
the key, the list gets the new one.

**People.** A person signs in to the network once on each member they use,
with `dagu network login` or in the UI, through the control plane's sign-in:
its users, its SSO, or Dagu Cloud's. The member makes a key for the person,
and the control plane lists it with the person. On a member with sign-in
turned off, as on a personal desktop, every call from the member acts as the
person who signed in there. On a member with sign-in, each user signs in to
the network on their own. Removing a person from the list revokes all of
their keys.

## Reach a member

The dialer tries a member's paths in parallel, keeps the best one that works,
and moves when a better one appears.

| Path | Used when |
| --- | --- |
| LAN | The members share a subnet |
| Direct | The target has a public address |
| Tailnet | Both members run Dagu's Tailscale tunnel (`internal/tunnel`) on one tailnet |
| Relay | Always available. TCP 443, so it works where UDP is blocked |

A relay pairs two outbound connections by member ID and copies bytes. It
serves the networks registered with it and accepts only their members. Use
the Dagu Cloud relay, which connected servers already reach for RFC 002, or
run `dagu relay` on any host with a public address. Members speak mutual TLS
1.3 inside the relayed stream, and each checks the other's key against the
member list. Hole punching comes later, behind the same dial.

Every relay:

- answers keepalives itself, so an idle member costs it no work;
- keeps a pair only while its link is open;
- counts the bytes it carries for each network, and may cap them. A call
  over the cap fails with an error that names the limit. Links on other
  paths are not affected.

## Ask a member for work

| Request | The caller sends | Governed by | Role |
| --- | --- | --- | --- |
| Start a DAG | DAG name, params | The target's DAG | `operator` |
| Give a task to an agent | A task, then messages | The target's agent grants ([RFC 041](041-governed-agent-steps.md)) | `operator` |
| Run the caller's YAML, or write DAGs | DAG YAML | The caller | `developer` |

Writing DAGs is remote code execution: whoever may write DAGs can run any
command ([RFC 048](048-git-sync-every-file.md#decisions)). It needs
`developer`, as it does on one server.

The publishing file of [RFC 023](023-a2a-agents.md) describes a DAG or an
agent to callers, for A2A clients and members alike. It does not decide who
may call: API keys admit A2A clients, and roles admit members and people.

### From a DAG

```yaml
steps:
  - id: build
    action: dag.run
    with:
      dag: build-installer      # a DAG on the target
      params:
        ref: ${GIT_REF}
    node: os=windows,vs2022     # one member that matches

  - id: report
    run: echo "${steps.build.outputs.installer_sha256}"
```

`node` picks one member with a label filter of
[Spec 087](../specs/087-label-filters.md). `nodes` of
[Spec 089](../specs/089-node-targeting.md) still runs on every match, and
members join the nodes it selects from. `with.send: true` sends this DAG's
own definition instead, and needs `developer`.

### From an agent

`dagu_read`, `dagu_execute`, `dagu_change`, and `dagu_watch` take `node`. The
local Dagu forwards each call with a call token. The Mac's agent from the
[Summary](#summary) makes these calls:

```json
{"tool": "dagu_read", "target": "nodes",
 "labels": "os=windows"}
{"tool": "dagu_execute", "action": "start",
 "node": "win-build", "dag": "assistant",
 "params": {"task": "Build and sign the installer"}}
{"tool": "dagu_watch", "node": "win-build",
 "run": "assistant/0193...", "since": "9f86d081884c7d65"}
{"tool": "dagu_execute", "action": "send_message",
 "node": "win-build", "run": "assistant/0193...",
 "message": "release/3.0"}
```

An agent's run has a chat step
([Spec 114](../specs/114-agent-conversations.md)), and each message reaches it
as RFC 046's `deliver`. A conversation can take any number of messages.

### On the wire

Members speak the REST API of `api/v1` with its event streams, carried over
the link, with the call token in a header. A network adds three
operations: **submit** with an idempotency key and a parent link, **events**
of a run from a cursor (the `version` of
[Spec 113](../specs/113-mcp-watch-tool.md)), and **artifact** by content hash.
MCP and A2A stay at the edge.

## Follow a remote run

A step that starts a remote run:

1. Submits with the key (root run, step, attempt, target), so a repeated
   submit never starts a second run.
2. Waits as a step with a local child run does, but holds no process.
3. Follows the child's events from its last cursor, and resumes there after a
   disconnect.
4. Ends with the child's status and outputs
   ([Spec 106](../specs/106-dag-outputs.md)).

The child records its parent: member, run, and root run. Commands follow
RFC 046: each goes to the run's owner and is applied there.

| Event | Result |
| --- | --- |
| Target offline at submit | The step waits until its timeout, or another match admits the run |
| Target refuses (load, role) | The next match is asked. With none left, the step fails with the target's reason |
| Link lost while the child runs | The child goes on. The parent resumes from its cursor when the link returns |
| Parent stopped | A stop goes to the child, and waits until the child's member is reachable |
| Parent step retried | A new attempt, a new key, and a new child |
| Child's step rerun on the target | The parent sees it while its step still waits, and not after |

Anyone with `viewer` on the members of a tree can draw it across machines by
following parent records; Dagu Cloud can index them for a fleet view.
Artifacts stay on the member that made them. Outputs name them by content
hash, and a member fetches one only when someone opens it or a step needs it.

## Decide who may do what

A call gets the lower of two roles in the namespace it touches:

| Side | Set by | Holds |
| --- | --- | --- |
| Grant | The network's admins, on the control plane | The role of each person, group, or member on the members a label filter picks |
| Cap | Each member's admin, on the member | The namespaces that one network may use there, and the highest role |

The roles are those of one Dagu server
([Spec 112](../specs/112-api-keys-and-service-accounts.md)). `viewer` reads
DAGs, runs, and logs. `operator` also starts, stops, retries, messages, and
approves runs. `developer` also writes DAGs. `manager` also manages secrets
and profiles. `admin` stays with each member's own users. A namespace outside
the cap does not exist for the call, as in
[Spec 102](../specs/102-namespaces.md).

### Grants

```yaml
groups:
  dev: [alice@example.com, bob@example.com]
grants:
  - who: group:dev
    role: operator
    on: role=build
  - who: carol@example.com
    role: developer
    on: role=build
    namespace: build
  - who: node:role=ci
    role: operator
    on: role=build
```

`on` and `node:` are label filters of
[Spec 087](../specs/087-label-filters.md) over the labels that admins set,
never the facts a member reports about itself. A grant without `namespace`
covers every namespace in the cap. When several grants match, the highest
role counts, as in Spec 102.

`dagu network init` writes two grants: the network's admins get `developer`
on every member, and every member gets `operator` on every member. A personal
network works with them as they are, and a team narrows them.

### Whom a call acts for

| The call comes from | It acts for |
| --- | --- |
| A person, or an agent or a run that a person started, on a member where the person signed in | The person |
| A run that no person started, such as a schedule, a trigger, or a service account | The member |
| A run on a member where the person who started it has no key, such as a remote child that calls a third member | The member that runs it |

A person's key never leaves the member where they signed in, so a person
reaches other members only from there. A compromised member can act only as
itself and as the people signed in on it.

An agent acts for the person who asked it, never above them. The role of the
API key it uses and its own grants of RFC 041 can lower the role further.

A refused call names the role it had, the role it needed, and the grant or
cap that decided:

```text
denied: alice@example.com is operator in win-build/build (grant 1); writing a DAG needs developer
```

The **Nodes** page shows each person their own role on each member.

### Call token

The calling member signs a JWT for one target, valid for 15 minutes, with the
key of the person the call acts for, or with its own key when it acts for
itself.

| Claim | Holds |
| --- | --- |
| `sub` | The person or the member the call acts for |
| `act` | The agents and members between them and this call, as in OAuth token exchange ([RFC 8693](https://www.rfc-editor.org/rfc/rfc8693)), for the record |
| `role` | The highest role the caller may use, such as the role of its API key |
| `aud`, `network` | The target member and its network |

The target checks the signature against the list and takes the lowest of
the grant, the cap, and `role`. A token is checked when a call arrives. A run
that lasts days needs no token after it starts, and each later command
carries a new one. The run records whom it acts for and the actors.

### Approvals and invites

A step of a remote run that waits for a person reaches the person the call
acts for, in the UI of their member and through Dagu Cloud when connected.
Deciding it needs `operator` on the target, as on one server.

Admins of the control plane make invites. A machine joins only when the join
command runs on it.

## Run the control plane

For each network, the control plane holds:

- the members: key, ID, name, admin labels, and the person who added each;
- the people: name, groups, and a key for each member they signed in on;
- what each member reports: facts, paths, caps, and published DAGs and
  agents;
- groups, grants, invites, and members waiting for approval.

Facts use reserved keys that admin labels cannot use: `os`, `arch`, `cpus`,
`memory`, `gpus`, `agent` (agent CLIs signed in), `sandbox`
([Spec 117](../specs/117-sandbox.md)), and the Dagu version. Presence is not
stored. The relay knows who is connected.

A self-hosted control plane keeps its state as files in its data directory,
like the rest of Dagu, and members reach it through the relay like any
member. Each member keeps a copy of the list and the grants, and
watches the control plane over one long-lived request, as `dagu_watch` does.
A change reaches every member within seconds.

The control plane is the only writer of the network's state, so no consensus
is needed. Back up its data directory like any Dagu server.

## Move or fork a network

A network is its key and its state, not the host that holds them.

```sh
# On the old control plane
dagu network export acme -o acme.tgz

# On the new control plane
dagu network import acme.tgz
```

- **Move.** Export stops the network on the old host, so only one host writes
  it. Members find the new host through the relay by the network's key, with
  no change on their side, and runs go on throughout. Dagu Cloud exports and
  imports the same file, so a network moves between Dagu Cloud and a
  self-hosted control plane in either direction.
- **Restore.** If the host is lost, import its latest backup on any host.
  Members keep the newest signed list and grants they received, and the new
  host takes the newest one from them, so a removal made after the backup
  stays in effect.
- **Fork.** `dagu network init --from acme.tgz` makes a new network with a
  new key and the same groups and grants, but no members. Each machine joins
  it with an invite, and can stay in the old network while it switches.

## Belong to several networks

```sh
dagu network join dgn1_4Kq... --namespace build:developer
dagu network join dgn1_9Xz... --namespace supplier-x:operator
dagu network list
# NETWORK     NAME        CAP                    CONTROL PLANE
# acme        win-build   build (developer)      acme-ctl
# supplier-x  acme-osaka  supplier-x (operator)  Dagu Cloud
```

- **Cap.** A membership reaches only the namespaces in its cap
  ([Spec 102](../specs/102-namespaces.md)), up to the role there. In a
  personal network, accept every namespace with `--namespace '*'`.
- **Grants.** Each network's grants apply to calls through that network
  only.
- **Isolation.** A member signs tokens for a network only for runs in that
  network's namespaces. A run admitted through one network cannot call into
  another unless an admin of the machine put its namespace in both caps.
- **Key.** One server key serves every network. Each control plane decides
  membership on its own, so removal from one leaves the others alone.
- **Choosing the network.** Write
  `node: {network: acme, labels: "os=windows"}`, or set a default network in
  the config. MCP calls take `network` beside `node`.

## When something fails

| Failure | Keeps working | Waits or stops |
| --- | --- | --- |
| Control plane down | Runs, calls, approvals, every path | Joins, sign-ins, removals, grant changes |
| Control plane host lost | The same as while it is down | Everything above, until a backup is imported on another host |
| Relay down | LAN, direct, and tailnet paths | Members that only the relay connects |
| Link lost during a remote run | Both runs | The parent's view, until it resumes from its cursor |
| Member cut off from the control plane | Its runs, on its last copy of the list | Nothing new reaches it. Its tokens still expire after 15 minutes |
| Member removed | Everything else | Peers refuse it within seconds |
| Person removed | Everything else | Peers refuse their keys within seconds |

## Security

- **The control plane decides who is a member and who has which role.**
  Protect it as you would an identity provider: admins only, SSO, and an
  audit record of every change.
- **The network's key** can change who is a member and who has which role.
  It exists only on the control plane and in its backups and exports, so
  protect those the same way.
- **A compromised member** can act only as itself and as the people signed
  in on it, within each target's cap. Remove it, or rotate its key with
  RFC 043. Peers refuse the old key once the change reaches them.
- **Writing DAGs is remote code execution.** It needs `developer`, which the
  default grants give to the network's admins alone. A machine that does not
  trust a network caps it at `operator`.
- **Clock skew.** Members accept tokens up to 5 minutes outside their own
  clock.

## Compatibility

- A network is off until `dagu network init` or `dagu network join`. A
  server that never joins behaves as today.
- **RFC 002, goal 5.** A call between members needs Dagu Cloud only when its
  path is the Dagu Cloud relay. With Dagu Cloud as the control plane, joins,
  sign-ins, removals, and grant changes need it, and runs do not.
- **Spec 108.** A worker that is a member dials its coordinator by member ID,
  so the coordinator can be behind NAT. RFC 029 invites keep working outside
  a network.
- **Roles.** A member's own users, API keys, and grants work as before. A
  call through a network gets its role from the network's grants and the
  member's cap alone.
- **Mixed versions.** Members state the operations they support. An older
  member refuses an unknown request with a clear error.

## Decisions

| Question | Proposal | Reason |
| --- | --- | --- |
| **1.** Where is membership kept? | One control plane per network | Trust between pairs costs N² and makes removal touch every peer |
| **2.** Where does it run? | A Dagu Cloud workspace or one self-hosted Dagu | Local-first needs one without Dagu Cloud |
| **3.** Consensus? | None. The control plane is the only writer | Membership changes are rare and off the run path |
| **4.** Who keeps a remote run? | The target | One owner (RFC 046), and the target's people control their machine |
| **5.** How is a member identified? | The server's RFC 043 key, in the list | No certificates, expiry, or renewal |
| **6.** Token format? | JWT with RFC 8693 `act`, 15 minutes | A standard for delegation; RFC 043 already signs JWTs |
| **7.** First paths? | LAN, direct, tailnet, relay | The relay alone reaches every member |
| **8.** The caller's YAML on another member? | Only with `developer` | It is remote code execution, as writing a DAG is on one server |
| **9.** What may grants match? | Admin labels only | Facts are a member's own claims |
| **10.** YAML key for one member? | `node`, beside `nodes` | `nodes` runs on every match; `worker_selector` stays for worker pools |
| **11.** One key for every network? | Yes | Each control plane decides membership on its own |
| **12.** Crossing between networks? | Only through a namespace in both caps | The machine's admin makes that choice |
| **13.** What names a network? | Its own key, apart from any server's | The network can change hosts, and every host keeps its own key |
| **14.** How does a network change hosts? | Export and import of its key and state | One way to move, restore, and leave Dagu Cloud |
| **15.** What decides a call's rights? | The lower of the network's grant and the member's cap, in the roles of Spec 112 | Two owners decide the two sides, with the words of one Dagu server |
| **16.** Whom does a call act for? | The person, from members where they signed in; the member, elsewhere | A person's key never leaves their member, so no member can claim a person |

## Rollout

Each step ships for the CLI, REST, MCP, and the UI together.

| Step | Ships |
| --- | --- |
| 1. Joining | `dagu network init`, `invite`, `join`, `leave`, `list`, `export`, `import`; member records; caps; several networks; members on the **Nodes** page |
| 2. Transport | Dial by member ID over LAN, direct, tailnet, and relay; `dagu relay`; workers that reach a coordinator behind NAT |
| 3. Remote runs | DAGs and agents on other members; `node` in YAML and MCP; sign-in, grants, caps, and call tokens; the run tree |
| 4. Control | Messages, approvals, stop, and retry across members |
| 5. The caller's YAML | Writing DAGs on other members and `with.send`, with sandboxes; artifacts by hash |
| 6. Later | Hole punching, trust between networks |

## Performance

- **Idle member.** One relay connection, with a keepalive every 30 seconds
  that the relay answers itself, and one idle watch on the control plane. No
  disk scans. Runs that stay local do no extra work.
- **Remote run.** One submit, then one event stream while the parent waits.
  Events arrive only on change, about 1 KB each, and the stream closes when
  the child ends.
- **Storage.** About 1 KB per run that crosses machines. About 2 KB per
  member record, and about 200 bytes for each member a person signed in on:
  10,000 members take about 20 MB on the control plane and in each member's
  copy, updated by changes only.
- **Control plane.** 10,000 members hold 10,000 idle watches. A change is
  signed once and written to each watch. No run passes through it.
- **Several networks.** Each network adds one relay connection and one watch.
- **Relay.** Carries traffic only between members with no better path.
  Artifacts move only when opened.

## Alternatives

| Alternative | Why not |
| --- | --- |
| One coordinator for everything | A single point of failure, the NAT problem of Spec 108, and laptops that sleep |
| A VPN as the integration | Reachability only: no runs, delegation, or policy over actions. A tailnet stays one of the paths |
| WireGuard (wireguard-go) between members | A TUN device and admin rights on every machine, no NAT traversal of its own, and a second identity beside the RFC 043 keys |
| tsnet with a control server of Dagu's own, as Headscale does | An undocumented control protocol, one tsnet node per network, and a second key per member |
| State spread over members (signed statements, or consensus among a few servers) | More parts than rare, off-path changes need |
| A network named by its control plane's address | Changing hosts would make every machine join again |
| Certificates from a network CA | Expiry, renewal, and revocation lists for what a list of keys gives |
| Biscuit tokens | Offline narrowing a network does not need: a token goes one hop, and `role` narrows it |
| A policy language of the network's own, with its own actions, approvals, and a check of every member a call passed | A second set of words beside Dagu's roles, and refusals that are hard to explain |
| Members that vouch for the person they forward | One compromised member could act as anyone |
| Runs kept in Dagu Cloud | Breaks local-first |
| A2A between members | One message per task, no commands, no logs |
| libp2p | Large, with relays made for little data; identity, authority, and runs still have to be built |

## Open questions

- Should `dagu network join` offer to publish an `assistant` agent? Proposal:
  offered, off by default.
- Should `worker_selector` also match members, so existing DAGs move to the
  network unchanged?
- How does one network trust a narrow set of another network's members, such
  as a supplier's, without each machine joining both?
