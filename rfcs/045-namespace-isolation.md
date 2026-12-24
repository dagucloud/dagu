# RFC 045: Namespace Isolation

- **Status:** Proposed
- **Date:** 2026-12-24
- **Builds on:** [RFC 003](003-projects.md) (namespaces, on for every server
  from v3.0), [RFC 029](029-built-in-peer-tls.md) (worker invites and
  certificates), and [RFC 043](043-workload-identity.md) (workload identity)
- **Amends:** RFC 029 (invites and certificates name namespaces), RFC 043
  (trust boundary), and [Spec 102](../specs/102-namespaces.md) (workers per
  namespace, runs of library DAGs)
- **Affected areas:** `service/coordinator`, `service/worker`,
  `service/scheduler`, `service/frontend`, `dispatch`, `intake`, `persis`
  (invites, dispatch), `spec`, `cmn/config`, `cmd`, `proto`, `api/v1`, `ui`,
  `charts/dagu`, `specs` (003, 035, 082, 088, 089, 102, 108, 116),
  `conformance`, and `docs`

## Summary

Let teams share one Dagu server without being able to use each other's
workload identities, secrets, and runs.

Two rules do it:

1. **A worker joins for namespaces.** The invite names them, and the
   coordinator signs them into the worker's certificate. The worker gets runs
   of those namespaces only, and every call that it makes is limited to them.
2. **The server runs nothing for a DAG.** With `isolate_namespaces: true`,
   everything that a DAG author writes runs on a worker that joined for the
   run's namespace.

Dagu does not hide a worker's credential from the steps on that worker. It
makes the credential useless outside the worker's namespaces.

```text
                     server, scheduler, coordinator
                     data directory, signing key, secrets
                     no DAG's code runs here
                        |                         |
      certificate: payments          certificate: research
                        |                         |
                 +------v-------+          +------v-------+
                 | worker       |          | worker       |
                 | payments     |          | research     |
                 | steps        |          | steps        |
                 +--------------+          +--------------+
```

A server with one namespace, or whose teams trust each other, changes nothing.

## Problem statement

Namespaces separate what people see and change in the UI and the API. They do
not separate workflow code ([Spec 102](../specs/102-namespaces.md)). A server
and all its workers are one trust domain:

- A worker reports its own labels and says itself that it serves namespaces.
  Nothing ties either to its certificate.
- A DAG chooses its worker with `worker_selector`, so its steps can run on any
  worker, or on the server's host.
- A step runs as the OS user of the worker, with that user's access. This
  includes the worker's connection to the coordinator, which is trusted with
  the runs of every namespace.

A run brings a worker its definition, parameters, files, state, secrets,
connection tokens, and identity tokens. So whoever can write a DAG in one
namespace must be trusted with all of them. A cloud role that trusts the `sub`
of one namespace trusts, in fact, every DAG author of the server.

One fix alone does not help. If only the labels were fixed, a DAG could still
select another team's worker. If only the selection were limited, a worker
could still ask for any run.

## Goals

1. A DAG author of one namespace cannot get an identity token, a secret, a
   connection token, or a run of another namespace, nor read or change its
   DAGs, state, logs, and artifacts.
2. A worker's host that is taken over exposes only the
   [group](#one-worker-one-team) of namespaces that the worker serves.
3. A company gets this with one setting and one command per team. Only DAGs
   that need the server's host change.
4. A server that does not use it behaves as before.
5. An admin can check whether a server is isolated, and if not, why.

## Non-goals

- **Isolation inside one namespace.** Its DAG authors trust each other. A
  `sub` that names one DAG does not bind the authors beside it.
- **Isolation of steps on one worker.** See
  [One worker, one team](#one-worker-one-team).
- **Protection from the server's admin.**
- **Fair use.** Namespaces share the server's queues, disk, and CPU.

## Threat model

| Attacker | Reaches today | Reaches with isolation |
| --- | --- | --- |
| DAG author of one namespace | Every namespace | Their namespace, and those that share a worker with it |
| Someone who controls a worker's host | Every namespace | The namespaces in the worker's certificate, and those that share a worker with them |

A DAG author is anyone whose text becomes a run: through the UI, the API, MCP,
git sync, or an inline spec.

What remains:

- **Admins, and whoever controls the server's host.** The data directory holds
  the signing key, the CA, and the secrets of all namespaces.
- **Library DAGs.** They run in the namespace that calls them. Only admins
  change them, as today.
- **Grants.** Someone with a server-wide developer role, or with write access
  to several namespaces' repositories, is a DAG author of each.
- **A `sub` with the scope `server`.** Every namespace can get it. See
  [What a `sub` binds](#what-a-sub-binds).
- **Bugs in Dagu.** All namespaces share one server process.

## Design

### A worker joins for namespaces

```sh
dagu worker invite --address dagu.example.com:50055 --namespace payments
```

- `--namespace` can be given several times. The REST API, the MCP action, and
  **Add worker** take the same list. Only admins create invites, as today.
- The invite's record stores the IDs of the namespaces. When a worker
  enrolls, the coordinator writes them into the certificate, one URI each:
  `urn:dagu:namespace:<id>`. The worker cannot choose or change them, and a
  renewal keeps them.
- An invite without `--namespace` gives a certificate without namespaces. It
  serves every namespace, as today, until isolation is on.
- The certificate holds the namespace's ID, not its name. A namespace that is
  deleted and created again under the same name has a new ID and no workers.
- A certificate never changes its namespaces. To change a worker's, remove it
  and join it again from a clean host or container, because code of the old
  namespace may have altered the host.

**Why namespaces, and not labels or pools.** A namespace already owns the DAGs,
secrets, connections, and grants that are to be protected, and the coordinator
knows the namespace of each run from its own records. Labels describe what a
worker can do, and DAG authors choose them. A pool would be a second object
whose only effect on security is its list of namespaces. A reusable invite
already joins a group of equal workers.

Labels keep their meaning. Inside its namespaces, a worker still reports them
freely, and `worker_selector` still matches them.

### One rule for both directions

A run may be on a worker only if the worker's certificate names the run's
namespace. The rule decides which runs a worker may take and which workers a
DAG may reach, so an author lands only on workers that serve their namespace.

| Point | What happens |
| --- | --- |
| Save | Nothing is refused. The editor warns about a DAG that [needs the server's host](#the-server-runs-nothing-for-a-dag) |
| Start, enqueue, schedule | With isolation on, a DAG that needs the server's host is refused. The error names the field and what to write instead |
| Dispatch | Only workers that may take the run are candidates, also for `worker_selector` and worker nodes. Without one, the run waits as today, and says `no worker serves namespace "payments"` |
| Claim | The coordinator offers a worker only runs of its certificate's namespaces. **This check is the boundary**; the ones above exist to give early errors |
| Every later call | The run, DAG, state, or file that a call names must be in a namespace of the certificate, on top of what the call checks already |
| Child runs | A child runs in its parent's namespace. The text of a call, a DAG's name or its file, finds a DAG there or in the library, and nowhere else (Spec 102) |

What a worker reports about itself can narrow what it gets, never widen it.

The coordinator applies the rule to each certificate with namespaces, also
while isolation is off. It then limits that worker but separates no teams,
since steps may still run on the server's host and on workers without
namespaces.

### The server runs nothing for a DAG

The server's host holds everything, so binding workers is not enough while
steps can run there. One setting closes it:

```yaml
# config.yaml of the server, the scheduler, and the coordinator
isolate_namespaces: true
```

**Workers only.** With the setting on, nothing that a DAG author writes runs on
the server's host or reads from it. The server parses the YAML, decides when
and on which worker a run starts, and stores what the worker sends back.
Everything else happens on a worker of the run's namespace, and
`worker_selector: local`, which asks for the server's host, is refused. The only
files of that host that a DAG can name are those beside it: in its namespace's
DAG directory, or for a library DAG in the library.

The rest follows from that rule:

| What a DAG has | With the setting on |
| --- | --- |
| Steps, handlers, preconditions, `dotenv`, secrets of the providers `env` and `file` | The worker runs and reads them, also after `dagu start` on the server's host. An explicit start of a library DAG goes to a worker too, while Spec 102 otherwise keeps it on the server. `type: build` is refused, since it cannot run on workers yet |
| `params[].eval` | The run evaluates it once, on its worker, as [Spec 003](../specs/003-value-resolution.md) defines |
| `env` | The worker resolves it. The server gives a DAG no variable of its own environment |
| `queue`, `worker_selector` | The server resolves them from `consts`, the parameters it has, and the DAG's own `env` |
| `dependencies`, `prompt_files` | The server sends them from the DAG's directory or the library. A `working_dir` elsewhere is refused for them |
| `params.schema` | A file beside the DAG. A URL is refused, since the server would fetch it |
| `artifacts.dir` | Refused. Artifacts go to the server's artifact directory |
| `watch` | Refused, since the scheduler would watch its own host |

**Evaluated parameters.** Spec 003 has one exception to the evaluation in the
run. A `queue`, a `worker_selector`, and the `working_dir` of files to send are
needed before the run starts. If one of them reads a parameter with an `eval`,
the process that places the run evaluates it. With the setting on, the server
never does: the start is refused, unless the caller gives the value. A child DAG
that a run calls is placed by the worker of that run, so there the exception
stands.

The setting also decides who gets runs:

- **Certificates without namespaces get no runs.** A new invite must name at
  least one namespace. There is no value for "all".
- **The peer token gets no runs.** It becomes the credential of the server's
  own processes and stays off worker hosts, as does the CA key. A worker that
  finds either in its configuration or data directory takes no runs and says
  why.
- **Every call needs a credential and TLS.** The setting includes
  `coordinator.require_token` and `coordinator.require_tls`. Their defaults do
  not change.
- **Dagu issues the worker certificates.** The coordinator does not start with
  `peer.cert_file`. It then has no CA of its own, and the client certificates
  that it accepts through `peer.client_ca_file` carry no namespaces.
- **People sign in.** The server does not start unless `auth.mode` is
  `builtin`. In the other modes, everyone is an admin.

The setting covers the whole server, not one namespace. A single step on the
server's host can reach all namespaces, whichever it belongs to.

### What a `sub` binds

An identity token names the run's namespace, in the claim `namespace` and,
unless its scope is `server`, in `sub`. The coordinator takes both from its own
record of the run ([RFC 043](043-workload-identity.md)). With isolation on, only
a worker of that namespace can hold the run, so a cloud can rely on the
namespace:

| Scope | `sub` that the cloud trusts | Who can get it |
| --- | --- | --- |
| `namespace` | `server:<id>:namespace:payments` | The DAG authors of the [group](#one-worker-one-team) of `payments` |
| `dag` | `server:<id>:namespace:payments:dag:etl/daily` | The same people. The scope keeps the role from other DAGs, not from those who can write DAGs there |
| `server` | `server:<id>` | Every DAG author of the server. Do not trust it for one team |

- A library DAG that runs in `payments` has the `sub`
  `server:<id>:namespace:payments:library:<path>`. It belongs to the namespace
  that runs the DAG, not to the library.
- The claims `step` and `step_retry`, and the `run_id` of a child run, remain
  what the worker reports. No trust between teams may rest on them.
- With isolation on, `trustBoundary` in the API, `dagu identity show`, and
  `dagu identity setup` say: "Namespaces are isolated on this server. Only
  the DAG authors of a namespace, and of those that share a worker with it, can
  get its sub. A condition on one DAG does not keep these authors apart." With
  isolation off, they say what they say today.

### The worker's credential

A step can reach the credential of its worker, and not only as a file. The
worker executes the run in its own process, built-in actions such as `file`,
`js`, and `sql` included. Steps are child processes of the same OS user. On
most systems, that user can also reach the worker's memory, environment, and
local sockets, and the files of the other runs. Each way to hide the credential
fails somewhere:

| Way | What it needs | Why it is not the boundary |
| --- | --- | --- |
| Separate OS user for steps | Linux and macOS: root or a setuid helper. Windows: a service with the right to log on other users. Docker: a container that starts as root. Kubernetes: a pod that restricted policies refuse | Built-in actions run in the worker's process, so the whole runner would have to move, not only the commands |
| Broker process that holds the credential | The same second OS user, or the broker's memory is as open as the worker's | A step can ask the broker for whatever the worker can ask |
| Steps in containers or sandboxes | A container runtime, gVisor on Linux, or a VM on a Mac. Nothing on Windows | Built-in actions stay outside. Access to the Docker socket is access to the host |
| Short-lived credential for one claimed run | Nothing | Something on the host must claim the next run, and that credential is what a step can reach |

Dagu therefore uses none of them as the boundary between teams. With the
credential, a step can do what its worker can do: take runs of the worker's
namespaces. Its author can already run code there. The boundary is the host,
which works the same on Linux, macOS, Windows, Docker, and Kubernetes, and
needs no root.

Two consequences:

- **Treat the credential as one more secret of the namespace.** Someone who
  could run a DAG there may have a copy. When they leave, remove the
  namespace's workers, delete its reusable invites, and join the workers again,
  as you rotate its other secrets.
- **Code that the namespace itself does not trust**, such as that of an AI
  agent, belongs in a [sandbox](039-sandboxed-steps.md) or a container. That
  protects the worker from the step and is independent of this RFC.

### One worker, one team

Dagu never isolates two steps on the same worker from each other. A worker
belongs to one team, and so does the OS user that it runs as.

Namespaces that share a worker form one **group** and must trust each other.
Groups chain: if one worker serves `a` and `b`, and another serves `b` and `c`,
all three are one group. A worker counts until it is removed or its certificate
expires, also while it is offline. With isolation on, the Workers section shows
the groups.

| Where workers run | Smallest separation between groups |
| --- | --- |
| Linux, macOS, Windows | One OS user and `DAGU_HOME` per group, without administrator rights or access to the Docker socket. One host per group is stronger |
| Docker | One container and data volume per group, without the Docker socket |
| Kubernetes | One worker pool and service account per group. The service account must not read other pools' Secrets or create pods |

A worker may run on the server's host only as another OS user than the server.
For workers of several users on one host, the worker's temporary files move
from the shared temporary directory to its data directory.

### Setup

For two teams, `payments` and `research`, whose people each have a role in their
own namespace only:

1. On the server, set this and restart:

   ```yaml
   isolate_namespaces: true
   coordinator:
     host: 0.0.0.0
   ```

2. For each team, create an invite and run the printed command on the team's
   host:

   ```sh
   dagu worker invite --address dagu.example.com:50055 --namespace payments
   dagu worker invite --address dagu.example.com:50055 --namespace research
   ```

3. Check:

   ```console
   $ dagu namespace isolation
   Isolation: on

   GROUP  NAMESPACES  WORKERS
   1      payments    pay-1, pay-2
   2      research    lab-1
   -      default     none: its runs wait

   Add a worker for default:
     dagu worker invite --address <host:port> --namespace default
   ```

On Kubernetes, each pool gets its own invite. The chart gives each pool its own
service account, and keeps the peer token out of worker pods:

```yaml
isolateNamespaces: true
workerPools:
  payments:
    replicas: 2
    inviteSecret: dagu-invite-payments   # a reusable invite for payments
  research:
    replicas: 1
    inviteSecret: dagu-invite-research
```

On a server that already has workers, join the new ones first, while the old
ones go on. Then turn the setting on, and remove the old ones.

Isolation does not undo the past. A DAG author may hold copies of what the
server's host and the shared workers exposed before: the peer token, the CA key,
the signing key, and secrets. If that matters, start with a new server and data
directory, and replace the secrets.

### What people see

- With isolation off, the UI says nothing about it. The documentation of the
  setting says what it does. A worker that joined for namespaces shows them in
  the Workers section.
- With isolation on, the Workers section lists the groups, each namespace
  without a worker, and each worker that gets no runs with the reason, such as
  `joined without a namespace`.
- `GET /api/v1/workers` returns the same facts. `dagu namespace isolation`
  exits with code 1 when isolation is off or a worker is not bound, so a
  deployment can check it.
- People without a server-wide role see only the workers of their namespaces.

Dagu cannot see how hosts are separated. The status covers its own checks, and
the documentation lists the rest: the table in
[One worker, one team](#one-worker-one-team).

## Failure behavior

| Case | Result |
| --- | --- |
| An invite names an unknown namespace | No invite is created |
| A worker on the peer token or without namespaces connects while isolation is on | It stays connected, gets no runs, and its log and the Workers section say why |
| A `queue`, a `worker_selector`, or the `working_dir` of files to send needs an evaluated parameter while isolation is on | The start is refused and names the field and the parameter |
| `worker_selector` matches only workers of another namespace | The run waits, then fails as for any missing worker. The message does not say that another namespace has such a worker |
| All namespaces of a certificate were deleted | The worker gets no runs and is shown as such |
| Two processes of one server have different values of `isolate_namespaces` | The one that starts later exits and names the other |
| Isolation is turned on while runs are active on the server's host | They finish there. The Workers section says `not isolated yet` until the last one ends |

## Compatibility

- Isolation is off by default. Workers, certificates, invites, and DAGs of
  today keep working.
- Before v3.0, a server has one namespace unless the experimental switch is on,
  so there is nothing to isolate. Separate servers stay the answer there.
- Upgrade every coordinator before the first invite with namespaces. An older
  coordinator would sign a certificate without them, so the invite is refused
  while one is connected to the same data directory. The CLI deletes an invite
  whose answer lacks the namespaces that it asked for.
- With isolation on, a worker from before this feature gets no runs, and the
  Workers section says to upgrade it.
- An older coordinator ignores the namespaces in a certificate and the setting.
  A downgrade ends the isolation.
- On-demand workers ([RFC 005](005-on-demand-workers.md)) join with an invite
  too. A launcher starts containers for one group.

## Performance

No new periodic work. The coordinator reads the namespaces from the certificate
once per connection and matches them in memory during a claim. A certificate
grows by about 60 bytes per namespace. The groups are computed from the workers
list when someone opens it. Nothing is added to runs, and no index changes.

## Verification

Each test runs two namespaces, `a` and `b`, with a worker for each.

1. A client with the credential of `a`'s worker that reports the labels of
   `b`'s worker, or that it serves all namespaces, gets no run of `b`, and no
   identity token, secret, or file.
2. The same client is refused for each coordinator call that names a run, DAG,
   state, file, or child run of `b`. The test goes through the calls of the
   protocol, so a new call without a rule fails it. A call of a child by name
   and by path finds no DAG of `b`.
3. A DAG in `a` with the labels or the node name of `b`'s worker never starts
   there.
4. With isolation on, a client gets no run with the peer token, without a
   credential, or with a certificate without namespaces.
5. With isolation on, no process, file read, file write, or request that a DAG
   in `a` directs happens on the server's host, except reads beside the DAG. The
   test covers every row of the table in [The server runs nothing for a
   DAG](#the-server-runs-nothing-for-a-dag) for each way to start a run:
   start, enqueue, schedule, retry, library DAGs, and child runs.
6. The namespaces of a certificate survive a renewal, a restart, and a new
   display name of the namespace, and not its deletion.
7. An older coordinator, worker, and CLI behave as
   [Compatibility](#compatibility) says.
8. The existing tests for a server with one namespace pass unchanged.

Tests 1 to 5 also run on a real installation before the release. A role that
trusts the `sub` of `b` must then be out of reach of `a`.

## Alternatives considered

- **One server per team.** The baseline. It works today, and it needs no trust
  in this design. It stays the better answer when teams must not share an
  admin, an upgrade date, or an outage, when a rule demands separate systems,
  or when a namespace runs code of strangers. Its cost is one URL, sign-in
  setup, and upgrade per team, and no common view.
- **Bind labels to the certificate.** A DAG could still select another team's
  worker, run there, and use that worker's access.
- **Worker pools as an object.** See
  [A worker joins for namespaces](#a-worker-joins-for-namespaces).
- **Hide the credential from steps.** See
  [The worker's credential](#the-workers-credential).
- **Isolate single namespaces.** One namespace that may run steps on the
  server's host reaches all the others.
- **On by default.** A new install would run nothing until a worker joined.

## Open questions

1. Should managers of a namespace create invites for it? Recommendation: not at
   first. It would let teams add workers without an admin and gives no access
   that a manager lacks, but it opens the coordinator's address and the list of
   invites to more people. Allowing it later changes no format.
2. Must v3.0 wait for this? Recommendation: no. v3.0 states that namespaces do
   not isolate DAG authors, as Spec 102 does, and this follows in a v3.x
   release.
