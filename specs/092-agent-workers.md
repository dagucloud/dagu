# Spec 092: Agent Runs on Workers

## Status

Partially implemented.

On main:

- A worker reports its sandbox mode, and the coordinator places a run that needs a sandbox, as the
  definition reads when the run is dispatched, only on a worker that reports `user`, by the rules
  of [Routing](#routing).
- Before it enrolls or polls, a worker with `sandbox.mode: user` runs the checks of the range of
  [Spec 103](103-agent-sandbox.md#checks-of-the-range): the kernel and privilege prerequisites of an
  isolated step, the lock directory, that it can use each ID of the range as a user ID and a group
  ID, and that a child process can switch to a free ID of the range. A failure stops the worker with
  exit code 1. While isolated steps of Dagu processes hold every ID, the switch is not tried: the
  start goes on and the worker enrolls. `dagu worker --check` runs the same check and reports such a
  check as incomplete, with exit code 1. An embedded worker checks when it starts.

- A worker runs an `agent.run` step under the contract of [`agent.run` on a
  worker](#agentrun-on-a-worker), with the match and the errors of that section. Admission can
  refuse the run before any step starts, and the sandbox setup of
  [Spec 103](103-agent-sandbox.md#status) can fail the step before executor setup.
- A worker runs isolated steps with the sandbox of its own configuration, the one it checked, also
  when it is embedded. With `sandbox.mode: user`, each isolated step takes a free restricted user of
  the range from the pool of [Spec 103](103-agent-sandbox.md#pool-of-restricted-users) and gives it
  back at its end. Its isolated steps run at the same time, each as its own user, except those that
  share the private folder of a run, which take turns
  ([Spec 103](103-agent-sandbox.md#which-steps-still-take-turns)). When it sets up an isolated
  step, it checks the kernel and privilege prerequisites, skips an ID that is a user account or
  group of the host or that it cannot switch to, and clears the processes of the user it takes, and
  a failure fails that step.
- When a task returns, the worker tries to remove the work directory and the staging directories
  that it made for the run. A removal can fail, and the worker then logs it. An abrupt end of the
  process leaves the files.
- When isolation is lost for a restricted user, the step fails, the run stops as Aborted, and that
  user stays out of use until the process exits. The worker keeps polling, and its later isolated steps run as its
  other users, as [When isolation is lost](#when-isolation-is-lost) states.
- On a worker, a `harness.run` attempt with a model connection sends its requests through the relay
  to the gateway in the coordinator, within the limits of [Spec 094](094-ai-gateway.md#status).
- A worker reports the status of each step, with its child runs, to the coordinator. In a task, the
  DAG names each skill by its name, its description and its hash, and holds no file of a skill.
- A coordinator sends an attempt on a worker the files of a skill, from the skills directory of the
  run's project, as [The contract](#the-contract) states, also to a step of a child DAG of the same
  file that runs in the process of the worker.

Not implemented yet: the [clean state between runs](#clean-state-between-runs).

## Scope

This spec defines:

- how a run that has a sandboxed agent step reaches a worker with a sandbox
- what a worker with a sandbox does at start, between runs, and when isolation is lost
- what `agent.run` needs on a worker
- the requirements on a deployment of workers that run agent steps, and its threat model

This spec does not define:

- the action `agent.run`. See [Spec 091](091-agent-node.md).
- the step key `secrets`, the key `with.sandbox` of `agent.run`, the block `sandbox` and the
  isolation of a sandboxed agent step. See [Spec 103](103-agent-sandbox.md).
- the references that a step may make to agent output. See [Spec 104](104-agent-output.md).
- the egress proxy. See [Spec 105](105-egress-proxy.md).
- the route of an MCP server of `mcp_servers`. See [Spec 095](095-mcp-servers.md).
- the credentials of a worker. See [Spec 108](108-peer-transport.md).

## Goal

A workflow author puts a CLI agent and the steps that check its work in one DAG. The run goes to an
ordinary worker. In the `user` deployment, Dagu withholds step-scoped secrets from the agent and
keeps connection keys at the coordinator. A CLI without an adapter uses the proxy route of
[Spec 105](105-egress-proxy.md#key-injection) with a placeholder, subject to that spec's limits. The
deployment, not the DAG, fixes the image, the network and the credentials.

## Workers with and without a sandbox

A worker has a sandbox when its configuration has the block `sandbox` ([Spec
103](103-agent-sandbox.md#host-configuration)). The isolation guarantees and the container
requirements of this spec apply to a worker with a sandbox. A worker without one, such as on macOS
or Windows, runs every step as the worker user, an agent step without `sandbox: true` included.

Ordinary worker limits, such as `worker.max_active_runs`, apply to every worker.

## Architecture

```text
                             coordinator                              outside
 server, scheduler,    +-----------------------+   HTTPS, key   +-----------------+
 CLI  --- dispatch --->| match: sandbox        |--------------->| model provider  |
                       | registry secrets      |                +-----------------+
                       | model gateway (094)   |
                       +-----------------------+
                                  ^
                                  | TLS: polls with its sandbox, status, logs,
                                  | the secrets of one step, model requests
 +--------------------------------+-----------------------------------+
 | worker container with a sandbox                                    |
 |                                                                    |
 |  worker process: user 0 with the capabilities of the switch        |
 |  holds the worker credential, the configuration, the step secrets  |
 |  serves the relay and the tool bridge                              |
 |        ^ 127.0.0.1 only                                            |
 |  +-----+--------------------------------------------------------+  |
 |  | a restricted user for each sandboxed agent step (Spec 103):  |  |
 |  | the CLI agent and every process it starts                    |  |
 |  +--------------------------------------------------------------+  |
 +--------------------------------+-----------------------------------+
                                  | HTTP_PROXY, HTTPS_PROXY
                                  v
                        +--------------------+   allowed      +-------------+
                        | egress proxy       |--------------->| other hosts |
                        | (Spec 105)         |  destinations  +-------------+
                        +--------------------+
```

The worker is a normal, long-lived `dagu worker`. The model requests of a step with a model
connection go through the relay and the coordinator, not through the proxy.

## Terms

**Needs a sandbox.** A DAG needs a sandbox when an `agent.run` step sets `with.sandbox: true`.
Dagu counts the steps and the handler steps of the DAG and of each local DAG of its file. An agent
step without the key needs none.

**Sandboxed agent step, restricted user, work directory.** Defined in
[Spec 103](103-agent-sandbox.md#overview). **Agent data.** Defined in
[Spec 104](104-agent-output.md#agent-data).

## Threat model

This section applies to a sandboxed agent step on a worker with a sandbox. Each control is marked: **main** (on main),
**planned** (in this spec, not built), or **deployment** (a requirement that Dagu does not check).
The rows assume the default of [Open items](#open-items).

### Assets

- the secrets of the DAG, such as a git token
- the model API key
- the credential and the configuration of the worker
- the data of the other runs on the same worker, and of the later runs

### Trust

| Party | Trust |
| --- | --- |
| The DAG author and the code of the other steps | Trusted. |
| The Dagu worker process, the coordinator, the server, the scheduler and the proxy | Trusted. |
| The deployment: the image, the network, the volumes, the credentials | Trusted. |
| The CLI agent and every process it starts | Not trusted. A prompt, a repository file or a tool result can control it. |
| A process that holds the peer token or a worker certificate | Trusted as a worker ([Spec 108](108-peer-transport.md)). |

### Threats and controls

| Threat | Control | What remains |
| --- | --- | --- |
| The agent reads a DAG secret. | Main: an agent step receives no DAG secret, and the coordinator checks the step's list for a per-step registry request. A registry secret that a DAG field read only by Dagu refers to can resolve at run start ([103](103-agent-sandbox.md#step-scope)). | A secret that another step writes to a file that the restricted user can read, or passes in a process argument. |
| The agent reads or misuses the model API key. | Main: a step names a model connection, the key stays in the gateway, and the agent holds only the relay secret ([094](094-ai-gateway.md)). | The agent can send model requests billed to the key owner. |
| The agent reads the credential of an MCP server. | Planned: the coordinator holds the credential and calls the server, no gateway request gives the worker the credential, and the agent holds only the gateway secret of its attempt ([095](095-mcp-servers.md#on-a-worker)). A connection that another consumer of the DAG names keeps that consumer's token answers ([107](107-connections.md#workers)). | The agent can call the tools that its step allows. |
| The agent sends data out. | Deployment: the worker reaches only the coordinator and the proxy, and no DNS query of the worker leaves the deployment ([Network](#network)). Main: the proxy allows a list of destinations ([105](105-egress-proxy.md)). | Data can go to an allowed destination, such as the model API. |
| The agent changes `.git` so that a later step runs its code. | Main: the restricted user cannot write, rename or replace `.git` ([103](103-agent-sandbox.md#isolation)). | A later step that runs a file of the work directory runs agent code, with the rights of the worker user ([103](103-agent-sandbox.md#the-authors-responsibility)). |
| Agent output becomes code that Dagu or a later step runs. | Main: the reference check of [104](104-agent-output.md), as far as its Status states. | A program that runs a value. Agent data that reaches a step without a reference, such as a file. |
| The agent leaves a process to watch a later step. | Main: at the end of each sandboxed agent step, Dagu attempts to kill every process of its restricted user ([103](103-agent-sandbox.md#isolation)). A failed kill takes only that restricted user out of use, until the process exits [when isolation is lost](#when-isolation-is-lost). | A worker whose every restricted user is out of use fails its sandboxed agent steps until it restarts. |
| The agent leaves a file for a later run. | Main: Dagu attempts to remove the private `HOME` and `TMPDIR` of a sandboxed agent step at its end ([103](103-agent-sandbox.md#isolation)), and the worker attempts to remove the work directory. Each sandboxed agent step takes a restricted user from a pool and gives it back at its end ([103](103-agent-sandbox.md#pool-of-restricted-users)). | Outside the cleanup of a step and of a task, a file that a restricted user left, such as one in a shared temporary folder, can stay for a later step of any run that runs as the same user ([103](103-agent-sandbox.md#limits)). Another step can read a file that a restricted user left readable. |
| The agent reads a file of the worker or of another run. | Main, on Linux: during a sandboxed agent step, only the worker user and the restricted user of the step can pass the private folder of the run, which holds its work directory, and the folder of the step, which holds the private step files; between steps, only the worker user can pass the private folder of a worker run ([103](103-agent-sandbox.md#isolation)). Sandboxed agent steps that run at the same time run as distinct restricted users, and those that share a private folder run one at a time ([103](103-agent-sandbox.md#which-steps-still-take-turns)). Deployment: the worker files are not readable by a restricted user. | A file outside those private paths follows its Unix permissions: one that every user may read stays readable. A restricted user can read the arguments of other processes, those of other runs included, when `/proc` lets it see them ([103](103-agent-sandbox.md#limits)). After a stop of the process during a step, the private folder of that run keeps the group of its restricted user ([103](103-agent-sandbox.md#limits)). |
| A run whose agent step sets `sandbox: true` goes to a worker without a sandbox. | Main: such a run goes only to a worker with a sandbox ([Routing](#routing)), and a worker without one fails the step before its CLI starts ([103](103-agent-sandbox.md#default-and-errors)). | The coordinator trusts what a worker reports. An agent step without `sandbox: true` runs with the access of the worker user. |
| The agent calls the coordinator. | Deployment: TLS and `coordinator.require_token: true`, and the restricted user cannot read the token or the worker key ([Security settings](#security-settings)). | Health calls, and enrollment with an invite, follow their own rules ([108](108-peer-transport.md)). |
| A worker credential is stolen, or a worker is compromised. | Main: a built-in worker certificate acts for a run only when it accepted the run, and can be revoked ([108](108-peer-transport.md)). Deployment: only user 0 can read the credential. | A compromised worker exposes its current and later runs, its readable volumes, its credentials and its network paths. A stolen certificate can act as that worker, including claiming work, until it expires or is revoked. A stolen peer token has broader scope, subject to the attempt checks. |
| The agent calls a tool of the tool bridge. | Main: a tool of the bridge takes no input that the agent sets ([091](091-agent-node.md#status)). An input that the agent sets later is agent data under 104. | The agent can call any tool in its allowed catalog. A tool that trusts its arguments. |
| The agent returns a false result. | Main: an `agent.run` step checks the shape of the result when the step sets `output_schema`, and a workflow can add a gate. | The content of a result can be false. |
| The agent escapes the restricted user through a kernel flaw. | Out of scope. A user namespace or a runtime such as gVisor reduces the risk. | The flaw. The agent then holds the worker process and the runs that it takes until it is replaced. |

## Routing

### Match

A worker reports whether it has a sandbox with its polls and heartbeats. The match of a run and a
worker keeps its rules, such as `worker_selector` and the connection consumers of
[Spec 094](094-ai-gateway.md#version-check), and adds one: a run of a DAG that needs a sandbox
goes only to a worker with a sandbox. The coordinator reads the need from the definition when it
dispatches the run. A run that reaches a worker without a sandbox all the same, as from an older
coordinator or with a definition that differs on the worker, fails its sandboxed agent step before
the CLI starts.

| Worker | A DAG that needs a sandbox | A DAG that needs none |
| --- | --- | --- |
| With a sandbox | Matches. | Matches. |
| Without a sandbox | Does not match. | Matches. |

The coordinator, the scheduler and the check of available workers use the same rule. The rule moves
no run to a worker: a run goes to a worker only by the rules that send it there today.

A child run that the coordinator dispatches matches by its own DAG. A child run that a worker runs
in its own process uses the sandbox of that worker, and fails its sandboxed agent step before the
CLI starts when the worker has none. Such a child run cannot use the MCP gateway: its
step with `mcp_servers` fails when it starts, and the child DAG needs a dispatch of its own, such as
with `worker_selector` ([Spec 095](095-mcp-servers.md#on-a-worker)).

### No worker with a sandbox

A run bound to a worker node keeps its admission rules ([Spec 089](089-node-targeting.md)). Other
runs follow the rules for a run with no matching worker: the coordinator holds a direct dispatch for
`coordinator.worker_wait_timeout`, or refuses it at once when the timeout is 0, and a run of the
scheduler's queue stays queued. A run that waits only for a sandbox has `Runnable` and
`WorkerReady` false, with the reason `NoMatchingWorker` and a message that names the missing
sandbox.
A dispatch that fails has the error:

```text
no worker has a sandbox: set the block sandbox in the configuration of a worker that runs in a container
```

### Versions

- A worker of an older release reports no sandbox, so it gets no run that needs one. Upgrade
  workers before their coordinator.
- A coordinator of an older release ignores the sandbox. A worker without one then fails each
  sandboxed agent step before the CLI starts.

## The worker

This section is planned, except where it says main.

### Start

Before it enrolls or polls, a worker with a sandbox verifies the prerequisites of
isolation ([Spec 103](103-agent-sandbox.md#prerequisites), [Security settings](#security-settings))
and the range of restricted users of [Spec 103](103-agent-sandbox.md#the-restricted-user). A
failure names the failed check and stops the worker with exit code 1. The checks of a user before a
step uses it happen when the step starts, as Spec 103 states.

With a sandbox, `dagu worker --check` runs this check too, beside its check of the link
to the coordinator ([Spec 108](108-peer-transport.md)). On main, the check at start and `dagu
worker --check` verify the kernel and privilege prerequisites, that the process can use each ID of
the range, and the switch to a free ID of the range, and Dagu checks the prerequisites again when
it sets up each sandboxed agent step. The switch is tried only while some ID is free. Otherwise the
check is incomplete: the start goes on and the worker enrolls, while `dagu worker --check` reports
it as incomplete and exits with code 1. Each step takes a free ID of the pool that the process can
switch to ([Spec 103](103-agent-sandbox.md#pool-of-restricted-users)).
A process that is
not a worker checks its own range at the entry of a command that can run steps, as [Spec
103](103-agent-sandbox.md#checks-of-the-range) states.

### Clean state between runs

At the end of each run on a worker, Dagu removes the local work directory of that run. A run holds
no restricted user between its sandboxed agent steps
([Spec 103](103-agent-sandbox.md#pool-of-restricted-users)), so the end of a run has no
restricted user to clean.

A waiting checkpoint of [Spec 031](031-human-task.md) ends the attempt. The worker keeps the state
that the resume needs. Before it releases its capacity and the checkpoint becomes actionable, it
removes the work directory of the attempt or keeps later attempts from using it.

A step failure that meets the conditions of [When isolation is lost](#when-isolation-is-lost)
triggers that policy; another step failure does not. Dagu attempts its existing cleanup of a step
and of a task. What a restricted user leaves in a shared temporary folder stays
([Spec 103](103-agent-sandbox.md#limits)).

Before a replacement worker takes work on storage that an earlier worker used, Dagu or the
deployment removes what the earlier worker left there. The data directory of the worker, which
keeps its credential, has its own lifecycle ([Spec 108](108-peer-transport.md)).

### When isolation is lost

Isolation is lost for a restricted user when, during a sandboxed agent step or at its end, Dagu cannot
clear the processes of that user, a protected `.git` entry or git folder entry changed or is
missing, or Dagu cannot take back the access of that user to the private folder of the run
([Spec 103](103-agent-sandbox.md#the-check-at-the-end)), also before the step or in the undo of a step that
failed to start. The step fails and the run stops as Aborted. That user stays out of use in the worker until the
process exits, and the worker keeps polling and claiming runs, which run their sandboxed agent steps
as its other users. When no user of its range is free, its sandboxed agent steps wait or fail as
[Spec 103](103-agent-sandbox.md#pool-of-restricted-users) states. A restart of the worker, which
frees the users it keeps out of use, is an action of the operator.

A failure that Spec 103 limits to one work directory does not stop the worker.

## `agent.run` on a worker

A worker reports whether it supports the contract of this section. The coordinator sends a run of a
DAG with an `agent.run` step, with or without a model connection, counting the steps and the handler
steps of the DAG and of each local DAG of its file, only to a worker that reports this support, and
only when the coordinator supports it too. This holds for a queued run, a run bound to a worker
node and a retry. A sandbox alone does not show this support: a run that also needs a sandbox goes
only to a worker that reports both. A worker runs an `agent.run` step only when it supports the
contract and the coordinator that sent the run also states that it supports it. Otherwise the worker
fails a run whose DAG or a local DAG of it has an `agent.run` step before any step runs, with the
error:

```text
the coordinator that sent this run does not run agent.run on a worker; upgrade the coordinator
```

A step that reaches its executor without that statement, as in a child run that the worker runs in
its own process, fails before the CLI starts with `step "<name>": ` and the same error.

How each side states its support is left to the implementation. A worker or a coordinator of an
older release states none: a coordinator that supports the contract never sends a run with an
`agent.run` step to an older worker, and under an older coordinator such a step fails on every
worker.

### No worker that runs `agent.run`

A run whose matching workers run every other consumer of its connections
([Spec 094](094-ai-gateway.md#version-check)) but not `agent.run` follows the rules of [No worker
with a sandbox](#no-worker-with-a-sandbox), with its own message: `Runnable` and `WorkerReady` are
false with the reason `NoMatchingWorker` and a message that names `agent.run` and tells to upgrade
the matching workers, and a dispatch that fails has the error:

```text
no worker runs agent.run: upgrade the matching workers
```

A held run whose wait passes while its matching workers still lack only `agent.run` fails with the
same error. When no matching worker runs `agent.run` or has a sandbox, this error comes before the
one of a missing sandbox. A run bound to a worker node that does not run `agent.run` fails at once,
as with a missing sandbox.

### The contract

The contract adds to what main has, the status of each step and the names of the skills:

- The coordinator keeps the stream file of each execution of the step, masked, as a local run keeps
  it, also for a failed execution: one file for the step, with the name that a local run gives it,
  next to the stdout log of the step that the coordinator keeps, and a record for each execution in
  the order of the executions. Dagu removes the file with the logs of the run. When the stream
  cannot be saved whole, as when the coordinator keeps no logs, an otherwise successful attempt
  fails with the reason `stdout`, as in a local run ([Spec 091](091-agent-node.md#failure-kinds)).
  The file reaches the coordinator and ends as the log streams of the step do, so an error that
  comes after the data reached the coordinator can leave the record in the file while the attempt
  fails with the reason `stdout`.
- The child runs of the tool bridge report to the coordinator as the child runs of a local run do.
  The references to them travel in the step status, so they follow the rules of step status.
- The worker gets every file of each skill that a step reads, for every provider, as the
  coordinator reads it from the skills directory of the run's project when the step starts
  ([Spec 090](090-agent-tools.md#skill-list)). A `claude` step mounts them under the access rules of
  [Spec 091](091-agent-node.md#skills-of-claude), with or without the sandbox. The coordinator sends
  an attempt only a skill that a step of its DAG, or of a DAG of the same file, names, and only while
  the attempt runs. It reads only inside the skills directory of the run's project and follows no
  link: a skills directory that is a link gives no skill. A skill that the worker cannot get whole fails the step, and an `agent.run`
  step with `skills_mount`. The worker keeps the files of each version of a skill for the attempt in a
  folder that only the worker user can write. When the skill still has a version that the worker
  keeps, the coordinator sends no file, and the step reads that folder after it checks the version
  again. The coordinator sends each version of a skill to an attempt at most three times: once, and
  again after a transfer that failed. The limits apply per coordinator process; a restart or
  another replica starts a fresh count.
- A DAG of `dags` that the worker gets by name from the coordinator comes as its text alone,
  without the base config and the file that a local run gives it. The step fails when it starts,
  before its CLI starts and before the other checks of a tool DAG, with an error that names the DAG
  and says to put it in the file of the step. A local DAG of the file of the step, also of a child
  DAG that the worker got as text, or a DAG of a DAG folder of the worker, keeps the rules of a local
  run ([Spec 091](091-agent-node.md#tool-bridge)).

A step with a model connection sends its model requests through the relay to the gateway in the
coordinator ([Spec 094](094-ai-gateway.md#where-the-gateway-runs)), not through the proxy. The
worker never holds the key. Every agent provider has an adapter, so an `agent.run` step always uses
a model connection ([Spec 091](091-agent-node.md#model)).

## Deployment requirements

This section applies to a worker with a sandbox. Dagu does not check it, except the
prerequisites that the worker checks at [Start](#start).

### Security settings

The worker runs in a container or a pod.

| Property | Docker Compose | Kubernetes |
| --- | --- | --- |
| User | `user: "0:0"` | `runAsUser: 0`, and `hostUsers: false` when the cluster supports user namespaces |
| Capabilities | `cap_drop: [ALL]`, `cap_add` of `CAP_SETUID`, `CAP_SETGID`, `CAP_CHOWN`, `CAP_FOWNER`, `CAP_DAC_OVERRIDE` and `CAP_KILL` | `drop: [ALL]`, `add` of the same six |
| No new privileges | `security_opt: [no-new-privileges:true]` | `allowPrivilegeEscalation: false` |
| Kernel | `fs.protected_hardlinks` is 1, `kernel.yama.ptrace_scope` is 1 or more, and `/proc` hides no process from the worker | The same, on the node |
| Root file system | `read_only: true`, with `tmpfs` volumes for the folders that the worker writes | `readOnlyRootFilesystem: true`, with `emptyDir` volumes |
| Seccomp | The default profile | `seccompProfile: RuntimeDefault` |
| Account token | None | `automountServiceAccountToken: false` |
| Worker credential | Readable only by user 0 | The same |
| Coordinator | TLS that the worker verifies, `coordinator.require_tls: true` on a coordinator with the built-in CA, and `coordinator.require_token: true` | The same |

The Pod Security Standard `restricted` forbids user 0 and the capabilities, so a namespace of such
workers uses the level `baseline`. A long-lived worker fits a `Deployment`.

`coordinator.require_token: true` refuses a worker call that carries neither the peer token nor a
valid built-in worker certificate. A worker with custom TLS files still needs the peer token. Health
calls and enrollment with an invite follow their own rules ([Spec 108](108-peer-transport.md)).

### Network

The worker reaches only the coordinator and the proxy, and no DNS query of the worker leaves the
deployment. The proxy runs outside the network namespace of the worker: a separate container on
Docker, a separate pod on Kubernetes. Dagu does not check the routes of the worker and does not stop
a DNS query.

### Environment of the worker

The deployment sets the proxy variables that the clients of its steps honour, and passes them to
the steps with `env_passthrough`. Its proxy exclusions name the coordinator, `127.0.0.1` and
`localhost`, so that loopback traffic to the relay, the tool bridge and the MCP gateway of a step
never goes to the proxy. On main, Dagu adds `127.0.0.1` and `localhost` to `NO_PROXY` and
`no_proxy` of a step that uses the relay.

## Errors

| Case | Result |
| --- | --- |
| A run that needs a sandbox, when workers match the other rules and none has a sandbox | The rules of [No worker with a sandbox](#no-worker-with-a-sandbox). |
| A run with an `agent.run` step, when workers match the other rules and none runs `agent.run` | The rules of [No worker that runs `agent.run`](#no-worker-that-runs-agentrun). |
| A failed check of [Start](#start) | The worker exits with code 1. |
| An agent step with `sandbox: true` on a worker without a sandbox | The step fails before its CLI starts ([Spec 103](103-agent-sandbox.md#default-and-errors)). |
| Isolation lost for a restricted user | The step fails and the run stops as Aborted (Spec 103). That user is out of use in the worker until the process exits, and the worker keeps polling. |
| A run with an `agent.run` step on a worker whose coordinator does not state that it runs [its contract](#agentrun-on-a-worker) | The run fails before any step runs. |
| A DAG of `dags` that a worker gets by name from the coordinator | The step fails before its CLI starts. |

## Examples

### DAG

The DAG shows a sandboxed agent step and a step that checks its work on a worker. The agent writes
a file, and the step `verify` reads it as data. A step that ran a file that the agent wrote would
run agent code as the worker user ([Spec 103](103-agent-sandbox.md#the-authors-responsibility)).

```yaml
steps:
  - id: code
    action: agent.run
    with:
      provider: claude
      connection: cle1
      model: sonnet
      prompt: Write the file hello.txt, which holds the word hello.
      sandbox: true
      tools:
        builtin: { read: true, write: true }

  - id: verify
    depends: [code]
    run: '[ "$(cat hello.txt)" = hello ]'
```

The example assumes:

- The dispatching process uses distributed execution, such as with `default_execution_mode:
  distributed`.
- Connections are on, as they are by default (`experimental_connections` of [Spec 107](107-connections.md)).
- The worker is the `user` worker shown below, with `claude` on its `PATH`, and `cle1` is a model
  connection for `claude` in the default project.
- The default of [Open items](#open-items).

### Worker configuration

A worker on built-in TLS, which enrolls with an invite of Spec 108. The deployment gives the invite
in `DAGU_WORKER_INVITE`, and mounts `paths.data_dir` as a writable volume that only user 0 can read,
so the worker keeps its certificate there.

```yaml
worker:
  coordinators: [dagu-coordinator:50055]
paths:
  data_dir: /var/lib/dagu
sandbox:
  mode: user
env_passthrough: [HTTP_PROXY, HTTPS_PROXY, NO_PROXY, http_proxy, https_proxy, no_proxy]
```

## Open items

Each item has a default. The default applies until the owner decides.

| Item | Default |
| --- | --- |
| Root for the other steps. May the steps other than a sandboxed agent step run as UID 0 on a worker with a sandbox? The alternative is a worker that also drops its privileges for them. | They run as the worker user, user 0 in the container. Which DAGs such a worker serves is deployment policy. |

## Conformance

`conformance/spec092_agent_workers` runs `agent.run` on a worker with a fake `claude`: the
provider gets the key from the coordinator, the step gets the masked result, and the coordinator
keeps the stream file. Its other tests cover the match by sandbox and its conditions, the
dispatch error, the check at start and `dagu worker --check`, a failed cleanup of the work
directory, the placement on a worker with a sandbox, two runs with sandboxed agent steps at once on
one worker as two restricted users, and a run that is active when isolation is lost. A test that
switches to the restricted user needs Linux, user ID 0 and the no-new-privileges flag, like the
tests of [Spec 103](103-agent-sandbox.md#conformance), and skips on other hosts.
