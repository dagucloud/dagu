# Spec 089: Node Targeting

Node targeting runs one step of a workflow on many hosts. The key `nodes` of a step selects hosts by their labels or
their names, and Dagu runs the step once on each of them.

This step empties a folder on every production web server, one server after the other:

```yaml
steps:
  - id: clean
    run: rm -rf /tmp/app-cache
    nodes: web,env=prod
```

## Scope

This spec defines:

- how a step selects its nodes, and which steps can do so
- the order of the nodes, how many run at once, and what happens when one fails
- what runs on a node, and how a workflow reads the name and the labels of the node
- what later steps get
- how to limit one run to some of the nodes
- how a retry runs only the nodes that did not succeed
- how to see the result of each node

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The inventories, the SSH settings and host keys of a node, and which workers are nodes | [Spec 088](088-node-inventory.md) |
| The syntax of a selector | [Spec 087](087-label-filters.md) |
| `parallel`, which starts a child run for each item of a list | [Spec 018](018-parallel-and-foreach.md) |
| The keys of `ssh.run`, `sftp.upload` and `sftp.download` | [Spec 042](042-ssh-run.md), [Spec 043](043-sftp-transfer.md) |
| Sandboxes, which a step with `nodes` does not use | [Spec 117](117-sandbox.md#which-steps-run-in-a-sandbox) |

## Goal

A workflow names its hosts by their role, such as `web,env=prod`, and not by their addresses. When a host is added
or replaced, the inventory changes and the workflow stays the same.

A mistake must not send a command to the wrong host. A selector that is wrong or matches no node is an error, and
the step then runs on no host.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator is
  the Dagu process that sends runs to the workers.
- **Dagu host**: the host that runs a DAG when no worker does.
- **Node**: a host on which a step can run. It is an SSH node or a worker node.
- **SSH node**: a host that Dagu reaches over SSH. Its settings are in an **inventory**, a named list of hosts.
- **Worker node**: a worker with a fixed name ([Spec 088](088-node-inventory.md#worker-nodes)).
- **Label**: a word that describes a node, such as `web`, or a key with a value, such as `env=prod`.
- **Child run**: a run of a DAG that a step of another run starts.
- **Bound run**: a run that belongs to one node. Its commands run on that node.

## Selecting nodes

### The key `nodes`

`nodes` is a selector, or an object with these keys:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `labels` | string or list | One of `labels` or `names` | The selector |
| `names` | list of strings | One of `labels` or `names` | The [names of the nodes](#selecting-nodes-by-name) |
| `max_concurrent` | integer | `1` | How many nodes run at the same time, from 1 to 1000 |
| `keep_going` | boolean | `false` | Whether other nodes still start [after a node has failed](#when-a-node-fails) |

```yaml
steps:
  - id: clean
    run: rm -rf /tmp/app-cache
    nodes:
      labels: web,env=prod,!canary
      max_concurrent: 5
      keep_going: true
```

A selector is a list of terms, and a node must match all of them. The selector above matches each node that has the
label `web` and the label `env=prod`, and does not have the label `canary`.
[Spec 087](087-label-filters.md#behavior) defines the terms.

A selector is one string with commas, or a YAML list such as `[web, "!canary"]`. Put a string that starts with `!`
in quotes, since YAML gives a leading `!` a meaning of its own.

### Selecting nodes by name

`names` selects a fixed set of nodes, which then need no label:

```yaml
steps:
  - id: inspect
    run: hostname
    nodes:
      names: [web01, web03]
      max_concurrent: 2
```

- The list has at least one name, and each name once. Upper and lower case make no difference.
- A name is literal. It cannot hold a reference or a glob.
- When a name is not a node, the step fails before any node starts, also when the
  [node list of the run](#narrowing-a-run) leaves that name out. The error is `unknown node "<name>"`.
- The bastion of a named SSH node does not run the step, unless `names` has it too.

`nodes: [web, prod]` is a list of label terms, not of names. In everything else, such as the order of the nodes,
disabled nodes and retries, `names` works as a selector does.

### References in a selector

A selector can hold a reference, such as `env=${params.env}`. Dagu then checks the selector when the step starts,
and not when it validates the DAG.

A reference can stand only for one label key or one label value. With `env=${params.env}`, the value `prod` works,
and the value `prod,!canary` fails the step. So the value of a parameter can never add a term or widen the match.

### Which nodes match

Dagu matches the selector when the step starts, after its dependencies and preconditions. It compares the selector
with the SSH nodes of the [namespace](102-namespaces.md) of the run, and with all worker nodes, which every
namespace shares.

A disabled SSH node can match, but does not run. A worker node cannot be disabled.

The step fails before any node starts when the selector:

- matches no node. The error is `selector matched no nodes: <selector>`.
- matches only disabled nodes
- matches more than 1,000 nodes

It also fails when Dagu cannot read the inventories.

## Steps that can have `nodes`

Two kinds of steps can have `nodes`, also as handlers of `handler_on`:

- A **command step** runs its one command on each node. It is a step with `run`, `command` or `script` and no
  `action`, or a step with the action `ssh.run`, `sftp.upload` or `sftp.download`.
- A **`dag.run` step** runs a whole DAG for each node. Use it when each host needs several steps.

This workflow takes each web server out of the load balancer and restarts it, one server at a time:

```yaml
steps:
  - id: rollout
    action: dag.run
    with:
      dag: deploy-one
    nodes: web,env=prod
---
name: deploy-one
node: required
steps:
  - id: drain
    action: http.request
    with:
      method: POST
      url: https://lb.example.com/pools/web/${node.name}/drain
  - id: restart
    depends: [drain]
    run: sudo systemctl restart app
```

`rollout` starts `deploy-one` once for each server. `restart` runs on the server. `drain` sends its request from the
Dagu host, and only uses the name of the server.

The child DAG must have [`node: required`](#the-key-node). Otherwise the step fails before any child run starts.

### Rules for these steps

Validation checks these rules:

- A step with `nodes` cannot have `parallel`, `foreach`, `worker_selector`, `container`, `repeat_policy` or
  `with.shell_packages`.
- An `ssh.run`, `sftp.upload` or `sftp.download` step with `nodes` cannot have `with.host` or `with.ip`, since the
  node gives the host.
- An `sftp.download` step with `nodes` must use `${node.name}` in `with.destination`. Otherwise all nodes would
  write the same local file.
- A `dag.run` step with `nodes` cannot have `fail_on.output`, since its output is only a summary of the nodes. Set it
  in the child DAG.
- A `dag.run` step with `nodes` cannot have `wait_for` ([Spec 119](119-wait-for.md)). Put it on the steps of the child
  DAG.
- In the body of a `foreach` step, a `dag.run` step can have `nodes`, but a command step cannot.
- A command step and a command handler that both have `nodes` need different names. For example, no such step can be
  named `onSuccess` beside a `success` handler, because that is the name of the handler.

A `container` or `ssh` block of the DAG does not apply to a step with `nodes`.

## Running a step on its nodes

Each node gets its own child run, which is [bound](#bound-runs) to the node.

### Order of the nodes

Nodes start in the order of their names, and at most `max_concurrent` of them run at the same time. The default is
1, so that a bad change does not reach every host at once. `defaults.max_concurrent` of the DAG does not change it.

A node whose child run waits for a person does not count as running, so the next node starts. An approval in the child
DAG therefore does not hold back the other nodes. To approve a rollout before it starts, put the approval on a step
before the one with `nodes`.

### When a node fails

A node fails when its child run fails, is aborted or is rejected. The step then fails too. `keep_going` decides only
what happens to the other nodes:

| `keep_going` | After a node has failed |
| --- | --- |
| `false` | No other node starts. The nodes that already run go on to their end. |
| `true` | Every other node still runs. |

When no node fails, the step gets its status from the child runs as a `parallel` step does
([Spec 018](018-parallel-and-foreach.md#when-a-child-run-fails)). For example, it waits when a child run waits for an
approval.

When the step is aborted, Dagu aborts the running child runs and starts no other node.

### Other keys of the step

A command step reads the same values as it would without `nodes`: the parameters and the environment of the run, and
the outputs of earlier steps. It can also read [the values of its node](#values-of-the-node).

Some keys of a command step apply to each node, and others to the whole step:

| Keys | Apply to |
| --- | --- |
| `timeout_sec`, `retry_policy`, `fail_on` | The command on each node. One slow or broken host does not use up the time or the retries of the others. |
| `depends`, `preconditions`, `continue_on`, `output` | The whole step |

On a `dag.run` step, all of these keys apply to the whole step.

### Host of a child run

| Node | Its child run runs on |
| --- | --- |
| SSH node | The host that runs the parent run, also when runs go to workers by default |
| Worker node | That worker |

An offline worker node fails at once, with the error `worker node "<name>" is offline`. A worker that is lost during
the child run also fails its node.

### Result for later steps

The step writes a JSON summary to its stdout, also when a node fails. `results` has one entry for each node that the
step matched, in the order of the names:

```json
{
  "summary": {"total": 4, "succeeded": 1, "failed": 1},
  "results": [
    {"node": "web01", "name": "deploy-one", "dagRunId": "...", "status": "succeeded", "outputs": {"VERSION": "1.4.2"}},
    {"node": "web02", "name": "deploy-one", "dagRunId": "...", "status": "failed", "outputs": {}},
    {"node": "web03", "status": "disabled"},
    {"node": "web04", "name": "deploy-one", "dagRunId": "...", "status": "not_started"}
  ],
  "outputs": [{"VERSION": "1.4.2"}]
}
```

- `status` is the status of the child run, or the reason why the node did not run: `not_started`, `disabled` or
  [`removed`](#which-nodes-run-again).
- `summary.total` counts every entry. A node that did not run counts neither as succeeded nor as failed.
- `outputs` lists the outputs of the child runs that succeeded.
- When the summary would be larger than `max_output_size` of the DAG, Dagu leaves out all outputs. Each child run
  still has its own.

Later steps read the summary and the outputs as they read those of a `parallel` step
([Spec 018](018-parallel-and-foreach.md#results-of-parallel)).

## Bound runs

A run is bound to a node in two cases:

- A step with `nodes` started it.
- A person or a program started a DAG with `node: required` on one node ([Narrowing a run](#narrowing-a-run)).

### The key `node`

`node: required` on a DAG means that the DAG runs only bound to a node. `required` is the only value.

- A run without a node, such as one that a schedule starts, fails before its first step.
- The node decides where the run goes. So the DAG cannot have `ssh`, `container` or `worker_selector`, and Dagu
  refuses a worker selector that is given when the DAG is started or enqueued.
- No step of the DAG can have `nodes`.

### Values of the node

Every field of a bound run that can hold references can read its node:

| Reference | Value |
| --- | --- |
| `${node.name}` | The name |
| `${node.host}` | The address of an SSH node, or the host name that a worker reports |
| `${node.port}` | The SSH port, `22` by default. Empty for a worker node. |
| `${node.user}` | The SSH user. Empty for a worker node. |
| `${node.description}` | The description. Empty for a worker node. |
| `${node.labels}` | All labels, sorted and with commas between them |
| `${node.labels.<key>}` | The value of one label. Empty for a label without a value. |
| `${node.labels."<key>"}` | The same, for a key with a dot, such as `gpu.type` |

A reference to a label that the node does not have, or to a field that does not exist, fails the run before its first
step. The error names the reference or the label.

In a run that is not bound, the reference stays in the text as it is, with a notice. When the run has a variable named
`node`, such as an output of a step, `${node.<path>}` reads a field of that variable instead.

### Runs bound to an SSH node

These steps run on the node, also as handlers and in the body of a `foreach` step:

- steps without an `action`, such as a `run` step
- `ssh.run`, `sftp.upload` and `sftp.download`

Every other action runs on the host that runs the DAG, such as `http.request` in the example above.

**Other settings for one step.** The keys under `with` of an `ssh.run` or `sftp.*` step replace the settings of the
node, with these special cases:

- `host` or `ip` makes the step connect to that host, as it would in a run that is not bound.
- `key` or `password` replaces all credentials of the node.
- `bastion`, `known_host_file` and `strict_host_key` fail the step, because only the inventory decides how Dagu
  reaches a node and which host keys it accepts.

**Credentials.** Dagu reads the secrets of the node once, before the first step, and masks them in the logs. A secret
that Dagu cannot read fails the run, and the error names the field and the secret. A run with no step that connects to
the node reads no secret.

**Host keys.** When the key of the node or of its bastion is unknown or has changed, the step fails before Dagu sends
any credential. The error names the host. [Spec 088](088-node-inventory.md#host-keys) defines which keys a node
accepts, and how to trust one.

A run that is bound to an SSH node fails before its first step when the node is disabled or is no longer in an
inventory.

### Runs bound to a worker node

Every step runs on the worker, as in any run that goes to a worker. A worker node has no SSH settings. So an `ssh.run`
or `sftp.*` step without `with.host` or `with.ip` fails the run before its first step.

The run reaches its worker through the coordinator, even when runs do not go to workers by default. It never runs on
the Dagu host or on another worker. This also holds when the run leaves a queue, is retried or restarted, is edited and
retried, or goes on after a wait.

**When the worker cannot take the run.** The run fails at once in these cases. `tokyo-gw` stands for the name of the
node:

| Case | Error |
| --- | --- |
| `coordinator.enabled` is `false`. | `node "tokyo-gw" is a worker node: a run bound to a worker node reaches its worker through a coordinator, and none is configured` |
| The worker is offline. | `worker node "tokyo-gw" is offline` |
| The worker does not support something that the run needs, often because its version is too old. | `worker node "tokyo-gw": <what it lacks>`, such as `no worker runs agent.run: upgrade the matching workers` |
| On a retry or a restart, the name no longer means this worker: the worker was forgotten, or an SSH node now has the name. | `node "tokyo-gw": the run was started bound to that worker node, which it no longer names` |

[Spec 108](108-peer-transport.md#removal) adds the case of a worker that is being removed.

- A start, a retry, a restart or a resume then records no attempt. An API request gets the status 409, or 503 when no
  coordinator is configured.
- A queued run fails when it leaves the queue. It stays in the queue while a worker that is too old seems to restart,
  for example for its upgrade.

**When the worker stops before it takes the run.** The run waits for `coordinator.worker_wait_timeout`, two minutes by
default. With the value `0`, it waits for 30 seconds. A worker that comes back under the same name in this time takes
the run. Otherwise the run fails with one of these errors:

```text
worker node "tokyo-gw" is offline and did not take the run within 2m0s
worker node "tokyo-gw" was removed before it took the run
```

## Runs on workers

A step with `nodes` and a bound run work on a worker as they do on the Dagu host.

**What the worker needs.** The worker needs no copy of the inventories, their secrets or the trusted host keys,
because it gets them from the coordinator. When it cannot reach the coordinator, the step or the run fails. It needs
two things of its own:

- a network connection to the SSH nodes, since [their child runs](#host-of-a-child-run) run on the worker of the
  parent run
- the key files that an inventory names by a path

**Child DAGs with a reference in the name.** On a worker, a `dag.run` step can start a DAG file whose name holds a
reference, such as `dag: deploy-${params.app}`. Such a child run has less access. It fails when it uses one of these:

- nodes, through a step with `nodes` or as a bound run
- a secret that Dagu stores: an entry of `secrets` with `ref`, or an SSH credential with `secret`
- a [connection](107-connections.md)

An entry of `secrets` with a `provider` other than `connection` still works.

These child runs do not have the limit:

- one whose full name is in the step
- one that goes to a worker as a run of its own, because its DAG has a `worker_selector` or because it is bound to a
  worker node
- one whose parent runs on the Dagu host

## Narrowing a run

A run can have a node list: the names of the only nodes on which it may work. Use it, for example, to try a change on
one server first:

```sh
dagu start --node web03 deploy
```

The list has two effects:

- In every step with `nodes`, a node runs only when the selector matches it and the list names it. The list never adds
  a node.
- A DAG with `node: required` takes exactly one node, and the run is [bound](#bound-runs) to it.

### Giving a node list

| Place | How |
| --- | --- |
| `dagu start`, `dagu enqueue` | `--node <name>`, once for each node |
| The API requests that start or enqueue a run | The field `targetNodes`, a list of names |
| The MCP tool `dagu_execute`, for `start` and `enqueue` | The parameter `targetNodes` ([Spec 036](036-mcp-execute-tool.md#starting-a-run)) |
| The run dialog of the web UI | The field Node for a DAG with `node: required`. For any other DAG that a list can narrow, the option "Limit this run to selected nodes", unless the namespace has no nodes |

Upper and lower case make no difference in the names. The list can name SSH nodes of the namespace and worker nodes.

### Preview before starting

Where the run dialog offers to limit a run, it also previews the nodes of each step. The API serves the preview as
`POST /dags/{fileName}/node-preview`, for the nodes of this server only.

The preview reads the nodes once and matches them as the run would, with the constants of the DAG and the parameters in
the dialog. It starts no run, runs no command, and connects to no host.

| Step | Preview |
| --- | --- |
| The step selects nodes | The nodes. Disabled nodes, offline workers, and the nodes that the list leaves out are marked |
| The step selects no node, names an unknown node, or its selector resolves to an invalid value | The error with which the run would fail the step |
| The selector refers to a value that only a run has, such as an environment variable or a parameter with `eval` | Deferred |
| The selector refers to a parameter, and the parameters in the dialog are incomplete or invalid | Deferred |
| The step starts a child DAG and has no `nodes` | Deferred |

The preview does not check preconditions. The run matches the nodes again when each step starts, so its nodes can differ.

### Wrong node lists

Dagu checks the list before it creates the run. The start fails in these cases:

- A name is not a node of the namespace. The error is `node "web1" is not a node of the namespace`.
- The DAG has `node: required`, and the list has more than one node.
- Any other DAG has nothing to narrow: no step, handler or step of a `foreach` body has `nodes` or starts a child DAG.
- The run is one of [selected steps](013-step-run.md#selected-step-runs).

A DAG with `node: required` needs a list. Without one, the API refuses the start. `dagu start` and `dagu enqueue`
create a run, which then fails before its first step.

### Steps without a listed node

A step is `skipped` when its selector matches nodes, but the list names none of them. The steps after it still run.

A run fails with the error `no listed node was selected` when the list left at least one step with no node, and no
step ran on a listed node. The run then counts as failed for its handlers too.

- Handlers, steps of `foreach` bodies and steps of `dag.run` child runs count.
- A step that never matched its selector does not count, such as one that a precondition skipped.
- In a retry, the steps of earlier attempts count.

The limit of 1,000 nodes for a step applies to the nodes that are left after the list.

### Child runs of a narrowed run

A child run keeps the list, also on a worker.

- A `dag.run` child run stays on the host of its parent. A child DAG that selects workers fails the step.
- A `dag.enqueue` child run is a run of its own. It can select workers, and it can fail with
  `no listed node was selected` by itself.

### Later runs

A queued run, a retry, an edit and retry, and `dagu restart` keep the list.

A new run that is made from an earlier one, with `dagu start --from-run-id` or a reschedule, also keeps the list. Dagu
checks it again, so the new run is refused when a node no longer exists. `--node` cannot be used together with
`--from-run-id`.

The run page shows the list, and the run details of the API have it in `targetNodes`. The audit log records it with
the start or the reschedule.

## Retrying a step with nodes

A retry runs a step with `nodes` again only on the nodes that did not succeed. This holds for a retry of the whole run
and for a retry that names the step, from `dagu retry`, the API or the web UI.

In the web UI, the button of such a step is **Retry failed nodes**, with the number of nodes that failed, were aborted
or did not start. The dialog for a retry of the whole run also gives this number.

### Which nodes run again

| Node | What the retry does |
| --- | --- |
| Its child run succeeded or partially succeeded. | It keeps the result and does not run, even when it is disabled or gone now. |
| Its child run ended in another way. | The child run is retried, as `dagu retry` retries a run. |
| It never started. | It starts. |
| It did not succeed and is disabled now. | It does not run. A later retry can still run it. |
| It did not succeed and no longer exists, for example because it was removed from its inventory. | It does not run and gets the status `removed`. It does not fail the step. |

A retry of an earlier step that runs the step again, such as one with `--downstream`, keeps no result: each node that
the step matched before runs with a new child run, unless it is disabled or gone now. This holds until the step has run
again, also after a retry that ends before the step starts.

The step fails when every node is disabled or removed and none has a result to keep.

For each node that runs, Dagu uses the settings and credentials that the inventory has now. So you can correct the
address of a host and then retry.

### Nodes added after the first attempt

The retry takes the nodes that the step matched before, and does not match the selector again. A node that was added
since then does not run. Start a new run to include it.

The step matches its selector again only in these cases:

- The earlier attempt recorded no nodes, for example because its selector failed.
- Dagu cannot read the record of the nodes. The log of the run then has a warning.
- The run took the result of the step from another run, for example with `--reuse-from` or an edit and retry.

Later retries then keep the nodes of this new match.

### After a crash

A retry works in the same way when the process of the run died during the step. A child run that was running then runs
its unfinished steps again.

For up to 30 seconds after a crash, a start, a retry or a change of a status can fail with
`failed to acquire lock for dag-run` or `failed to acquire lock for sub dag-run`. Try again after that time.

## Viewing node runs

Dagu records the result of each node for every step with `nodes`. The run page shows them on the tab Nodes, with one
row for each node. The step itself also lists its nodes, and shows a disabled or removed node as skipped.

The tab Log shows the output of a run by step, under Command output, next to the scheduler log. For a step with `nodes`,
it shows the output of each node that ran:

- It shows the last 20 lines of stdout and of stderr, and can open the full log. With `log_output: merged`, it shows
  the one log once.
- It lists the nodes, failed ones first, then running ones. They can be searched by name or narrowed to the failed ones.
- Next to the list, it shows the output of one node: the first of the list when the tab opens. While the run goes on and
  that output was not used, it moves on to a failed or running node once its node succeeded.
- A node picked, or an output scrolled or clicked, stays shown, also when its node leaves the list.
- Up to four nodes can be shown next to each other to compare them.
- When the child run of a node has several steps, a step can be chosen for that node.

The tab opens on Command output when the run has a step with `nodes`, and on the scheduler log otherwise. A step with
`nodes` opens on the output of its nodes, and its own log is under Step summary.

A node has one of these statuses:

- the status of its child run: `running`, `waiting`, `succeeded`, `partially_succeeded`, `failed`, `aborted` or
  `rejected`
- the reason why it does not run: `not_started`, `disabled` or `removed`

When the process of a run dies, its running nodes become `aborted` if the step was aborted, and `failed` otherwise.

### Node runs in the API

These requests list the nodes of a run and of a child run:

```text
GET /dag-runs/{name}/{dagRunId}/node-runs
GET /dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/node-runs
```

The response has these fields:

| Field | Meaning |
| --- | --- |
| `steps` | The steps with `nodes`, in the order in which they ran. Each has its `name` and `counts`, the number of nodes by status. |
| `items` | One row for each node: its name in `node`, and in `runs` its result for each step that matched it. |
| `pagination` | The page and the number of rows |

- In `counts`, a partially succeeded node counts as succeeded, and a rejected one as failed.
- An entry of `runs` has `step` and `status`. When the node has a child run, it also has the name and the ID of that
  run in `dagName` and `dagRunId`, and its times in `startedAt` and `finishedAt`.
- When the child run has ended, `steps` tells how many of its steps succeeded, and `failedStep` names the step that
  failed last.

Rows with a failed, aborted or rejected node come first, then rows with a running or waiting one, then the rest. Each
group is in the order of the names.

These parameters choose the rows. The counts in `steps` always cover all nodes of a step.

| Parameter | Meaning |
| --- | --- |
| `step` | Only the runs of the step with this name. `steps` then has only this step. |
| `node` | Only the node with this name |
| `q` | Only the nodes whose name contains this text, ignoring case |
| `failedOnly` | With `true`, only the rows with a failed, aborted or rejected node |
| `page`, `perPage` | The page and its size, counted after the other parameters apply |

The run details have the same counts in `nodeRuns` of each step, and the node of a bound run in `boundNode`.
