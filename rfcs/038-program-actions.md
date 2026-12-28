# RFC 038: Program Actions

- **Status:** Proposed
- **Date:** 2026-12-19
- **Builds on:** [Spec 048](../specs/048-duckdb-action.md) (action bundles),
  [Spec 012](../specs/012-step-outputs.md) (step outputs), and
  [Spec 103](../specs/103-step-secrets.md) (step secrets)
- **Affected areas:** `runtime/executor`, `runtime/builtin` (`action`,
  `redis`, `sql`, `clickhouse`, `s3`, `kubernetes`, `js`), `cmd`
  (`dagu action`), `cmn/config`, `proto` (worker tasks), release builds,
  `specs`, `conformance`, and `docs`

## Summary

An action can be a program in any language. Dagu starts it as its own
process. The program reads its request on stdin and writes its logs to
stdout and stderr. It publishes outputs through `DAGU_OUTPUT_FILE` and
reports its result with its exit code.

Seven official action families move behind this contract: `redis.*`,
`postgres.*`, `sqlite.*`, `clickhouse.*`, `s3.*`, `kubernetes.run`, and
`js.run`. Their YAML does not change.

Each official program action is built two ways from one source. `dagu`
carries all of them, so it stays one file that needs nothing else. A new
build, `dagu-core`, carries none of them and installs only the ones a server
uses.

A lock file, `dagu.lock`, pins every action a project uses to its exact
content.

## Problem statement

- One binary links the client library of every integration. The macOS arm64
  binary of 2.29.1 is 208 MB.
- Each run is its own `dagu start` process, so each run loads every library,
  used or not. On a development build, `dagu version` alone starts at about
  80 MB resident. It spends about 20 ms in package initialization, much of
  it in libraries that only one action uses.
- An integration step runs inside the process of its run. A panic in a
  goroutine of a client library, or a memory spike, ends the whole run.
- A fix in one client library ships only in a new Dagu release.
- A team's own action is a DAG of steps, or a command step with a script.
  Neither lets a program in another language have an input schema,
  validation, and outputs, as the official actions do.
- `duckdb@v1` names a tag. Two servers may resolve it to different commits.

## Goals

1. **Any language.** A program in any language is an action, with the same
   contract as an official one.
2. **One process per action step.** A crash or a memory spike in an action
   ends only its step.
3. **YAML stays.** Every DAG that runs on 2.x runs unchanged.
4. **One file still works.** `dagu` alone runs every official action, with
   nothing to install.
5. **A smaller core on request.** `dagu-core` links no client library of a
   program action.
6. **Same code everywhere.** A project's lock file makes every server and
   worker run the same action content.
7. **Air-gapped installs.** Actions install from a file, without network
   access.

## Non-goals

- **Steps that call models or hold sessions:** `chat`, `agent`, `harness`,
  `browser`, `computer`, `mcp`, `a2a`, `decision.evaluate`, and `xlsx.*`.
  They stream and call models, so they need a two-way protocol. A later
  RFC covers them.
- **Steps that run other steps:** `docker`, `container`, `ssh`, and `sftp`.
  The DAG-level `container` and `ssh` run command steps through them.
- **Steps that use connections:** `http.request`, `mail.*`, and
  `git.checkout`. A request does not carry a connection yet.
- **Engine steps and light steps.** Command, sub-DAG, `parallel`,
  `foreach`, router, wait, state, outputs, log, noop, template, and jq stay
  in process. So do `archive.*`, file, data, and artifact steps, which link
  no client library.
- **A central registry of actions.** Dagu releases and git hosts serve
  packages.
- **Splitting the HTTP server and the UI from the core.** A later RFC.
- **In-process plugins.** The embedded Go API keeps its custom executors.
  They run in process, as today.

## Design

### Overview

```text
 dagu start  (one process per run)
 +------------------------------------------------------+
 | engine: plan, retries, outputs, logs, secret masking |
 | in-process steps: command, sub-DAG, foreach, ...     |
 +---------------------------+--------------------------+
                             |  start the program
                             |  stdin: request JSON
                             v
 +------------------------------------------------------+
 | program action  (any language, its own process)      |
 |   stdout, stderr     ->  step logs                   |
 |   DAGU_OUTPUT_FILE   ->  step outputs (Spec 012)     |
 |   exit code          ->  step result                 |
 +------------------------------------------------------+
```

A program action is a package: a manifest and a program. The program comes
from one of three places:

- **Built in:** the `dagu` binary itself, started with a hidden subcommand.
- **Installed:** a package under `<data_dir>/actions/`.
- **Fetched:** an official release asset or a git repository, checked
  against `dagu.lock`.

### The contract

Dagu runs a step of a program action in five moves:

1. Dagu resolves `with`. It expands variables and secret references under
   Spec 103. It merges DAG-level defaults, such as the top-level `redis:`
   block.
2. Dagu checks `with` against the manifest's `inputs` schema. A mismatch
   fails the step before the program starts.
3. Dagu starts the program in the step's working directory. The program
   gets the environment a command step gets there, plus `DAGU_OUTPUT_FILE`.
4. Dagu writes the request to stdin and closes it.
5. The program exits. Dagu reads its outputs and records the step result.

The request:

```json
{
  "protocol": 1,
  "action": "redis.set",
  "with": {"host": "redis.example.com", "port": 6379, "key": "k", "value": "v"},
  "run": {"dag": "cache-warm", "id": "0193f1c2-..."},
  "step": {"id": "warm", "name": "warm", "attempt": 1}
}
```

Rules:

- Secret values in `with` reach the program only on stdin.
- stdout and stderr are the step's stdout and stderr. `output:` capture,
  log streaming, and secret masking work as for a command step.
- The program publishes outputs by writing records to `DAGU_OUTPUT_FILE`,
  in Spec 012's format. After a zero exit, Dagu checks them against the
  manifest's `outputs` schema. It then publishes them as
  `${steps.<id>.outputs.<name>}`.
- Exit code 0 is success. Any other code fails the step and becomes its exit
  code, so retry and continue rules on exit codes apply.
- Dagu stops a program as it stops a command step.

A DAG action has no stdout of its own, so Dagu writes its result there as
JSON (Spec 048). A program action owns its stdout, and Dagu adds nothing to
it.

A whole action in Python:

```python
import json, os, sys

req = json.load(sys.stdin)
total = sum(req["with"]["numbers"])
with open(os.environ["DAGU_OUTPUT_FILE"], "a") as f:
    f.write(f"total={total}\n")
```

### Manifest

`dagu-action.yaml` gains `program`, beside `dag`. A manifest has exactly one
of them.

```yaml
apiVersion: v1
name: report
program:
  files:
    linux/amd64: bin/linux-amd64/report
    darwin/arm64: bin/darwin-arm64/report
    windows/amd64: bin/windows-amd64/report.exe
inputs:
  type: object
  properties:
    month: {type: string}
  required: [month]
outputs:
  type: object
  properties:
    url: {type: string}
permissions:
  network: true
```

- `program.files` maps each platform to a file in the package. An entry may
  instead be `{url, sha256}` for a file kept outside the repository.
- `program.command` runs a command of the host instead, such as
  `[python3, main.py]`. The command must exist on the host.
- `operations` lists several actions in one package, each with its own
  `inputs` and `outputs`. The official `redis` package lists `set`, `get`,
  and the rest, so `action: redis.set` resolves to it.
- `apiVersion: v1` is new. `v1alpha1` manifests keep working.

### Permissions

```yaml
permissions:
  network: false   # the default
  paths: []        # beyond the working directory and the package
```

On Linux, Dagu applies these limits to the program with Landlock. Every
official package of this RFC declares `network: true`.

### Built in or separate

Each official program action has one source, under `actions/<name>/` in the
Dagu repository, with its own `go.mod`. A release builds it two ways:

| Build | Official program actions | How a step runs one |
|---|---|---|
| `dagu` | all of them | Dagu starts its own binary with a hidden subcommand |
| `dagu-core` | none | Dagu starts the installed package |
| `dagu-action-<name>` | one | a package that `dagu-core` installs |

`dagu` and `dagu-core` are both single files. Every installer and the
default container image keep shipping `dagu`. `dagu-core` comes as a
release archive and a container image tag.

Its own `go.mod` keeps each client library out of the core module.
`dagu-core` then links none of go-redis, pgx, the SQLite driver, and the S3
client of the AWS SDK. `kubernetes.run` and `js.run` move to their own
process too, but the core still links their libraries for other uses.

An official package carries the version of the Dagu release that built it.

### Resolution

`action: redis.set` resolves in this order:

1. The version that the project's `dagu.lock` names. A built-in copy of that
   version counts.
2. The copy built into the running binary.
3. The installed package of the running Dagu version.
4. A fetch of that package, when `actions.fetch` is `auto`.

A versioned reference such as `duckdb@v1` resolves as Spec 048 says. It
must then match its lock entry, if one exists.

### Lock file

`dagu.lock` sits at the project's DAG root ([RFC 003](003-projects.md)). Git sync carries it
with the DAGs.

```yaml
version: 1
actions:
  - name: redis
    version: v3.0.2
    digests:
      linux/amd64: sha256:9f2c...
      darwin/arm64: sha256:41aa...
  - ref: source:https://github.com/myorg/report.git@v2
    commit: 3f2a9c4e0b...   # all 40 hex digits
    digests:
      linux/amd64: sha256:77b1...
```

- `dagu action install` writes it.
- With an entry, a package whose commit or digest differs fails the step
  before it starts.
- Without an entry, resolution works as today. The file is optional.
- Dagu checks a digest when it installs a package, and records it. A step
  compares the records. It does not hash the program again.

### Installing

```sh
dagu action install redis               # the version of this Dagu
dagu action install redis@v3.0.3        # another release; written to dagu.lock
dagu action install source:https://github.com/myorg/report.git@v2
dagu action bundle redis postgres -o actions.tar   # for a host without network
dagu action install --from actions.tar
dagu action list                        # built in, installed, and locked
```

- Official packages are Dagu release assets, signed with Dagu's release key.
  Dagu checks the signature with the public key in its binary before it
  installs one.
- Third-party packages come from git, as in Spec 048. A program file comes
  from the repository, or from a URL checked against the manifest's
  `sha256`.
- `install` writes the lock of the project that `--project` names, or of the
  default project.
- `actions.fetch` decides whether a step may fetch a missing package. It is
  `auto` or `never`, and `auto` by default. With `never`, only built-in and
  installed packages run.

### Workers

A coordinator sends each task with the lock entries its DAG uses. A worker
resolves each action by the same rules and checks it against those entries.
With `actions.fetch: never`, a worker runs only what it has installed.

## Security

- A program action runs in its own process, with its own memory.
- Secret values in `with` reach it only on stdin. Logs mask them, as for
  every step (Spec 103).
- On Linux, `permissions` limits its files and its network.
- Official packages are signed. A lock file pins each package to a digest.

## Failure behavior

| Case | Result |
|---|---|
| Package not found, `actions.fetch: never` | The step fails before start. The message names `dagu action install <name>`. |
| Fetch fails | The step fails. Its retry policy applies. |
| Commit or digest differs from `dagu.lock` | The step fails before start. |
| Signature of an official package does not verify | The install fails. A step that needs it fails before start. |
| No program for this platform | The step fails before start. |
| Unknown `protocol` | The step fails before start. |
| `with` does not match `inputs` | The step fails before start. |
| Program exits non-zero | The step fails with that exit code. |
| Outputs invalid | The step fails, as in Spec 012. |
| Program crashes or is killed | The step fails. The run goes on under its failure rules. |

## Performance

- **Per step:** one process start per attempt of a program action step. The
  lock check compares stored digests and reads no program file.
- **Built in:** the program is the `dagu` binary. On a development build it
  starts in about 20 ms and about 80 MB resident. Part of that is pages
  shared with the run process.
- **Separate package:** a program that holds one client library.
- **Run process:** with `dagu-core`, no run pays the start time or the
  memory of the moved libraries.
- **Growth:** nothing grows with the number of DAGs or stored runs. No
  periodic task, watcher, or index. No new data per run.
- **Upgrade:** no one-time cost. `dagu.lock` is optional.

## Compatibility and rollout

- The YAML, stdout, outputs, and exit codes of the seven families do not
  change.
- `dagu` keeps every official action built in. An upgrade installs nothing.
- An older Dagu ignores `dagu.lock`. A downgrade is safe; the actions run in
  process again.
- A worker that predates this RFC ignores lock entries in a task. It runs
  its in-process copy.
- `v1alpha1` manifests keep working.

Rollout:

1. The contract, `apiVersion: v1` manifests with `program`, and `dagu.lock`
   for existing DAG actions.
2. `redis.*` as the first official program action, built in and as a
   package.
3. `postgres.*`, `sqlite.*`, `clickhouse.*`, `s3.*`, `kubernetes.run`, and
   `js.run`.
4. `dagu-core` archives and image, signed packages, and `dagu action
   bundle`.

## Verification and acceptance criteria

1. A conformance program in Go implements one action. Tests cover the
   request on stdin, logs, outputs, exit codes, and stop.
2. The specs of the seven families pass with `dagu`, and with `dagu-core`
   plus installed packages. Both give the same stdout and outputs.
3. `go version -m dagu-core` lists none of go-redis, pgx, the SQLite driver,
   and the S3 client of the AWS SDK.
4. A tag moved to a new commit fails a locked step before it starts.
5. A bundle made on one host installs and runs on a host without network.
6. On Linux, a package without `network: true` cannot open a TCP
   connection.
7. A panic in a program action fails its step, and the run's other steps go
   on.
8. Step start time and run-process memory are measured on both builds, and
   recorded here before this RFC is accepted.

## Alternatives considered

- **Go plugins.** They need the exact toolchain of the binary, do not build
  on Windows, and run in process.
- **WebAssembly.** The WASI version that Dagu's runtime supports has no
  sockets, so a network client cannot run in it.
- **Every action in process, as today.** No separation, and every run pays
  for every library.
- **One binary for all official actions.** It links every client library
  together again, so `dagu-core` gains nothing.
- **gRPC between Dagu and a program.** Every language would need HTTP/2 and
  generated code. stdin, a file, and an exit code need neither.
- **Programs as MCP servers.** A step needs exit codes, stdout, outputs, and
  retries. MCP defines none of them, and Dagu would not own the contract.
  `mcp.call` already calls MCP tools.
- **A central registry.** It needs a namespace, keys, and moderation. A lock
  file and signed releases give the same assurance.
- **`dagu-core` as the default download.** A first install would need a
  fetch before its first `redis.*` step.

## Open questions

1. Behavior where the system cannot apply `permissions`.
2. Whether `dagu action install` writes the lock by default, or only with
   `--lock`.

## Future enhancements

- A two-way protocol for steps that call models or hold sessions.
- Requests that carry a connection, for `http.request`, `mail.*`, and
  `git.checkout`.
- Moving the Kubernetes secret provider out, so the core no longer links the
  Kubernetes client.
- Splitting the HTTP server and the UI from the core.
- SDKs for Go, Python, and TypeScript.
