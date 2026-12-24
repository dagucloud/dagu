# Spec: Node Targeting

## Status

Partially implemented. The `nodes` step field, the `node` DAG field, their
validation, running a step as one child run per node, binding SSH nodes into
their child runs, the `node` namespace, the records of node runs with the
API that reads them, narrowing a run to listed nodes, and retrying only the
nodes that did not succeed are implemented. Conformance covers validation
through `dagu validate`, runs through `dagu start` against SSH servers the
test harness starts, node runs through the API, narrowed runs through `dagu
start`, `dagu start --from-run-id`, and `dagu retry`, retries of steps
with nodes through `dagu retry`, and a run started bound to a worker node
through `dagu start-all` and a worker. Bound runs and steps with nodes on
SSH nodes run on workers too, worker nodes match as SSH nodes do, and a
run bound to a worker node runs on that worker, whether it is a child or
was started bound to the node; Go integration tests cover these. With
namespaces on, conformance covers a step of another namespace's DAG on a worker
node, started through the API. Further sections are added as RFC 013
lands.

## Scope

This spec defines how a workflow names the inventory nodes ([RFC 012](../rfcs/012-node-inventory.md))
a step runs on, which steps and DAGs may do so, how such a step runs one
child run per node, and how a child run reaches its node. It does not define
the inventory, its credentials, or its host key checks.

## Goal

A workflow names the hosts it acts on by role, and a mistake that would send
commands to the wrong place fails validation instead of running.

## Behavior

### The `nodes` field

`nodes` is an optional field of a step. It takes one of:

- a selector string: label filter terms separated by commas, as
  [Spec 087](087-label-filters.md) defines, such as `web,env=prod,!canary`;
- a list of selector terms, such as `[web, "!canary"]`;
- an object:

| Field | Default | Meaning |
| --- | --- | --- |
| `labels` | Required | A selector, as a string or a list of terms |
| `max_concurrent` | `1` | Nodes running at once, an integer from 1 to 1000 |
| `keep_going` | `false` | Whether the remaining nodes start after one fails |

A selector that holds a reference, such as `env=${params.env}`, is checked
when the step starts. Every other selector is checked when the DAG is
validated. A YAML scalar that starts with `!` is quoted, since YAML reads a
leading `!` as a tag.

`nodes` is allowed on a `dag.run` step and on command steps: `run`,
`command`, or `script` with no `action`, `ssh.run`, and `sftp.upload` and
`sftp.download`. A step with `nodes` runs on each node, so a DAG-level
`container` or `ssh` does not apply to it, and a `run` step under either is
still a command step.

### The `node` DAG field

`node: required` makes a DAG run only bound to one node: as the child of a
`dag.run` step with `nodes`, or started with exactly one node. `required` is
the only value. A worker selector given when such a DAG is started or
enqueued is refused, since the bound node decides where it runs.

### Running a step on its nodes

When a step with `nodes` starts, after its dependencies and preconditions,
its selector is resolved and matched against the namespace's nodes: the nodes
of its inventories and its worker nodes
([Spec 088](088-node-inventory.md#worker-nodes)), alike. Every namespace
shares the worker nodes ([Spec 088](088-node-inventory.md#namespaces)), so a
run of any namespace, or of a library DAG, matches them.

- Each part of a term that holds a reference must resolve to one label key
  or value, so a value from the run cannot add a term, negate one, or widen
  the match. `env=${params.env}` works with `prod` and fails with
  `prod,!canary`.
- The matched nodes are taken in name order. A step matches at most 1,000.
- A disabled node is not run. A step whose matched nodes are all disabled
  fails. A worker node has no `disabled`.

Each enabled node gets its own child run, bound to that node:

- On a `dag.run` step, the child runs the named DAG, which must declare
  `node: required`. The step fails before any child starts when it does not.
- On a command step, the child runs that step alone, in a `node: required`
  DAG with the parent DAG's settings. The step may be a handler, from the
  DAG or from the base config. The step reads what it would read
  without `nodes`: the parent run's params, its env, and the outputs of
  earlier steps.
  `timeout_sec`, `retry_policy`, and `fail_on` apply
  to each node's run of the step. `depends`, `preconditions`, `continue_on`,
  and `output` apply to the step with `nodes`.

A child bound to an SSH node runs on the host that runs its parent, even
when the default execution mode is distributed. A child bound to a worker
node runs on that worker, dispatched by its ID. A matched worker that is
offline when its child is dispatched, by the rule of
[Spec 088](088-node-inventory.md#worker-nodes), fails its node at once
rather than waiting for it, and a worker lost during the child run fails
its node as a lost worker fails any run.

Nodes start in name order, at most `max_concurrent` at a time.
`defaults.max_concurrent` does not apply. With `keep_going: false`, no node
starts after a node fails: the nodes running finish, and the rest do not
start. With `keep_going: true`, every node runs. Either way the step fails
when a node failed. Aborting the step stops the nodes not started and aborts
the running children. Otherwise the step's status follows `parallel`
([Spec 018](018-parallel-and-foreach.md)).

The step writes `parallel`'s aggregate to its standard output, with one entry
per matched node, in name order. Each entry adds `node`. A node that did not
run has the status `not_started`, `disabled`, or `removed`
([Retrying a step with nodes](#retrying-a-step-with-nodes)), and counts in
`summary.total` only. When the aggregate would exceed `max_output_size`, its
entries and `outputs` leave out the outputs, which each child run keeps.

```json
{
  "summary": {"total": 3, "succeeded": 1, "failed": 1},
  "results": [
    {"node": "web01", "name": "deploy-one", "dagRunId": "...", "status": "failed"},
    {"node": "web02", "status": "disabled"},
    {"node": "web03", "name": "deploy-one", "dagRunId": "...", "status": "not_started"}
  ],
  "outputs": []
}
```

The step's status details list the matched nodes in name order. A disabled
or removed node shows as skipped.

### Bound runs

A run bound to an SSH node reaches the node as a run with DAG-level `ssh`
reaches its host. Steps with no action, `ssh.run`, and `sftp.*`, including
handlers and `foreach` bodies, connect to the node, through its bastion.
Other actions run where the run runs. Fields under the `with` of an
`ssh.run` or `sftp.*` step override the node's, except that a step that sets
`with.host` or `with.ip` connects to that host as it would outside a bound
run. A key or a password under `with` replaces all of the node's
credentials. `with.known_host_file` and `with.strict_host_key` are errors,
since a node's inventory decides which host keys it accepts, and so is
`with.bastion`, since the node connects through the bastion its inventory
sets.

The node's credentials resolve once per run, before its first step, when a
step connects to the node, and join the run's masking. A run whose steps
never connect resolves none. Each hop accepts only its own node's
`host_key` or trusted key, unless the node sets `strict_host_key: false`. A
refused key fails the step before any credential is sent.

A run bound to a worker node runs every step on that worker, as any run
dispatched to it does. The node has no SSH connection, so an `ssh.run` or
`sftp.*` step that sets no `with.host` or `with.ip` fails the run before any
step starts.

A run started bound to a worker node ([Narrowing a run](#narrowing-a-run))
is dispatched to that worker by its ID each time it starts: by `dagu start`,
including `--from-run-id`, `dagu restart`, and `dagu retry`, by the start,
start-sync, retry, and edit-and-retry requests, by the resume of a waiting
run, and by the scheduler when a queued run leaves the queue, as an enqueued
or rescheduled run does. It never runs on the Dagu host or on another
worker:

- It goes to its worker whatever the default execution mode, through a
  coordinator. Where `coordinator.enabled` is false, the command or the
  request (503)
  fails it before any attempt exists, and the scheduler fails the queued
  run (`node "tokyo-gw" is a worker node: a run bound to a worker node
  reaches its worker through a coordinator, and none is configured`).
- The run records the worker node it is bound to, as `boundWorker` in its
  status, when it is enqueued or first runs, and its retries, its restart,
  its resume, and edit-and-retry runs from it keep it. The node is read
  again each time the run is dispatched: a worker that is offline then, by
  the rule of [Spec 088](088-node-inventory.md#worker-nodes), fails the
  run at once, with `worker node "tokyo-gw" is offline`, rather than
  waiting for it. A start, a retry, a restart, or a resume fails before any
  attempt exists, a request with 409, and a queued run fails.
- A worker that is up but does not support something that the run needs, such as
  connections, an identity, `agent.run`, chat steps, or namespaces, fails the
  run at once in the same way, with what the worker lacks (`worker node
  "tokyo-gw": no worker runs agent.run: upgrade the matching workers`). A worker
  that sent no heartbeat for 5 seconds may be restarting in a newer version, so
  a queued run stays queued until that worker is back or offline.
- A run already handed to the coordinator, which waits for its worker to
  poll, does not wait for a worker that is gone. Once the worker has sent no
  heartbeat, and the run's task has waited, for the coordinator's
  `worker_wait_timeout` (the stale heartbeat threshold when that is 0), the
  coordinator fails the run, with `worker node "tokyo-gw" is offline and did
  not take the run within 2m0s`, or `worker node "tokyo-gw" was removed
  before it took the run` when the worker was removed, and the run releases
  its queue slot. A worker that polls under the same node ID before then
  still takes the run, and a coordinator that has just started waits that
  long before it judges any worker gone.
- A name that no longer names the recorded worker node, because the worker
  was forgotten or an inventory node, which wins a name from a worker, took
  it, fails the run the same way (`node "tokyo-gw": the run was started
  bound to that worker node, which it no longer names`), so the run never
  becomes bound to another node. A new start reads the name as it is then.
- A `node: required` DAG sets no `worker_selector`, and a worker selector
  given when it is started or enqueued is refused, so the node alone
  decides where the run runs.

### Runs on workers

A step with `nodes` and a bound run behave on a worker as on the Dagu host.
The worker reads nodes from the coordinator: the nodes a step's selector
matches, a bound run's node and its bastion, and the host keys trusted for
them, each lookup once. A node's credentials resolve through the
coordinator as well, which serves a ref only to an attempt whose DAG has a
step with `nodes` or is `node: required`, and only when the connection of
the enabled node that the run names, or of its bastion, uses the ref. Host
keys are checked on the worker, against the node's `host_key` or the key
trusted when the run looked the node up. A run never trusts a key.

The child runs of a step with `nodes` bound to SSH nodes run on the worker
that runs their parent, and those bound to worker nodes run on those
workers. When a child DAG file whose name holds a reference, such as
`dag: deploy-${params.app}`, runs on the worker that runs its parent, the
coordinator serves it no nodes and no registry secret, neither a
`secrets:` entry that uses `ref` nor an SSH `{secret: ...}` credential: it
serves those only to a run's DAG and the child DAGs the run names as
written, in its steps, `foreach` bodies, and handlers. Such a child that
needs either fails. Its runtime profile is served for no workspace, or for
the workspace of a DAG the run reaches by names as written that runs a
child whose name holds a reference; a child that names another workspace
fails. A `secrets:` entry that uses `provider` resolves on the worker.
A child named as written, a child dispatched to a worker, such as one with
`worker_selector` or bound to a worker node, and a child whose parent runs
on the Dagu host read both. Each child run reads its own node again, so a
run never reuses an answer another run read. A worker that cannot reach
the coordinator, or whose coordinator answers no lookup, fails the step or
the run as an unreadable inventory does.

### The `node` namespace

Every value-resolved field of a bound run reads its node:

| Reference | Value |
| --- | --- |
| `${node.name}` | Node name |
| `${node.host}`, `${node.port}`, `${node.user}` | Connection fields. `port` is `22` when the node sets none. A worker node has only `host`, the host its worker reports; `port` and `user` are empty |
| `${node.description}` | Description, empty for a worker node |
| `${node.labels}` | Labels, sorted and comma-separated, as `key` or `key=value` |
| `${node.labels.<key>}` | The value of the label with that key, empty for a label with no value |
| `${node.labels."<key>"}` | The same, for a key with a dot, such as `gpu.type` |

Outside a bound run, a `${node.*}` reference is kept as text, with a
runtime-only notice. A run with a variable named `node`, such as a step
output, reads `${node.<path>}` as a JSON path into that variable instead,
as it did before the namespace.

### Narrowing a run

A run can carry a list of node names. In every step with `nodes` of the
run and of its child runs, a node runs only when the step's selector matches
it and the list names it. The 1,000-node limit applies after the list.

| Surface | List |
| --- | --- |
| `dagu start`, `dagu enqueue` | `--node`, repeatable |
| API start, start-sync, and enqueue, for a DAG file or an inline spec | `targetNodes` |
| MCP `dagu_execute` start and enqueue | `targetNodes` |
| Web UI run dialog | a Node field, for a `node: required` DAG only |

The list is checked when the run is started or enqueued, before it exists,
and a mistake fails the request:

- each name must be a node of the namespace, compared without case, so a
  mistyped name never starts a run;
- a `node: required` DAG takes exactly one node, an inventory node or a
  worker node, and the run is bound to it as a child of a `dag.run` step
  with `nodes` is ([Bound runs](#bound-runs)).
  The start and enqueue requests refuse such a DAG without a node; `dagu
  start` and `dagu enqueue` record a run that fails before any step;
- any other DAG takes a list only when a step, a `foreach` body, or a
  handler sets `nodes` or runs a child DAG;
- a start of selected steps takes no list.

A narrowed run is dispatched as any run is, and a run dispatched to a
worker carries its list there. A run of any namespace may name a worker
node, since every namespace shares them; it may not name another namespace's
inventory node (`node "web1" is not a node of the namespace`). The scheduler
does not yet send a queued run of a namespace other than the default one to
a worker, so such a run bound to a worker node fails when it leaves the
queue.

The run keeps the list, spelled as the inventory spells the names, in its
status. Queued runs, retries, edit-and-retry runs, and `dagu restart` keep
it. A new run from a run, by `dagu start --from-run-id` or the reschedule
request, keeps it too, as it keeps the run's params, and checks it again as
a start does, so `--from-run-id` takes no `--node`. Run details carry the
list as `targetNodes`, the run header shows it unless it names only the
node the run is bound to, and the audit entry of the start or reschedule
records it.

A step whose selector matches nodes, none of which the list names, is
`skipped`, and the skip does not block the steps after it, as a step skipped
by a precondition would. A run whose list leaves every step with nodes that
matched nodes without a node, those of `foreach` bodies and of its `dag.run`
child runs included, fails with `no listed node was selected`. The steps
decide this before the handlers run, as they decide any other failure, so
the handlers that run are those of the failure. A run whose steps leave no
listed node and match none, and whose handlers with nodes then leave every
one of them without a node, fails the same way after its handlers. A step
that matched no node, such as one a precondition skipped or a `foreach`
with no items, does not count. A retry counts what the attempts before it
did, so the steps it keeps still count.

A child run of a narrowed run, started by `dag.run` or `dag.enqueue`, keeps
the list, on a worker too. A `dag.run` child run runs where its parent runs, so a child DAG
that selects workers fails the step that starts it, and it does not fail
for the list: its steps count toward the run it is part of. A `dag.enqueue`
child run is a run of its own, may select workers, and fails for the list
as any run does.

### Retrying a step with nodes

A retry of a run, by `dagu retry` or the retry request, with or without a
step, runs a step with nodes again only on the nodes that did not succeed:

- The step takes its nodes from the records of the latest attempt that
  recorded them ([Viewing node runs](#viewing-node-runs)) when it can read
  them, and does not match its selector again. Those are the nodes its first
  attempt matched, unless an attempt since matched the selector again, as
  described below. A node added to the inventory since is not added. A later
  retry keeps the same nodes, also after an attempt that reset the step
  without running it.
- A node whose child run succeeded or partially succeeded keeps its result
  and does not run.
- Any other node runs its recorded child run again, as `dagu retry` retries
  a run, or starts it if it never started. The node is read from the
  inventory as it is now: its connection settings and credentials, and
  whether it is disabled. A node disabled now does not run, and keeps its
  child run for a later retry.
- A node that has left the inventory since, and whose child run did not
  succeed, is `removed`. It does not run, does not fail the step, and counts
  in `summary.total` only. The step fails when every node it keeps is
  removed or disabled and none kept a result ([Errors](#errors)).
- After the run's process died during the step, the retry does the same.
  A child run still recorded as running runs its unfinished steps again.

If a process stops while holding a DAG's run lock, a start, retry, or
status change that needs the lock can fail with
`failed to acquire lock for dag-run` while the lock is fresh. Creating
a child attempt needs the root DAG's lock and can fail with
`failed to acquire lock for sub dag-run`. Once the lock is more than 30
seconds old, a later operation can take it over and proceed.

A step whose previous attempt recorded no nodes, such as one whose selector
failed or one recorded before this version, matches its selector again, and
so does a step whose records cannot be read or parsed, with a warning in the
run log. Such a step can then run on a node added since, and a later retry
keeps the nodes it records then. A step that a run
reused from another run, as `--reuse-from`, `--only` with `--outputs-from`,
and edit and retry reuse steps, matches its selector too, since that run's
child runs are not this run's.

The run view labels the retry of a step with nodes **Retry failed nodes**,
with the number of its nodes that failed, were aborted, or did not start.
The confirmation of a retry of a root run states that number for all its
steps with nodes.

### Viewing node runs

A step with nodes records the run of each node it matched beside its log
files, outside the run status, so a step over many nodes does not grow the
status. A record holds the node, its status, its child run, and when the run
started and finished. Once the child run returns, the times are the child
run's own, so a child that a retry reused keeps the times it ran. Once the
child run finishes, the record adds how many
of its steps succeeded and the step that failed last. A node's status is one
its child run reached, or `not_started`, `running`, `disabled`, or
`removed`. A child run that returned while still queued, running, or not
started, as one that a retry reused can, is `failed`, as the step counts it. One that returned
waiting for approval stays `waiting`. The step
records its nodes before any of them starts, again at most once a second
while they change, and once more when it ends. A node running when the step
is aborted is `aborted`. When the run stops without that last write, as when
its process dies, a node still recorded as running reads as `aborted` once
the step is aborted, and as `failed` once the step ends otherwise.

`GET /dag-runs/{name}/{dagRunId}/node-runs` lists a run's node runs, and
`GET /dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/node-runs` those
of a sub-run:

- `steps` names the steps with nodes that recorded, in run order, with
  their counts by status. A partially succeeded run counts as succeeded and
  a rejected one as failed.
- `items` holds one row per node, with its run for each of those steps that
  matched it.
- Rows with a failed, aborted, or rejected run come first, then rows with a
  running or waiting run, then the rest, each group in node name order.
  `failedOnly=true` keeps only the first group. `page` and `perPage` page
  the rows.

Run details carry the same counts as `nodeRuns` on each step with nodes
that recorded, and a bound run's node as `boundNode`. A run recorded before
this version has no rows and no counts.

## Errors

`dagu validate` fails, naming the field, when:

- `nodes` is on any other step, or on a step that also sets `parallel`,
  `foreach`, `worker_selector`, `container`, or `repeat_policy`;
- `with.host` or `with.ip` is set on an `ssh.run` or `sftp.*` step with
  `nodes`, since each node gives the host;
- `with.shell_packages` is set on a step with `nodes`;
- a `dag.run` step with `nodes` sets `fail_on.output`, since the step writes
  only a summary of its node runs; set it in the child DAG;
- an `sftp.download` step with `nodes` has a `with.destination` that does not
  use `${node.name}`, since every node would write the same local path;
- a selector without a reference has an invalid term or no terms, or a list
  form has an empty term;
- the object form has an unknown field, no `labels`, a `max_concurrent`
  outside 1 to 1000, or a `keep_going` that is not a boolean;
- `node` has a value other than `required`;
- a `node: required` DAG sets `ssh`, `container`, or `worker_selector`
  (`local` included), or has a step with `nodes`;
- a DAG with a `workspace` label sets `node: required` or has a step with
  `nodes`, since inventories belong to the installation's one namespace until
  workspaces become namespaces.
- a command step in a `foreach` body sets `nodes`, since each node's child
  run finds its step by name among the DAG's steps and handlers; a `dag.run`
  step there may set `nodes`;
- a handler with `nodes` has the name of a step with `nodes`, such as a step
  named `onSuccess` beside a `success` handler.

`dagu start`, `dagu enqueue`, and the start and enqueue requests fail
before any run exists when a node list names a name that is not a node of
the namespace (`node "web1" is not a node of the namespace`), is given for a DAG
that has nothing to narrow, or starts selected steps. The
start, enqueue, and reschedule requests also fail so for a `node: required`
DAG without exactly one node, and a reschedule for a list that no longer
passes these checks. `dagu start` refuses `--node` with `--from-run-id`.

`dagu start`, `dagu retry`, `dagu restart`, and the start, retry, and
resume requests fail before any attempt exists when they bind a run to a
worker node whose worker is offline (`worker node "tokyo-gw" is offline`),
when the run was started bound to a worker node its name no longer names,
and when `coordinator.enabled` is false. A queued run bound to a worker
node fails before it starts for the same reasons.

A step with `nodes` fails before any node starts, with the error, when:

- a reference in its selector resolves to anything but one label key or
  value;
- its selector matches no nodes (`selector matched no nodes: <selector>`),
  only disabled nodes, or more than 1,000;
- it is retried, and each of its recorded nodes has left the inventory or is
  disabled, with none that keeps a result;
- the inventory cannot be read;
- it is a `dag.run` step whose child DAG does not declare `node: required`.

A run fails before any step starts when:

- it is a `node: required` DAG started without a node, or with a list of
  other than one node;
- it is bound to a node that is not in the inventories, or is disabled;
- it reads `${node.labels.<key>}` for a label its node lacks, naming the
  node and the key;
- it reads a `${node.<path>}` that the namespace does not define, such as
  `${node.nmae}`, naming the reference;
- a credential of its node is a secret ref that does not resolve, naming the
  field and the ref;
- it is bound to a worker node and does not run on that worker;
- it is bound to a worker node and has an `ssh.run` or `sftp.*` step that
  sets no `with.host` or `with.ip`.

A step of a bound run fails, naming the hop, when its node's or bastion's
host key is unknown or has changed.

A node of a step with `nodes` fails, without its child run, when it is a
worker node whose worker is offline (`worker node "tokyo-gw" is offline`).

## Examples

`rollout` starts `deploy-one` once for each node that matches
`web,env=prod`, one node at a time, and each child run is bound to its
node. `clean` runs its command on each of those nodes.

```yaml
steps:
  - id: rollout
    action: dag.run
    with:
      dag: deploy-one
    nodes:
      labels: web,env=prod
      max_concurrent: 1
  - id: clean
    run: rm -rf /tmp/app-cache
    nodes: web,env=prod
---
name: deploy-one
node: required
steps:
  - run: systemctl restart app
```
