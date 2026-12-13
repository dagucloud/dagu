# Spec 092: Agent Runs on Workers

## Status

Partially implemented. Worker support for `agent.run` is planned.

On main:

- A worker reports its sandbox mode, and the coordinator places a run that needs a sandbox, as the
  definition reads when the run is dispatched, only on a worker that reports `user` or `off`, by
  the rules of [Routing](#routing). A run that reaches a worker without a mode all the same fails
  its untrusted step with `sandbox_required`.
- Before it enrolls or polls, a worker with `sandbox.mode: user` checks the kernel and privilege
  prerequisites of an isolated step, that it can use each ID of its range of restricted users
  ([Spec 103](103-untrusted-steps.md#the-restricted-user)) as a user ID and a group ID, and that a
  child process can switch to the first ID of the range. A failure stops the worker with exit code
  1. While an isolated step of another Dagu process holds the first ID, the switch is not tried:
  the start goes on and the worker enrolls. `dagu worker --check` runs the same check and reports
  such a check as incomplete, with exit code 1. An embedded worker checks when it starts.

- On a worker, an `agent.run` step fails when Dagu sets up its executor, before its CLI starts:
  `step "<name>": agent.run is not supported on a worker by this version of Dagu yet; run the DAG
  without a worker`. Admission can refuse the run before any step starts, and the sandbox setup of
  [Spec 103](103-untrusted-steps.md) can fail the step before executor setup, such as with
  `sandbox_required` when the worker sets no `sandbox.mode`.
- A worker runs the other untrusted steps of Spec 103 with the sandbox of its own configuration,
  the one it checked, also when it is embedded.
  With `sandbox.mode: user`, the process uses the first ID of its range as its one restricted user
  for its isolated steps and runs them one at a time, and a run with no untrusted step runs as the
  worker user. When it sets up an isolated step, it checks the kernel and privilege prerequisites,
  checks that the ID of its restricted user is no user account or group of the host, and clears
  the processes of that user, and a failure fails that step.
- When a task returns, the worker tries to remove the work directory and the staging directories
  that it made for the run. A removal can fail, and the worker then logs it. An abrupt end of the
  process leaves the files.
- After Spec 103 stops the isolation of the process, the worker keeps polling, and later execution
  that the isolation check of Spec 103 covers fails in that process. A run with no untrusted step
  still runs.
- On a worker, a `harness.run` attempt with a model connection sends its requests through the relay
  to the gateway in the coordinator, within the limits of [Spec 094](094-ai-gateway.md#status).
- A worker reports the status of each step, with its child runs, to the coordinator. A task carries
  a snapshot of each skill of its DAG.
- A coordinator sends an attempt on a worker the files of a skill as the contract of
  [`agent.run` on a worker](#agentrun-on-a-worker) states. No step uses them while an `agent.run`
  step on a worker is refused. Only a step of the DAG of the dispatched attempt gets them: a step of
  a child DAG that runs in the process of the worker fails its mount with `skills_mount`.

Not implemented yet: the pool of restricted users, one for each isolated step
([Spec 103](103-untrusted-steps.md#pool-of-restricted-users-planned)), the checks of a user before a step gets
it, the [clean state between runs](#clean-state-between-runs), the handling of one user [when isolation is
lost](#when-isolation-is-lost), and [`agent.run` on a worker](#agentrun-on-a-worker).

## Scope

This spec defines:

- how a run that has an untrusted step reaches a worker with a sandbox
- what a worker with a sandbox does at start, between runs, and when isolation is lost
- what `agent.run` needs on a worker
- the requirements on a deployment of workers that run agent steps, and its threat model

This spec does not define:

- the action `agent.run`. See [Spec 091](091-agent-node.md).
- the step keys `secrets` and `untrusted`, the block `sandbox` and the isolation of an untrusted
  step. See Spec 103.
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

## Sandbox modes

A worker reports the mode of its block `sandbox`: `user`, `off`, or no mode. The isolation
guarantees and the container requirements of this spec apply to `sandbox.mode: user`. A worker with
`sandbox.mode: off` is eligible for the same runs, and runs their untrusted steps with the access of
the worker user, as [Spec 103](103-untrusted-steps.md#without-isolation) states. An operator selects
`off` where `user` is not available, such as on a bare Linux host, on macOS and on Windows.

Ordinary worker limits, such as `worker.max_active_runs`, apply to every mode.

## Architecture

```text
                             coordinator                              outside
 server, scheduler,    +-----------------------+   HTTPS, key   +-----------------+
 CLI  --- dispatch --->| match: sandbox mode   |--------------->| model provider  |
                       | registry secrets      |                +-----------------+
                       | model gateway (094)   |
                       +-----------------------+
                                  ^
                                  | TLS: polls with the sandbox mode, status, logs,
                                  | the secrets of one step, model requests
 +--------------------------------+-----------------------------------+
 | worker container, sandbox.mode: user                               |
 |                                                                    |
 |  worker process: user 0 with the capabilities of the switch        |
 |  holds the worker credential, the configuration, the step secrets  |
 |  serves the relay and the tool bridge                              |
 |        ^ 127.0.0.1 only                                            |
 |  +-----+--------------------------------------------------------+  |
 |  | a restricted user for each isolated step (Spec 103): the CLI |  |
 |  | agent, every process it starts, untrusted steps              |  |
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

**Sandbox mode of a worker.** The value of `sandbox.mode` in its configuration: `user`, `off`, or
no mode ([Spec 103](103-untrusted-steps.md#the-restricted-user)).

**Needs a sandbox.** A DAG needs a sandbox when it has an untrusted step, by the key `untrusted` or
by its [default](103-untrusted-steps.md#default-of-the-key). Dagu counts the steps, the handler
steps and the steps in the body of each `foreach` step, of the DAG and of each local DAG of its
file. A DAG with an `agent.run` step always needs a sandbox.

**Untrusted step, trusted step, restricted user, work directory.** Defined in
[Spec 103](103-untrusted-steps.md#terms). **Agent data.** Defined in
[Spec 104](104-agent-output.md#terms).

## Threat model

This section applies to `sandbox.mode: user`. Each control is marked: **main** (on main),
**planned** (in this spec, not built), or **deployment** (a requirement that Dagu does not check).
The rows assume the default of [Open items](#open-items). Worker `agent.run` support is planned:
on main, `agent.run` runs only in a local run.

### Assets

- the secrets of the DAG, such as a git token
- the model API key
- the credential and the configuration of the worker
- the data of the other runs on the same worker, and of the later runs

### Trust

| Party | Trust |
| --- | --- |
| The DAG author and the code of a trusted step | Trusted. |
| The Dagu worker process, the coordinator, the server, the scheduler and the proxy | Trusted. |
| The deployment: the image, the network, the volumes, the credentials | Trusted. |
| The CLI agent, every process it starts, and every untrusted step | Not trusted. A prompt, a repository file or a tool result can control it. |
| A process that holds the peer token or a worker certificate | Trusted as a worker ([Spec 108](108-peer-transport.md)). |

### Threats and controls

| Threat | Control | What remains |
| --- | --- | --- |
| The agent reads a DAG secret. | Main: untrusted steps receive no DAG secret, and the coordinator checks the step's list for a per-step registry request. A registry secret that a DAG field read only by Dagu refers to can resolve at run start ([103](103-untrusted-steps.md#step-scope)). | A secret that a trusted step writes to a file that the restricted user can read, or passes in a process argument. |
| The agent reads or misuses the model API key. | Main: a step names a model connection, the key stays in the gateway, and the agent holds only the relay secret ([094](094-ai-gateway.md)). | The agent can send model requests billed to the key owner. |
| The agent reads the credential of an MCP server. | Planned: the coordinator holds the credential and calls the server, no gateway request gives the worker the credential, and the agent holds only the gateway secret of its attempt ([095](095-mcp-servers.md#on-a-worker)). A connection that another consumer of the DAG names keeps that consumer's token answers ([107](107-connections.md#workers)). | The agent can call the tools that its step allows. |
| The agent sends data out. | Deployment: the worker reaches only the coordinator and the proxy, and no DNS query of the worker leaves the deployment ([Network](#network)). Main: the proxy allows a list of destinations ([105](105-egress-proxy.md)). | Data can go to an allowed destination, such as the model API. |
| The agent changes `.git` so that a later trusted step runs its code. | Main: the restricted user cannot write, rename or replace `.git` ([103](103-untrusted-steps.md#isolation)). | A trusted step that runs a file of the work directory runs agent code, with the rights of the worker user. |
| Agent output becomes code that Dagu or a trusted step runs. | Main: the reference check of [104](104-agent-output.md), as far as its Status states. | A program that runs a value. Agent data that reaches a step without a reference, such as a file. |
| The agent leaves a process to watch a later step. | Main: at the end of each untrusted step, Dagu attempts to kill every process of its restricted user ([103](103-untrusted-steps.md#isolation)). A failed kill loses isolation. Planned: only that restricted user stops, until the process exits [when isolation is lost](#when-isolation-is-lost). | On main, a worker that lost isolation keeps polling and runs trusted-only runs. |
| The agent leaves a file for a later run. | Main: Dagu attempts to remove the private `HOME` and `TMPDIR` of an untrusted step at its end ([103](103-untrusted-steps.md#isolation)), and the worker attempts to remove the work directory. Planned: each isolated step takes a restricted user from a pool and gives it back at its end ([103](103-untrusted-steps.md#pool-of-restricted-users-planned)). | Outside the cleanup of a step and of a task, a file that a restricted user left, such as one in a shared temporary folder, can stay for a later step of any run that runs as the same user ([103](103-untrusted-steps.md#limits)). A trusted step can read a file that a restricted user left readable. |
| The agent reads a file of the worker or of another run. | Main, with `sandbox.mode: user` on Linux: during an untrusted step, only the worker user and the restricted user of the step can pass the private folder of the run, which holds its work directory, and the folder of the step, which holds the private step files; between steps, only the worker user can pass the private folder of a worker run ([103](103-untrusted-steps.md#isolation)). Planned: isolated steps that run at the same time run as distinct restricted users, and those that share a private folder run one at a time ([103](103-untrusted-steps.md#isolation)). Deployment: the worker files are not readable by a restricted user. | A file outside those private paths follows its Unix permissions: one that every user may read stays readable. A restricted user can read the arguments of other processes, those of other runs included, when `/proc` lets it see them ([103](103-untrusted-steps.md#limits)). After a stop of the process during a step, the private folder of that run keeps the group of its restricted user ([103](103-untrusted-steps.md#limits)). |
| A run with an untrusted step goes to a worker without a sandbox. | Main: a run that needs a sandbox goes only to a worker that reports a mode ([Routing](#routing)), and a worker with no mode fails each untrusted step with `sandbox_required`. | A worker with `off` runs it with the access of the worker user. The coordinator trusts the mode that a worker reports. |
| The agent calls the coordinator. | Deployment: TLS and `coordinator.require_token: true`, and the restricted user cannot read the token or the worker key ([Security settings](#security-settings)). | Health calls, and enrollment with an invite, follow their own rules ([108](108-peer-transport.md)). |
| A worker credential is stolen, or a worker is compromised. | Main: a built-in worker certificate acts for a run only when it accepted the run, and can be revoked ([108](108-peer-transport.md)). Deployment: only user 0 can read the credential. | A compromised worker exposes its current and later runs, its readable volumes, its credentials and its network paths. A stolen certificate can act as that worker, including claiming work, until it expires or is revoked. A stolen peer token has broader scope, subject to the attempt checks. |
| The agent calls a tool of the tool bridge. | Main: a tool of the bridge takes no input that the agent sets ([091](091-agent-node.md#status)). An input that the agent sets later is agent data under 104. | The agent can call any trusted tool in its allowed catalog. A tool that trusts its arguments. |
| The agent returns a false result. | Main: a local `agent.run` checks the shape of the result when the step sets `output_schema`, and a workflow can add a gate. | The content of a result can be false. |
| The agent escapes the restricted user through a kernel flaw. | Out of scope. A user namespace or a runtime such as gVisor reduces the risk. | The flaw. The agent then holds the worker process and the runs that it takes until it is replaced. |

## Routing

### Match

A worker reports its sandbox mode with its polls and heartbeats. The match of a run and a worker
keeps its rules, such as `worker_selector` and the connection consumers of
[Spec 094](094-ai-gateway.md#version-check), and adds one: a run of a DAG that needs a sandbox
goes only to a worker that reports `user` or `off`. The coordinator reads the need from the
definition when it dispatches the run; a run that reaches a worker without a mode all the same, as
from an older coordinator or with a definition that differs on the worker, fails its untrusted step
with `sandbox_required`.

| Worker reports | A DAG that needs a sandbox | A DAG that needs none |
| --- | --- | --- |
| `user` or `off` | Matches. | Matches. |
| No mode | Does not match. | Matches. |

The coordinator, the scheduler and the check of available workers use the same rule. The rule moves
no run to a worker: a run goes to a worker only by the rules that send it there today.

A child run that the coordinator dispatches matches by its own DAG. A child run that a worker runs
in its own process uses the sandbox mode of that worker, and fails its untrusted step with
`sandbox_required` when the worker has no mode. Such a child run cannot use the MCP gateway: its
step with `mcp_servers` fails when it starts, and the child DAG needs a dispatch of its own, such as
with `worker_selector` ([Spec 095](095-mcp-servers.md#on-a-worker)).

### No worker with a sandbox

A run bound to a worker node keeps its admission rules ([Spec 089](089-node-targeting.md)). Other
runs follow the rules for a run with no matching worker: the coordinator holds a direct dispatch for
`coordinator.worker_wait_timeout`, or refuses it at once when the timeout is 0, and a run of the
scheduler's queue stays queued. A run that waits only for a sandbox mode has `Runnable` and
`WorkerReady` false, with the reason `NoMatchingWorker` and a message that names the missing mode.
A dispatch that fails has the error:

```text
no worker has a sandbox: set sandbox.mode in the configuration of a worker that runs in a container
```

### Versions

- A worker of an older release reports no mode, so it gets no run that needs a sandbox. Upgrade
  workers before their coordinator.
- A coordinator of an older release ignores the mode. A worker with no mode then fails each
  untrusted step with `sandbox_required`.

## The worker

This section is planned, except where it says main.

### Start

Before it enrolls or polls, a worker with `sandbox.mode: user` verifies the prerequisites of
isolation ([Spec 103](103-untrusted-steps.md#isolation), [Security settings](#security-settings))
and the range of restricted users of [Spec 103](103-untrusted-steps.md#the-restricted-user). A
failure names the failed check and stops the worker with exit code 1. The checks of a user before a
step uses it happen when the step starts, as Spec 103 states.

With `sandbox.mode: user`, `dagu worker --check` runs this check too, beside its check of the link
to the coordinator ([Spec 108](108-peer-transport.md)). On main, the check at start and `dagu
worker --check` verify the kernel and privilege prerequisites, that the process can use each ID of
the range, and the switch to the first ID of the range, and Dagu checks the prerequisites again when
it sets up each isolated step. The switch is tried only while no isolated step of a Dagu process
holds the first ID. Otherwise the check is incomplete: the start goes on and the worker enrolls,
while `dagu worker --check` reports it as incomplete and exits with code 1. The choice of a free ID
of the pool for each step, the check that the process can switch to that ID, and the switch of
the check at start to a free ID are planned ([Spec 103](103-untrusted-steps.md#pool-of-restricted-users-planned)).
A process that is
not a worker checks its own range at the entry of a command that can run steps, as [Spec
103](103-untrusted-steps.md#checks-of-the-range) states.

### Clean state between runs

At the end of each run on a worker, Dagu removes the local work directory of that run. With
`sandbox.mode: user`, a run holds no restricted user between its isolated steps
([Spec 103](103-untrusted-steps.md#pool-of-restricted-users-planned), planned), so the end of a run has no
restricted user to clean.

A waiting checkpoint of [Spec 031](031-human-task.md) ends the attempt. The worker keeps the state
that the resume needs. Before it releases its capacity and the checkpoint becomes actionable, it
removes the work directory of the attempt or keeps later attempts from using it.

A step failure that meets the conditions of [When isolation is lost](#when-isolation-is-lost)
triggers that policy; another step failure does not. Dagu attempts its existing cleanup of a step
and of a task. What a restricted user leaves in a shared temporary folder stays
([Spec 103](103-untrusted-steps.md#limits)).

Before a replacement worker takes work on storage that an earlier worker used, Dagu or the
deployment removes what the earlier worker left there. The data directory of the worker, which
keeps its credential, has its own lifecycle ([Spec 108](108-peer-transport.md)).

### When isolation is lost

Isolation is lost for a restricted user when, during an untrusted step or at its end, Dagu cannot
clear the processes of that user, a protected `.git` entry or git folder entry changed or is
missing, or Dagu cannot take back the access of that user to the private folder of the run
([Spec 103](103-untrusted-steps.md#isolation)), also before the step or in the undo of a step that
failed to start. The run of the step fails. On main, isolation then stops for the whole process.
With the pool, that user stays out of use in the worker until the process exits, and the worker
keeps polling and claiming runs, which run their isolated steps as its other users. When no user
of its range is free, its isolated steps wait or fail as [Spec
103](103-untrusted-steps.md#pool-of-restricted-users-planned) states. A restart of the worker, which frees the
users it keeps out of use, is an action of the operator.

A failure that Spec 103 limits to one work directory does not stop the worker.

## `agent.run` on a worker

This section is planned. Until it is built, an `agent.run` step on a worker is refused, as
[Status](#status) states.

A worker reports whether it supports the contract of this section. The coordinator sends a run of a
DAG with an `agent.run` step only to a worker that reports this support, and only when the
coordinator supports it too. A sandbox mode alone does not show this support. A worker runs an
`agent.run` step only when it supports the contract and its coordinator also states that it
supports it. Otherwise the worker refuses the step before the CLI starts. How each side states its
support is left to the implementation.

The contract adds to what main has, the status of each step and the skill snapshots:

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
- The worker gets every file of the version of each skill that the run names, for every provider.
  A `claude` step mounts them under the access rules of
  [Spec 091](091-agent-node.md#skills-of-claude) for the configured mode. The coordinator sends an
  attempt only the skills that a step of its DAG names, each in the version that the step names, and
  only while the attempt and the step run. A skill that the worker cannot get in that version, whole,
  fails the attempt with `skills_mount`. The worker keeps the files of a skill for the attempt in a
  folder that only the worker user can write, and each execution of a step in the attempt mounts
  them from there after it checks the version again. The coordinator sends each skill to an attempt
  at most three times: once, and again after a transfer that failed. The limits apply per
  coordinator process; a restart or another replica starts a fresh count.

A step with a model connection sends its model requests through the relay to the gateway in the
coordinator ([Spec 094](094-ai-gateway.md#where-the-gateway-runs)), not through the proxy. The
worker never holds the key. Every agent provider has an adapter, so an `agent.run` step always uses
a model connection ([Spec 091](091-agent-node.md#model)).

## Deployment requirements

This section applies to a worker with `sandbox.mode: user`. Dagu does not check it, except the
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
| A run that needs a sandbox, when workers match the other rules and none reports a mode | The rules of [No worker with a sandbox](#no-worker-with-a-sandbox). |
| A failed check of [Start](#start) | The worker exits with code 1. |
| An untrusted step on a worker with no mode | The step fails with the reason `sandbox_required` ([Spec 103](103-untrusted-steps.md#without-isolation)). |
| Isolation lost for a restricted user | The step fails and the run stops (Spec 103). On main, isolation stops for the whole process. With the pool, that user is out of use in the worker until the process exits, and the worker keeps polling. |
| An `agent.run` step on a worker that does not support [its contract](#agentrun-on-a-worker), or on main | The step fails before its CLI starts. |

## Examples

### DAG

The DAG shows an agent step and an untrusted verify step on a worker. The agent writes a script,
and the verify step runs it as a restricted user, since it is untrusted by default in
a DAG with an `agent.run` step.

```yaml
steps:
  - id: code
    action: agent.run
    with:
      provider: claude
      connection: cle1
      model: sonnet
      prompt: Write the script hello.sh, which prints the word hello.
      tools:
        builtin: { read: true, write: true }

  - id: verify
    depends: [code]
    run: 'output=$(sh hello.sh) && [ "$output" = hello ]'
```

The example assumes:

- The dispatching process uses distributed execution, such as with `default_execution_mode:
  distributed`.
- Connections are on, as they are by default (`experimental_connections` of [Spec 107](107-connections.md)).
- The worker is the `user` worker shown below, with `claude` on its `PATH`, and `cle1` is a model
  connection for `claude` in the default project.
- The default of [Open items](#open-items).

Main accepts this YAML in `dagu validate` and refuses the step `code` on a worker.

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
| Root for trusted steps. May trusted steps on a `user` worker run as UID 0? The alternative is a worker that also drops its privileges for trusted steps. | Trusted steps run as the worker user, user 0 in the container. Which DAGs such a worker serves is deployment policy. |

## Conformance

No black-box test exists for this spec. `TestAgentRunClaudeRefused` covers the refusal of
`agent.run` on a worker at the executor.

Planned black-box tests cover the match by sandbox mode and its condition, the check at start, the
two runs with untrusted steps at once on the same worker as two restricted users, a failed cleanup,
a run that
is active when isolation is lost, and `agent.run` on a worker with a fake `claude`. A test that
switches to the restricted user needs Linux, user ID 0 and the no-new-privileges flag, like the
tests of [Spec 103](103-untrusted-steps.md#conformance).
