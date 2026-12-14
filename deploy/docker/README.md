# Docker Assets

This directory hosts Docker-centric deployment assets for Dagu.

- `compose.minimal.yaml` – lightweight stack with the web UI, scheduler, and coordinator for local experiments.
- `compose.prod.yaml` – production-like stack including OpenTelemetry collector and Prometheus.
- `otel-collector.yaml` – default collector configuration used by `compose.prod.yaml`.
- `prometheus.yaml` – scrape configuration paired with the production-like compose stack.
- `browser/` – Compose setup for browser steps: `compose.yaml` runs the development image with `seccomp-chromium.json`, Docker's default seccomp profile plus the user-namespace calls Chromium's sandbox needs.
- `sandbox/` – Compose setup for sandboxed agent steps: `compose.yaml` runs Dagu and a worker that runs each `agent.run` step with `with.sandbox: true` as a restricted user, `worker.yaml` is the worker's configuration, and `dags/agent-sandbox.yaml` is an example DAG.

Run examples from the repository root:

```bash
docker build -f Dockerfile.dev -t dagu:dev .
docker build -f Dockerfile.alpine -t dagu:alpine .
docker compose -f deploy/docker/compose.minimal.yaml up -d
```

The standard Ubuntu image includes CA certificates and common runtime utilities such as `curl`, `git`, `jq`, the OpenSSH client, and `unzip`. The Alpine image remains minimal, while the development image includes the broader build and language toolchain.

Only the development image includes Chromium for browser steps, on amd64 and arm64; the arm/v7 development image has no browser. Chromium keeps its sandbox, which Docker's default seccomp profile blocks. Run `docker compose up -d` in `deploy/docker/browser/`: the Compose file applies `seccomp-chromium.json` and a 1 GB `/dev/shm`. The image also carries the profile at `/usr/share/dagu/seccomp-chromium.json`, for use with `docker run --security-opt seccomp=...`. The profile applies to every process in the container, not only Chromium: it lets DAG steps call `clone`, `setns`, and `unshare` without argument filters, so use it only when you trust the DAG steps in that container. Do not add `apparmor=unconfined`: on hosts that restrict unprivileged user namespaces, such as Ubuntu 24.04, it stops the sandbox from starting. Where the sandbox cannot start, `DAGU_BROWSER_SANDBOX=false` turns it off; use that only for trusted sites.

An `agent.run` step with `with.sandbox: true` runs its agent CLI as a restricted user of the range that the block `sandbox` of the worker's configuration file sets: `sandbox.size` user IDs from `sandbox.uid`. Run `docker compose up -d dagu` in `deploy/docker/sandbox/`, create an invite with `docker compose exec -u dagu dagu dagu worker invite --address dagu:50055`, and start the worker with `DAGU_WORKER_INVITE=<invite> docker compose up -d worker`. `docker compose exec worker dagu worker --check` prints the range and the result of its checks. The worker container must meet what Dagu checks at start, and what it cannot check:

- It runs as root in the container (`user: "0:0"`) with only `SETUID`, `SETGID`, `CHOWN`, `FOWNER`, `DAC_OVERRIDE` and `KILL`, and with `no-new-privileges`. The image's entrypoint drops to the `dagu` user, so the worker skips it.
- `/run/dagu`, which holds the lock of each restricted user, is a tmpfs or a volume private to the container, of mode `0700`. Dagu processes that see each other's processes, or share a temp folder or a volume of work directories, share it, or use disjoint ranges.
- No account or group of the image has an ID of the range.
- The work root, `paths.dag_run_work_dir`, holds only Dagu's work directories: Dagu lets every restricted user pass it. Each folder above it belongs to root, and other users can pass it but not write it.
- The host sets `fs.protected_hardlinks` to 1 and `kernel.yama.ptrace_scope` to 1 or more, and `/proc` hides no process from the worker.
- The worker image has the agent CLI, such as `claude`, on `PATH` in a folder that every user can read and run, such as `/usr/local/bin`. Set `DAGU_WORKER_IMAGE` to it.

Each sandboxed agent step takes a free user of the range and gives it back when it ends. Sandboxed agent steps of a worker process run at the same time, each as its own user; steps that share the private folder of a run take turns. The example DAG needs a model connection named `cle1` for `claude`, which the coordinator keeps: the worker never holds the key. The example leaves out the egress proxy and the network limits of a production worker.

The Compose stacks mount `deploy/docker/dags/` read-write on server-side Dagu services so Dagu can seed first-run examples and save DAG edits. Add `:ro` to that mount only when using immutable DAG sources.

The production worker intentionally has no `dagu-data` or DAG-directory mount. It receives DAG definitions, runtime profiles, and Dagu-managed secrets from the coordinator, then returns status, logs, artifacts, and persistent-state operations over gRPC. Its TLS credential mount is not Dagu storage. Add only other mounts, credentials, and network access required by the workflow or direct secret providers.

Remote CLI contexts use the web/API endpoint, not the coordinator port. Prefer an HTTPS endpoint and include the API path, for example `https://dagu.example.com/api/v1`. A direct `http://host:8080/api/v1` URL sends the API key without transport encryption; use it only on a trusted or encrypted network.

The production stack requires these CA-issued mTLS files under `deploy/docker/tls/` before startup:

```text
ca.crt
coordinator.crt
coordinator.key
client.crt
client.key
```

The coordinator certificate must cover the `dagu-coordinator` DNS name. Missing or invalid files prevent Dagu from starting or connecting. Keep private keys readable only by the container user. See the [transport security guide](https://docs.dagu.sh/server-admin/distributed/transport-security) for certificate requirements.

Coordinator port `50055` remains inside `dagu-net`. Before connecting external workers, set `DAGU_COORDINATOR_ADVERTISE` to an address covered by the coordinator certificate and reachable by those workers. Publish port `50055` only to the restricted worker network.
