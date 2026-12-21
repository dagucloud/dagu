# Docker Assets

This directory hosts Docker-centric deployment assets for Dagu.

- `compose.minimal.yaml` – lightweight stack with the web UI, scheduler, and coordinator for local experiments.
- `compose.prod.yaml` – production-like stack including OpenTelemetry collector and Prometheus.
- `otel-collector.yaml` – default collector configuration used by `compose.prod.yaml`.
- `prometheus.yaml` – scrape configuration paired with the production-like compose stack.
- `browser/` – Compose setup for browser steps: `compose.yaml` runs the development image with `seccomp-chromium.json`, Docker's default seccomp profile plus the user-namespace calls Chromium's sandbox needs.

Run examples from the repository root:

```bash
docker build -f Dockerfile.dev -t dagu:dev .
docker build -f Dockerfile.alpine -t dagu:alpine .
mkdir -p deploy/docker/dags deploy/docker/namespaces
docker compose -f deploy/docker/compose.minimal.yaml up -d
```

The standard Ubuntu image includes CA certificates and common runtime utilities such as `curl`, `git`, `jq`, the OpenSSH client, and `unzip`. The Alpine image remains minimal, while the development image includes the broader build and language toolchain.

Only the development image includes Chromium for browser steps, on amd64 and arm64; the arm/v7 development image has no browser. Chromium keeps its sandbox, which Docker's default seccomp profile blocks. Run `docker compose up -d` in `deploy/docker/browser/`: the Compose file applies `seccomp-chromium.json` and a 1 GB `/dev/shm`. The image also carries the profile at `/usr/share/dagu/seccomp-chromium.json`, for use with `docker run --security-opt seccomp=...`. The profile applies to every process in the container, not only Chromium: it lets DAG steps call `clone`, `setns`, and `unshare` without argument filters, so use it only when you trust the DAG steps in that container. Do not add `apparmor=unconfined`: on hosts that restrict unprivileged user namespaces, such as Ubuntu 24.04, it stops the sandbox from starting. Where the sandbox cannot start, `DAGU_BROWSER_SANDBOX=false` turns it off; use that only for trusted sites.

The minimal and production Compose stacks mount `deploy/docker/dags/` and `deploy/docker/namespaces/` read-write on server-side Dagu services so Dagu can seed first-run examples, save DAG edits, and create namespaces. `dags/` holds the default namespace's DAG files, and `namespaces/` holds one directory of DAG files for each other namespace. Create both directories before the first start; Docker creates a missing one owned by root. The minimal stack runs as root; for the production stack, make them owned by the container's `PUID`. Add `:ro` to a mount only when using immutable DAG sources.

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

## Run as a non-root user

To run the official image under a numeric UID and GID, keep the image
entrypoint so Tini stays PID 1. For example, from a non-root host account
with Docker access, create a writable data directory and run:

```sh
mkdir -p ./dagu-data
docker run --rm --user "$(id -u):$(id -g)" \
  --security-opt no-new-privileges --cap-drop ALL \
  -e HOME=/var/lib/dagu -w /var/lib/dagu \
  -v "$PWD/dagu-data:/var/lib/dagu" -p 127.0.0.1:8080:8080 dagu:dev
```

With a non-root UID, the entrypoint runs the command directly. The runtime
sets the UID, GID and supplementary groups. The entrypoint ignores `PUID`,
`PGID` and `DOCKER_GID` and skips ownership changes, `/etc/custom-init.d`
and `sudo`. Provide a writable `DAGU_HOME`, an accessible working directory
and a writable `HOME`, especially for UIDs without a passwd entry. The
default root startup path still performs initialization.
